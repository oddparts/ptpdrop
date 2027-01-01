package canon_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func simCanonTestSession(t *testing.T) (*ptpsim.Simulator, *ptp.Client, *canon.EOS, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	sim := ptpsim.New(ptpsim.Config{})
	addr, err := sim.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sim.Close() })
	conn, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	cli := ptp.NewClient(conn)
	session, err := canon.OpenProfileSession(ctx, cli, canon.ProfileUSB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		if err := session.Close(closeCtx); err != nil {
			t.Errorf("close PTP session: %v", err)
		}
	})
	return sim, cli, session.EOS(), ctx
}

func simCanonTestOpAdvertised(t *testing.T, ctx context.Context, cli *ptp.Client, ops ...uint16) {
	t.Helper()
	info, err := cli.GetDeviceInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range ops {
		found := false
		for _, op := range info.OperationsSupported {
			if op == want {
				found = true
			}
		}
		if !found {
			t.Errorf("DeviceInfo missing operation %04x", want)
		}
	}
}

func simCanonTestReceive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v, ok := <-ch:
		if !ok {
			t.Fatal("stream closed before expected record")
		}
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stream")
		var zero T
		return zero
	}
}

func TestSimCanonGetEventStream(t *testing.T) {
	for _, trailer := range []bool{false, true} {
		t.Run(map[bool]string{false: "terminator", true: "vcam-trailer"}[trailer], func(t *testing.T) {
			sim, cli, eos, ctx := simCanonTestSession(t)
			sim.EnableCanonEvents(ptpsim.CanonEventOptions{AddObjectEvents: true, VcamTrailer: trailer})
			simCanonTestOpAdvertised(t, ctx, cli, canon.OpGetEvent)
			sim.EmitEOSGetEvent(canon.EOSEventInfoCheckComplete, 9)
			direct, err := eos.GetEvent(ctx)
			if err != nil || len(direct) != 1 || direct[0].Type != canon.EOSEventInfoCheckComplete {
				t.Fatalf("direct GetEvent: %+v, %v", direct, err)
			}
			idle, err := eos.GetEvent(ctx)
			if err != nil || len(idle) != 0 {
				t.Fatalf("idle GetEvent: %+v, %v", idle, err)
			}
			stream := canon.NewEventStream(cli, canon.WithEventPollInterval(10*time.Millisecond), canon.WithEventBufferSize(16))
			stream.Start(ctx)
			t.Cleanup(stream.Close)
			handle := sim.AddFile("DCIM/IMG_0001.JPG", []byte{1, 2}, time.Now())
			sim.EmitEOSGetEvent(canon.EOSEventRequestObjectTransfer, 0x91)
			sim.EmitEOSGetEvent(canon.EOSEventPropValueChanged, 0xD1B0, 3)
			for i, want := range []uint32{canon.EOSEventObjectAddedEx, canon.EOSEventRequestObjectTransfer, canon.EOSEventPropValueChanged} {
				record := simCanonTestReceive(t, stream.Records())
				if record.Type != want {
					t.Fatalf("record %d: got %04x want %04x", i, record.Type, want)
				}
				if i == 0 && (record.Size != 12 || binary.LittleEndian.Uint32(record.Payload) != handle) {
					t.Fatalf("object record: %+v, handle %x", record, handle)
				}
			}
			for _, want := range []struct {
				code   uint16
				handle uint32
			}{{ptp.EventObjectAdded, handle}, {ptp.EventRequestObjectTransfer, 0x91}} {
				ev := simCanonTestReceive(t, stream.Events())
				if ev.Code != want.code || len(ev.Params) != 1 || ev.Params[0] != want.handle || ev.TransactionID != 0 {
					t.Fatalf("mapped event: %+v, want code %04x handle %x", ev, want.code, want.handle)
				}
			}
			select {
			case ev := <-stream.Events():
				t.Fatalf("unexpected duplicate or unmapped event: %+v", ev)
			case rec := <-stream.Records():
				t.Fatalf("unexpected duplicate record: %+v", rec)
			case <-time.After(50 * time.Millisecond):
			}
			stream.Close()
			select {
			case <-stream.Done():
			case <-time.After(2 * time.Second):
				t.Fatal("event stream did not close")
			}
		})
	}
}

