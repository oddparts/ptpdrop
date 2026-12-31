package ptpsim_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func dialBatchSim(t *testing.T, addr string) *ptp.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	cli := ptp.NewClient(conn)
	if err := canon.OpenSession(ctx, cli, canon.SessionOpts{}); err != nil {
		t.Fatal(err)
	}
	return cli
}

func TestBatchInfoSimulatorSupported(t *testing.T) {
	sim, addr := startSim(t, ptpsim.Config{BatchInfoSupport: true})
	mt := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	sim.AddFile("DCIM/100CANON/IMG_0001.CR2", []byte("cr2data"), mt)
	jpgHandle := sim.AddFile("DCIM/100CANON/IMG_0002.JPG", []byte("jpg"), mt.Add(time.Minute))
	sim.AddFile("ROOT.TXT", []byte("root-bytes"), mt.Add(2*time.Minute))
	sim.SetProtection(jpgHandle, true)

	cli := dialBatchSim(t, addr)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dev, err := cli.GetDeviceInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(dev.OperationsSupported, canon.OpEOSGetObjectInfoEx) {
		t.Fatalf("OperationsSupported %v missing 0x9109", dev.OperationsSupported)
	}

	// Find handles via standard listing so we know simulator handle IDs.
	rootHandles, err := cli.GetObjectHandles(ctx, 0x00010001, 0, 0xFFFFFFFF)
	if err != nil {
		t.Fatal(err)
	}
	var dcimH uint32
	for _, h := range rootHandles {
		oi, err := cli.GetObjectInfo(ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		if oi.IsFolder() && oi.Filename == "DCIM" {
			dcimH = h
		}
	}
	if dcimH == 0 {
		t.Fatalf("DCIM handle not found in %v", rootHandles)
	}

	rootEntries, err := canon.GetEOSObjectInfoEx(ctx, cli, 0x00010001, 0xFFFFFFFF, 0x100000)
	if err != nil {
		t.Fatal(err)
	}
	foundRoot := false
	foundDCIM := false
	for _, e := range rootEntries {
		switch e.Name {
		case "DCIM":
			foundDCIM = e.Format == ptp.FormatAssociation
		case "ROOT.TXT":
			foundRoot = e.Size == uint32(len("root-bytes"))
		}
	}
	if !foundDCIM || !foundRoot {
		t.Fatalf("root entries = %+v", rootEntries)
	}

	canon100H := findHandleByName(t, cli, dcimH, "100CANON")
	canon100Entries, err := canon.GetEOSObjectInfoEx(ctx, cli, 0x00010001, canon100H, 0x100000)
	if err != nil {
		t.Fatal(err)
	}
	var sawCR2, sawJPG bool
	for _, e := range canon100Entries {
		oi := canon.EOSDirEntryToObjectInfo(e, canon100H, time.UTC)
		switch e.Name {
		case "IMG_0001.CR2":
			sawCR2 = e.Size == uint32(len("cr2data")) && e.Format == 0xB103
			if _, err := oi.CaptureTime(time.UTC); err != nil {
				t.Fatal(err)
			}
		case "IMG_0002.JPG":
			sawJPG = e.ProtectionStatus != 0 && e.Format == 0x3801
		}
	}
	if !sawCR2 || !sawJPG {
		t.Fatalf("100CANON entries = %+v", canon100Entries)
	}

	// maxBytes < 56 must fail with GeneralError.
	if _, err := canon.GetEOSObjectInfoEx(ctx, cli, 0x00010001, 0xFFFFFFFF, 55); !ptpip.IsResponseCode(err, 0x2002) {
		t.Fatalf("small maxBytes err = %v, want 0x2002", err)
	}

	sim.SetBatchInfoFailure(0x2002)
	if _, err := canon.GetEOSObjectInfoEx(ctx, cli, 0x00010001, 0xFFFFFFFF, 0x100000); !ptpip.IsResponseCode(err, 0x2002) {
		t.Fatalf("injected failure err = %v, want 0x2002", err)
	}
	sim.SetBatchInfoFailure(0)
	if _, err := canon.GetEOSObjectInfoEx(ctx, cli, 0x00010001, 0xFFFFFFFF, 0x100000); err != nil {
		t.Fatalf("after clearing failure: %v", err)
	}
}

func TestBatchInfoSimulatorUnsupported(t *testing.T) {
	_, addr := startSim(t, ptpsim.Config{BatchInfoSupport: false})
	cli := dialBatchSim(t, addr)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dev, err := cli.GetDeviceInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(dev.OperationsSupported, canon.OpEOSGetObjectInfoEx) {
		t.Fatalf("OperationsSupported unexpectedly includes 0x9109: %v", dev.OperationsSupported)
	}
	if _, err := canon.GetEOSObjectInfoEx(ctx, cli, 0x00010001, 0xFFFFFFFF, 0x100000); !ptpip.IsResponseCode(err, 0x2005) {
		t.Fatalf("err = %v, want 0x2005", err)
	}
}

func findHandleByName(t *testing.T, cli *ptp.Client, parent uint32, name string) uint32 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	handles, err := cli.GetObjectHandles(ctx, 0x00010001, 0, parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		oi, err := cli.GetObjectInfo(ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		if oi.Filename == name {
			return h
		}
	}
	t.Fatalf("handle for %q not found", name)
	return 0
}
