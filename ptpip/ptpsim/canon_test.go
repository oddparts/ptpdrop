package ptpsim

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestCanonEventQueue(t *testing.T) {
	for _, trailer := range []bool{false, true} {
		s := New(Config{})
		if handled, _, _ := s.handleCanonOp(opEOSGetEvent, nil, nil); handled {
			t.Fatal("events should be opt-in")
		}
		s.EnableCanonEvents(CanonEventOptions{AddObjectEvents: true, VcamTrailer: trailer})
		h := s.AddFile("DCIM/A.JPG", []byte{1}, time.Now())
		s.EmitEOSGetEvent(0xC189, 0xD1B0, 3)
		s.AddFile("DCIM/A.JPG", []byte{2}, time.Now())
		good, code, out := s.handleCanonOp(opEOSGetEvent, nil, nil)
		want := append(canonEventRecord(eventEOSObjectAddedEx, h), canonEventRecord(0xC189, 0xD1B0, 3)...)
		want = append(want, canonEventRecord(eventEOSObjectAddedEx, h)...)
		want = append(want, canonEventRecord(0)...)
		if trailer {
			want = append(want, 0, 0, 0, 0)
		}
		if !good || code != ptp.RespOK || !bytes.Equal(out, want) {
			t.Fatalf("trailer=%v: got handled=%v code=%x data=%x, want %x", trailer, good, code, out, want)
		}
		_, _, idle := s.handleCanonOp(opEOSGetEvent, nil, nil)
		if !bytes.Equal(idle, want[len(want)-8-4*boolToInt(trailer):]) {
			t.Fatalf("idle with trailer=%v: %x", trailer, idle)
		}
	}
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func TestCanonViewFinderAndProps(t *testing.T) {
	s := New(Config{})
	jpeg := []byte{0xff, 0xd8, 0xff, 0xd9}
	s.SetViewFinderJPEG(jpeg, 2)
	jpeg[0] = 0
	for range 2 {
		handled, code, data := s.handleCanonOp(opEOSGetViewFinderData, []uint32{0x200000}, nil)
		if !handled || code != respCanonNotReady || data != nil {
			t.Fatalf("warmup: %v %x %x", handled, code, data)
		}
	}
	_, code, frame := s.handleCanonOp(opEOSGetViewFinderData, []uint32{0x200000}, nil)
	if code != ptp.RespOK || binary.LittleEndian.Uint32(frame) != uint32(len(frame)) || binary.LittleEndian.Uint32(frame[4:]) != 1 ||
		!bytes.Equal(frame[8:], []byte{0xff, 0xd8, 0xff, 0xd9}) {
		t.Fatalf("invalid frame container: %x (response %x)", frame, code)
	}
	for _, bad := range [][]byte{nil, make([]byte, 11), {11, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0}} {
		handled, code, _ := s.handleCanonOp(opEOSSetDevicePropValue, nil, bad)
		if !handled || code != ptp.RespGeneralError {
			t.Fatalf("malformed property %x: %v %x", bad, handled, code)
		}
	}
	value := make([]byte, 12)
	binary.LittleEndian.PutUint32(value, 12)
	binary.LittleEndian.PutUint32(value[4:], 0xD1B0)
	binary.LittleEndian.PutUint32(value[8:], 3)
	_, code, _ = s.handleCanonOp(opEOSSetDevicePropValue, nil, value)
	if code != ptp.RespOK || !bytes.Equal(s.props[0xD1B0], value[8:]) {
		t.Fatalf("property not stored: %x, response %x", s.props[0xD1B0], code)
	}
	s.SetViewFinderJPEG(nil, 0)
	if handled, _, _ := s.handleCanonOp(opEOSGetViewFinderData, nil, nil); handled {
		t.Fatal("nil JPEG did not disable viewfinder")
	}
}

func TestCanonRemoteSnapshot(t *testing.T) {
	s := New(Config{})
	if handled, _, _ := s.handleCanonOp(opEOSBulbStart, nil, nil); handled {
		t.Fatal("remote should be opt-in")
	}
	s.EnableCanonRemote()
	for _, op := range []struct {
		code   uint16
		params []uint32
	}{
		{opEOSRemoteReleaseOn, []uint32{2, 0}},
		{opEOSBulbStart, nil},
		{opEOSDriveLens, []uint32{0x8004}},
		{opEOSKeepDeviceOn, nil},
		{opEOSBulbEnd, nil},
		{opEOSRemoteReleaseOff, []uint32{2}},
	} {
		handled, code, data := s.handleCanonOp(op.code, op.params, nil)
		if !handled || code != ptp.RespOK || data != nil {
			t.Fatalf("remote %x: %v %x %x", op.code, handled, code, data)
		}
	}
	want := CanonRemoteState{
		ReleaseMode: 2, PressCount: 1, ReleaseCount: 1, BulbStartCount: 1,
		BulbEndCount: 1, LastDriveStep: 0x8004, DriveCount: 1, KeepOnCount: 1,
	}
	if state := s.CanonRemoteState(); state != want {
		t.Fatalf("state=%+v want %+v", state, want)
	}
}
