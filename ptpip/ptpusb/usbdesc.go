package ptpusb

import (
	"encoding/binary"
	"errors"
)

// USBInterface is a Still Image (PTP) interface and its bulk/interrupt endpoints.
type USBInterface struct {
	InterfaceNumber  uint8
	AltSetting       uint8
	Protocol         uint8
	BulkIn           uint8
	BulkOut          uint8
	InterruptIn      uint8
	BulkInMaxPacket  uint16
	BulkOutMaxPacket uint16
}

// ParseStillImageInterface scans raw configuration descriptor bytes for a Still Image
// class 0x06 subclass 0x01 interface with bulk IN/OUT endpoints (and optional interrupt IN).
func ParseStillImageInterface(desc []byte) (USBInterface, error) {
	var best USBInterface
	foundIface := false
	var cur USBInterface
	inCandidate := false

	flush := func() {
		if inCandidate && cur.BulkIn != 0 && cur.BulkOut != 0 && !foundIface {
			best = cur
			foundIface = true
		}
	}

	for off := 0; off < len(desc); {
		if off+2 > len(desc) {
			return USBInterface{}, errors.New("ptpusb: trailing byte in descriptor stream")
		}
		l := int(desc[off])
		t := desc[off+1]
		if l < 2 || off+l > len(desc) {
			return USBInterface{}, errors.New("ptpusb: malformed descriptor length")
		}
		d := desc[off : off+l]
		switch t {
		case 4: // INTERFACE
			flush()
			cur = USBInterface{}
			inCandidate = false
			if l >= 9 && d[5] == 0x06 && d[6] == 0x01 {
				cur.InterfaceNumber = d[2]
				cur.AltSetting = d[3]
				cur.Protocol = d[7]
				inCandidate = true
			}
		case 5: // ENDPOINT
			if inCandidate && l >= 7 {
				ep := d[2]
				attr := d[3] & 0x03
				mp := binary.LittleEndian.Uint16(d[4:6])
				switch {
				case attr == 2 && ep&0x80 != 0:
					cur.BulkIn = ep
					cur.BulkInMaxPacket = mp
				case attr == 2 && ep&0x80 == 0:
					cur.BulkOut = ep
					cur.BulkOutMaxPacket = mp
				case attr == 3 && ep&0x80 != 0:
					cur.InterruptIn = ep
				}
			}
		}
		off += l
	}
	flush()
	if !foundIface {
		return USBInterface{}, errors.New("ptpusb: no Still Image class 6 subclass 1 interface with bulk endpoints found")
	}
	return best, nil
}
