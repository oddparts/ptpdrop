package ptpusb

import (
	"testing"
)

func TestParseStillImageInterface(t *testing.T) {
	var d []byte
	add := func(b ...byte) { d = append(d, b...) }
	// Decoy non-PTP interface first (class 1 audio) with bulk endpoints that must be ignored.
	add(9, 4, 0, 0, 2, 1, 1, 0, 0)
	add(7, 5, 0x81, 2, 0x40, 0x01, 0)
	add(7, 5, 0x02, 2, 0x40, 0x01, 0)
	// PTP Still Image interface number 3 with 3 endpoints.
	add(9, 4, 3, 0, 3, 6, 1, 1, 0)
	add(7, 5, 0x81, 2, 0x00, 0x02, 0) // bulk in 0x81 mp 512
	add(7, 5, 0x02, 2, 0x00, 0x02, 0) // bulk out 0x02 mp 512
	add(7, 5, 0x83, 3, 0x08, 0x00, 1) // interrupt in 0x83

	got, err := ParseStillImageInterface(d)
	if err != nil {
		t.Fatal(err)
	}
	if got.InterfaceNumber != 3 || got.BulkIn != 0x81 || got.BulkOut != 0x02 || got.InterruptIn != 0x83 || got.BulkInMaxPacket != 512 {
		t.Fatalf("unexpected parsed interface: %+v", got)
	}

	if _, err := ParseStillImageInterface([]byte{9, 4, 0, 0, 0, 1, 1, 0, 0}); err == nil {
		t.Fatal("expected no-interface error")
	}
	bad := append([]byte(nil), d...)
	bad = append(bad, 1)
	if _, err := ParseStillImageInterface(bad); err == nil {
		t.Fatal("expected malformed descriptor error")
	}
}
