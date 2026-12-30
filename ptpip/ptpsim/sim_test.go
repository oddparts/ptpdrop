package ptpsim_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func startSim(t *testing.T, cfg ptpsim.Config) (*ptpsim.Simulator, string) {
	t.Helper()
	sim := ptpsim.New(cfg)
	addr, err := sim.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sim.Close() })
	return sim, addr
}

func findFile(t *testing.T, ctx context.Context, c *ptp.Client, storageID uint32, name string) (uint32, *ptp.ObjectInfo) {
	t.Helper()
	handles, err := c.AllObjectHandles(ctx, storageID)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		info, err := c.GetObjectInfo(ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsFolder() && info.Filename == name {
			return h, info
		}
	}
	t.Fatalf("file %s not found among %d handles", name, len(handles))
	return 0, nil
}

func TestEndToEndListAndDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	raw := make([]byte, 3*1024*1024+12345)
	for i := range raw {
		raw[i] = byte(i * 31)
	}
	sim, addr := startSim(t, ptpsim.Config{DotZeroDates: true, Model: "Canon EOS 6D Mark II", Serial: "000098765432"})
	mt := time.Date(2026, 12, 29, 14, 30, 22, 0, time.UTC)
	sim.AddFile("DCIM/100CANON/IMG_0001.CR2", raw, mt)

	conn, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	cli := ptp.NewClient(conn)

	dev, err := cli.GetDeviceInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dev.Model != "Canon EOS 6D Mark II" || dev.SerialNumber != "98765432" {
		t.Fatalf("unexpected DeviceInfo: model=%q serial=%q", dev.Model, dev.SerialNumber)
	}
	if err := canon.OpenSession(ctx, cli, canon.SessionOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Probe(ctx); err != nil {
		t.Fatalf("mid-session Probe failed: %v", err)
	}

	sids, err := cli.GetStorageIDs(ctx)
	if err != nil || len(sids) != 1 {
		t.Fatalf("GetStorageIDs: %v %v", sids, err)
	}
	h, info := findFile(t, ctx, cli, sids[0], "IMG_0001.CR2")
	if info.Size != uint64(len(raw)) {
		t.Fatalf("size got %d want %d", info.Size, len(raw))
	}
	ct, err := info.CaptureTime(time.UTC)
	if err != nil || !ct.Equal(mt) {
		t.Fatalf("capture time got %v want %v err=%v", ct, mt, err)
	}

	// Read in two partial chunks like our downloader (1 MiB pieces).
	var b1, b2 bytes.Buffer
	n1, err := cli.GetPartialObject(ctx, h, 0, 2*1024*1024, &b1)
	if err != nil || n1 != 2*1024*1024 {
		t.Fatalf("piece 1 n=%d err=%v", n1, err)
	}
	n2, err := cli.GetPartialObject(ctx, h, 2*1024*1024, uint32(len(raw))-2*1024*1024, &b2)
	if err != nil || n2 != int64(len(raw)-2*1024*1024) {
		t.Fatalf("piece 2 n=%d err=%v", n2, err)
	}
	got := append(b1.Bytes(), b2.Bytes()...)
	if !bytes.Equal(got, raw) {
		t.Fatal("downloaded bytes differ from card bytes")
	}
	_ = cli.CloseSession(ctx)
}

func TestPairingRejectionAndBusy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	other := ptpip.GUIDFromPairs(1, 2)

	sim, addr := startSim(t, ptpsim.Config{AllowedGUIDs: []ptpip.GUID{other}})
	_ = sim
	conn, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
	if err == nil || conn != nil {
		t.Fatal("expected GUID rejection")
	}
	var ife *ptpip.InitFailError
	if !errors.As(err, &ife) || !ife.IsRejected() {
		t.Fatalf("expected InitFailError rejected, got %v", err)
	}

	sim2, addr2 := startSim(t, ptpsim.Config{})
	sim2.SetBusy(true)
	_, err = ptpip.Dial(ctx, addr2, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
	if !errors.As(err, &ife) || !ife.IsBusy() {
		t.Fatalf("expected InitFailError busy, got %v", err)
	}
}

func TestWiFiOfflineOnlineReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	sim, addr := startSim(t, ptpsim.Config{})
	sim.AddFile("100CANON/A.JPG", []byte("hello world"), time.Now())

	conn, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
	if err != nil {
		t.Fatal(err)
	}
	cli := ptp.NewClient(conn)
	_ = canon.OpenSession(ctx, cli, canon.SessionOpts{})
	if _, err := cli.GetStorageIDs(ctx); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	sim.SetOnline(false)
	if _, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName)); err == nil {
		t.Fatal("expected dial to fail while Wi-Fi simulated offline")
	}
	sim.AddFile("100CANON/B.JPG", []byte("offline shot"), time.Now())
	sim.SetOnline(true)

	var c2 *ptpip.Conn
	var derr error
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		c2, derr = ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
		if derr == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if derr != nil {
		t.Fatalf("reconnect after Wi-Fi online failed: %v", derr)
	}
	defer func() { _ = c2.Close() }()
	cli2 := ptp.NewClient(c2)
	_ = canon.OpenSession(ctx, cli2, canon.SessionOpts{})
	sids, _ := cli2.GetStorageIDs(ctx)
	_, info := findFile(t, ctx, cli2, sids[0], "B.JPG")
	if info.Size != uint64(len("offline shot")) {
		t.Fatalf("offline-added file not found correctly: %d", info.Size)
	}
}

