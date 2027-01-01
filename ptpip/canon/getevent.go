package canon

import (
	"context"
	"encoding/binary"
	"fmt"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Canon EOS GetEvent record types are distinct from standard PIMA event codes.
const (
	EOSEventObjectAddedEx         uint32 = 0xC181
	EOSEventObjectRemoved         uint32 = 0xC182
	EOSEventRequestObjectTransfer uint32 = 0xC186
	EOSEventObjectInfoChangedEx   uint32 = 0xC187
	EOSEventPropValueChanged      uint32 = 0xC189
	EOSEventAvailListChanged      uint32 = 0xC18A
	EOSEventInfoCheckComplete     uint32 = 0xC1A4
)

// EOSEventRecord retains the complete bytes after its eight-byte header, including unknown vendor fields.
type EOSEventRecord struct {
	Type    uint32
	Size    uint32 // Size includes the eight-byte header; records need not be word-aligned.
	Payload []byte
}

// MarshalBinary returns the original wire record when Size and Payload agree.
func (r EOSEventRecord) MarshalBinary() ([]byte, error) {
	if r.Size < 8 || uint64(r.Size)-8 != uint64(len(r.Payload)) {
		return nil, fmt.Errorf("canon: invalid EOS record size %d for payload of %d bytes", r.Size, len(r.Payload))
	}
	out := make([]byte, 8+len(r.Payload))
	binary.LittleEndian.PutUint32(out, r.Size)
	binary.LittleEndian.PutUint32(out[4:], r.Type)
	copy(out[8:], r.Payload)
	return out, nil
}

// ParseEOSEvents reads packed little-endian records until a size-eight, type-zero terminator.
// An empty data phase is idle; the terminator may be followed by one zero word as in vcam.
func ParseEOSEvents(data []byte) ([]EOSEventRecord, error) {
	if len(data) == 0 {
		return nil, nil
	}
	records := make([]EOSEventRecord, 0, 4)
	for offset := 0; offset < len(data); {
		if len(data)-offset < 8 {
			return nil, fmt.Errorf("canon: truncated EOS record header at %d", offset)
		}
		size := binary.LittleEndian.Uint32(data[offset:])
		typ := binary.LittleEndian.Uint32(data[offset+4:])
		if size < 8 || uint64(size) > uint64(len(data)-offset) {
			return nil, fmt.Errorf("canon: invalid EOS record size %d at %d", size, offset)
		}
		if typ == 0 {
			if size != 8 || (len(data)-offset != 8 && (len(data)-offset != 12 || binary.LittleEndian.Uint32(data[offset+8:]) != 0)) {
				return nil, fmt.Errorf("canon: invalid EOS terminator at %d", offset)
			}
			return records, nil
		}
		records = append(records, EOSEventRecord{
			Type: typ, Size: size, Payload: append([]byte(nil), data[offset+8:offset+int(size)]...),
		})
		offset += int(size)
	}
	return nil, fmt.Errorf("canon: missing EOS terminator")
}

// GetEvent polls without changing EOS mode; callers enable remote/event mode explicitly if needed.
func (e *EOS) GetEvent(ctx context.Context) ([]EOSEventRecord, error) {
	data, _, err := e.cli.Execute(ctx, OpGetEvent, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("canon: GetEvent: %w", err)
	}
	return ParseEOSEvents(data)
}

// MapEOSEvent translates only EOS records with verified PIMA-compatible handle semantics.
// EOS records have no wire transaction ID; all other types remain available on Records.
func MapEOSEvent(rec EOSEventRecord) (ptp.Event, bool) {
	var code uint16
	switch rec.Type {
	case EOSEventObjectAddedEx:
		code = ptp.EventObjectAdded
	case EOSEventRequestObjectTransfer:
		code = ptp.EventRequestObjectTransfer
	default:
		return ptp.Event{}, false
	}
	if len(rec.Payload) < 4 {
		return ptp.Event{}, false
	}
	return ptp.Event{Code: code, Params: []uint32{binary.LittleEndian.Uint32(rec.Payload)}}, true
}
