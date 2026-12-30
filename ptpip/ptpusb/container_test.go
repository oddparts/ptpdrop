package ptpusb

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestContainerCommandRoundTripAndLimits(t *testing.T) {
	b, err := encodeCommand(0x101B, 7, []uint32{11, 22, 33})
	if err != nil {
		t.Fatal(err)
	}
	l, typ, code, tx, err := decodeHeader(b[:HeaderLen])
	if err != nil {
		t.Fatal(err)
	}
	if l != uint32(len(b)) || typ != TypeCommand || code != 0x101B || tx != 7 {
		t.Fatalf("unexpected header: l=%d typ=%d code=%x tx=%d", l, typ, code, tx)
	}
	body := b[HeaderLen:]
	ps, err := (&Container{Payload: body}).Params()
	if err != nil || len(ps) != 3 || ps[2] != 33 {
		t.Fatalf("params = %v, err = %v", ps, err)
	}
	if _, err := encodeCommand(0x1001, 1, make([]uint32, 6)); err == nil {
		t.Fatal("expected error for >5 command params")
	}
	if _, err := (&Container{Payload: make([]byte, 26)}).Params(); err == nil {
		t.Fatal("expected error for >5 decoded params")
	}
	if _, err := (&Container{Payload: []byte{1, 2, 3}}).Params(); err == nil {
		t.Fatal("expected error for non-aligned payload")
	}
	if _, _, _, _, err := decodeHeader(make([]byte, 12)); err == nil {
		t.Fatal("expected error for length < 12")
	}
}

func TestParseDeviceStatusAndExtendedEvent(t *testing.T) {
	ds := make([]byte, 8)
	binary.LittleEndian.PutUint16(ds[0:2], 8)
	binary.LittleEndian.PutUint16(ds[2:4], 0x2019)
	binary.LittleEndian.PutUint32(ds[4:8], 0x81)
	code, params, err := parseDeviceStatus(ds)
	if err != nil || code != 0x2019 || len(params) != 1 || params[0] != 0x81 {
		t.Fatalf("status parse failed: code=%x params=%v err=%v", code, params, err)
	}
	binary.LittleEndian.PutUint16(ds[0:2], 3)
	if _, _, err := parseDeviceStatus(ds); err == nil {
		t.Fatal("expected error for wLength < 4")
	}
	if _, _, err := parseDeviceStatus(ds[:3]); err == nil {
		t.Fatal("expected error for <4 bytes")
	}

	var ev bytes.Buffer
	ev.Write([]byte{0x02, 0x40}) // event code 0x4002
	ev.Write([]byte{0x05, 0, 0, 0})
	ev.Write([]byte{0x01, 0x00}) // 1 param
	ev.Write([]byte{0x04, 0x00}) // 4-byte size
	binary.Write(&ev, binary.LittleEndian, uint32(0x1234))
	ecode, etx, eps, err := parseExtendedEventData(ev.Bytes())
	if err != nil || ecode != 0x4002 || etx != 5 || len(eps) != 1 || eps[0] != 0x1234 {
		t.Fatalf("extended event parse: %x %x %v %v", ecode, etx, eps, err)
	}
	if _, _, _, err := parseExtendedEventData(ev.Bytes()[:9]); err == nil {
		t.Fatal("expected truncated extended event error")
	}
}

func FuzzDecodeHeader(f *testing.F) {
	b, _ := encodeCommand(0x1007, 3, []uint32{1, 2})
	f.Add(b[:HeaderLen])
	f.Add([]byte{12, 0, 0, 0, 1, 0, 1, 0, 1, 0, 0, 0})
	f.Add([]byte{0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, in []byte) {
		l, _, _, _, err := decodeHeader(in)
		if err == nil && l < HeaderLen {
			t.Fatalf("accepted tiny length %d", l)
		}
	})
}

func FuzzParseDeviceStatusAndEvent(f *testing.F) {
	f.Add([]byte{4, 0, 1, 0x20})
	f.Add([]byte{0x02, 0x40, 0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, in []byte) {
		_, _, _ = parseDeviceStatus(in)
		_, _, _, _ = parseExtendedEventData(in)
	})
}