func TestMidTransferAndBeforeResponseDrops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	raw := make([]byte, 4*1024*1024)
	for i := range raw {
		raw[i] = byte(i)
	}
	sim, addr := startSim(t, ptpsim.Config{})
	sim.AddFile("IMG_0009.CR2", raw, time.Now())

	open := func() (*ptpip.Conn, *ptp.Client, uint32, *ptp.ObjectInfo) {
		c, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
		if err != nil {
			t.Fatal(err)
		}
		cl := ptp.NewClient(c)
		_ = canon.OpenSession(ctx, cl, canon.SessionOpts{})
		sids, _ := cl.GetStorageIDs(ctx)
		h, inf := findFile(t, ctx, cl, sids[0], "IMG_0009.CR2")
		return c, cl, h, inf
	}

	sim.DropNextTransferAfter(1500000)
	c1, cl1, h1, inf1 := open()
	var buf1 bytes.Buffer
	n1, err := cl1.GetPartialObject(ctx, h1, 0, uint32(inf1.Size), &buf1)
	if err == nil {
		t.Fatal("expected socket drop error mid-transfer")
	}
	if buf1.Len() == 0 || buf1.Len() >= len(raw) || n1 != int64(buf1.Len()) {
		t.Fatalf("expected partial prefix bytes, got buf=%d n=%d", buf1.Len(), n1)
	}
	if !bytes.Equal(buf1.Bytes(), raw[:buf1.Len()]) {
		t.Fatal("partial prefix bytes do not match source")
	}
	_ = c1.Close()

	sim.DropBeforeResponseOnce()
	c2, cl2, h2, inf2 := open()
	var buf2 bytes.Buffer
	_, err = cl2.GetPartialObject(ctx, h2, 0, uint32(inf2.Size), &buf2)
	if err == nil {
		t.Fatal("expected drop before OperationResponse")
	}
	if buf2.Len() != len(raw) || !bytes.Equal(buf2.Bytes(), raw) {
		t.Fatalf("expected all bytes before response drop, got %d", buf2.Len())
	}
	_ = c2.Close()

	// Reconnect and download cleanly to verify simulator recovers.
	c3, cl3, h3, inf3 := open()
	var full bytes.Buffer
	n3, err := cl3.GetPartialObject(ctx, h3, 0, uint32(inf3.Size), &full)
	if err != nil || n3 != int64(len(raw)) || !bytes.Equal(full.Bytes(), raw) {
		t.Fatalf("clean download after fault recovery failed n=%d err=%v", n3, err)
	}
	_ = c3.Close()
}

func TestObjectHandlesSpecFilteringAndCardAbsent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sim, addr := startSim(t, ptpsim.Config{})
	mt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	sim.AddFile("DCIM/100CANON/A.JPG", []byte("a"), mt)
	sim.AddFile("DCIM/100CANON/B.CR2", []byte("b"), mt)
	sim.AddFile("TOP.JPG", []byte("top"), mt)

	c, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	cl := ptp.NewClient(c)
	if err := canon.OpenSession(ctx, cl, canon.SessionOpts{}); err != nil {
		t.Fatal(err)
	}

	all, err := cl.GetObjectHandles(ctx, 0x00010001, 0, 0)
	if err != nil || len(all) != 5 { // 2 folders + 3 files.
		t.Fatalf("aggregate GetObjectHandles = %v, err=%v, want 5 handles", all, err)
	}
	root, err := cl.GetObjectHandles(ctx, 0x00010001, 0, 0xFFFFFFFF)
	if err != nil || len(root) != 2 { // DCIM folder + TOP.JPG.
		t.Fatalf("root GetObjectHandles = %v, err=%v, want 2 handles", root, err)
	}
	for _, h := range root {
		info, ierr := cl.GetObjectInfo(ctx, h)
		if ierr != nil || info.Parent != 0 {
			t.Fatalf("root handle %d info=%+v err=%v", h, info, ierr)
		}
	}
	dev, err := cl.GetDeviceInfo(ctx)
	if err != nil || len(dev.ImageFormatsSupported) < 2 {
		t.Fatalf("GetDeviceInfo image formats = %v, err=%v", dev, err)
	}

	sim.SetCardPresent(false)
	if _, err := cl.GetObjectHandles(ctx, 0x00010001, 0, 0); err == nil {
		t.Fatal("expected GetObjectHandles to fail when card absent")
	}
}

func TestObjectAddedEventDelivered(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sim, addr := startSim(t, ptpsim.Config{})
	c, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	cl := ptp.NewClient(c)
	_ = canon.OpenSession(ctx, cl, canon.SessionOpts{})

	h := sim.AddFile("IMG_0042.JPG", []byte("new photo"), time.Now())
	select {
	case ev := <-c.Events():
		if ev.Code != 0x4002 || len(ev.Params) != 1 || ev.Params[0] != h {
			t.Fatalf("unexpected event %+v, want ObjectAdded handle %d", ev, h)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ObjectAdded event")
	}
}