func TestSimCanonViewFinderLifecycle(t *testing.T) {
	sim, cli, _, ctx := simCanonTestSession(t)
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0, 2, 0xff, 0xd9}
	sim.SetRawProp(uint16(canon.PropVFOutput), binary.LittleEndian.AppendUint32(nil, 1))
	sim.SetRawProp(uint16(canon.PropCaptureDestination), binary.LittleEndian.AppendUint32(nil, 2))
	sim.SetViewFinderJPEG(jpeg, 2)
	simCanonTestOpAdvertised(t, ctx, cli, canon.OpGetViewFinderData, canon.OpCanonSetDevicePropValue)
	vf := canon.NewViewFinder(cli)
	if err := vf.Start(ctx, canon.ViewFinderConfig{}); err != nil {
		t.Fatal(err)
	}
	for _, prop := range []struct{ code, want uint32 }{{canon.PropVFOutput, 3}, {canon.PropCaptureDestination, 4}} {
		got, err := cli.GetDevicePropUint32(ctx, prop.code)
		if err != nil || got != prop.want {
			t.Fatalf("active property %04x: %d, %v", prop.code, got, err)
		}
	}
	frame, err := vf.WaitForFrame(ctx, 2*time.Second)
	if err != nil || !bytes.Equal(frame.JPEG, jpeg) || len(frame.Raw) != len(jpeg)+8 ||
		binary.LittleEndian.Uint32(frame.Raw) != uint32(len(frame.Raw)) || binary.LittleEndian.Uint32(frame.Raw[4:]) != 1 {
		t.Fatalf("frame: %+v, %v", frame, err)
	}
	if err := vf.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := vf.Stop(ctx); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	for _, prop := range []struct{ code, want uint32 }{{canon.PropVFOutput, 1}, {canon.PropCaptureDestination, 2}} {
		got, err := cli.GetDevicePropUint32(ctx, prop.code)
		if err != nil || got != prop.want {
			t.Fatalf("restored property %04x: %d, %v", prop.code, got, err)
		}
	}
}

func TestSimCanonRemote(t *testing.T) {
	sim, cli, eos, ctx := simCanonTestSession(t)
	sim.EnableCanonRemote()
	simCanonTestOpAdvertised(t, ctx, cli, canon.OpRemoteReleaseOn, canon.OpRemoteReleaseOff, canon.OpBulbStart, canon.OpBulbEnd, canon.OpDriveLens, canon.OpKeepDeviceOn)
	if err := eos.RemoteReleaseOn(ctx, canon.RemoteReleaseFullPress); err != nil {
		t.Fatal(err)
	}
	if state := sim.CanonRemoteState(); !state.Pressed || state.ReleaseMode != canon.RemoteReleaseFullPress {
		t.Fatalf("pressed state: %+v", state)
	}
	if err := eos.RemoteReleaseOff(ctx, canon.RemoteReleaseFullPress); err != nil {
		t.Fatal(err)
	}
	if err := eos.BulbStart(ctx); err != nil {
		t.Fatal(err)
	}
	if state := sim.CanonRemoteState(); !state.BulbActive {
		t.Fatalf("bulb start: %+v", state)
	}
	if err := eos.BulbEnd(ctx); err != nil {
		t.Fatal(err)
	}
	if err := eos.DriveLens(ctx, canon.DriveLensReverse|4); err != nil {
		t.Fatal(err)
	}
	if err := eos.KeepDeviceOn(ctx); err != nil {
		t.Fatal(err)
	}
	want := ptpsim.CanonRemoteState{
		ReleaseMode: canon.RemoteReleaseFullPress, PressCount: 1, ReleaseCount: 1,
		BulbStartCount: 1, BulbEndCount: 1, LastDriveStep: canon.DriveLensReverse | 4,
		DriveCount: 1, KeepOnCount: 1,
	}
	if state := sim.CanonRemoteState(); state != want {
		t.Fatalf("remote state=%+v want %+v", state, want)
	}
}
