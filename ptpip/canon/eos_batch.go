package canon

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// OpEOSGetObjectInfoEx is Canon's batch directory object-info operation.
const OpEOSGetObjectInfoEx uint16 = 0x9109

const (
	eosBatchHeaderLen = 4
	eosBatchMinRecLen = 56
	eosFormatAssoc    = 0x3001
	eosRootHandle     = 0xFFFFFFFF
)

// ErrMalformedEOSBatch reports a truncated or structurally invalid batch payload.
var ErrMalformedEOSBatch = errors.New("malformed EOS GetObjectInfoEx payload")

// EOSDirEntry is one directory entry decoded from GetObjectInfoEx.
type EOSDirEntry struct {
	Handle           uint32
	StorageID        uint32
	Format           uint16
	ProtectionStatus uint16
	Size             uint32
	Name             string
	Epoch            uint32
}

// ParseEOSGetObjectInfoEx decodes a GetObjectInfoEx batch directory payload.
func ParseEOSGetObjectInfoEx(data []byte) ([]EOSDirEntry, error) {
	if len(data) < eosBatchHeaderLen {
		return nil, fmt.Errorf("%w: payload too short (%d bytes)", ErrMalformedEOSBatch, len(data))
	}
	count := binary.LittleEndian.Uint32(data[0:4])
	if uint64(count) > uint64(len(data)-eosBatchHeaderLen)/eosBatchMinRecLen {
		return nil, fmt.Errorf("%w: count %d exceeds payload capacity", ErrMalformedEOSBatch, count)
	}
	entries := make([]EOSDirEntry, 0, int(count))
	off := eosBatchHeaderLen
	for i := uint32(0); i < count; i++ {
		if off+eosBatchMinRecLen > len(data) {
			return nil, fmt.Errorf("%w: record %d header out of bounds", ErrMalformedEOSBatch, i)
		}
		recSize := int(binary.LittleEndian.Uint32(data[off : off+4]))
		if recSize < eosBatchMinRecLen || uint64(off)+uint64(recSize) > uint64(len(data)) {
			return nil, fmt.Errorf("%w: record %d invalid size %d", ErrMalformedEOSBatch, i, recSize)
		}
		prot := binary.LittleEndian.Uint16(data[off+14 : off+16])
		if prot == 0 && data[off+20]&1 != 0 {
			prot = 1
		}
		nameBytes := data[off+36 : off+52]
		if nul := bytes.IndexByte(nameBytes, 0); nul >= 0 {
			nameBytes = nameBytes[:nul]
		}
		entries = append(entries, EOSDirEntry{
			Handle:           binary.LittleEndian.Uint32(data[off+4 : off+8]),
			StorageID:        binary.LittleEndian.Uint32(data[off+8 : off+12]),
			Format:           binary.LittleEndian.Uint16(data[off+12 : off+14]),
			ProtectionStatus: prot,
			Size:             binary.LittleEndian.Uint32(data[off+24 : off+28]),
			Name:             strings.TrimRight(string(nameBytes), " "),
			Epoch:            binary.LittleEndian.Uint32(data[off+52 : off+56]),
		})
		off += recSize
	}
	if off != len(data) {
		return nil, fmt.Errorf("%w: %d trailing bytes", ErrMalformedEOSBatch, len(data)-off)
	}
	return entries, nil
}

// GetEOSObjectInfoEx fetches and decodes a batch directory listing from c.
func GetEOSObjectInfoEx(ctx context.Context, c *ptp.Client, storageID, parentHandle, maxBytes uint32) ([]EOSDirEntry, error) {
	data, _, err := c.Execute(ctx, OpEOSGetObjectInfoEx, []uint32{storageID, parentHandle, maxBytes}, nil)
	if err != nil {
		return nil, err
	}
	return ParseEOSGetObjectInfoEx(data)
}

// EOSDirEntryToObjectInfo converts a batch entry to an ObjectInfo under requestedParent.
func EOSDirEntryToObjectInfo(e EOSDirEntry, requestedParent uint32, loc *time.Location) ptp.ObjectInfo {
	if loc == nil {
		loc = time.Local
	}
	parent := requestedParent
	if parent == eosRootHandle {
		parent = 0
	}
	assocType := uint16(0)
	if e.Format == eosFormatAssoc {
		assocType = 1
	}
	dateRaw := time.Unix(int64(e.Epoch), 0).In(loc).Format("20060102T150405")
	return ptp.ObjectInfo{
		StorageID:           e.StorageID,
		Format:              e.Format,
		ProtectionStatus:    e.ProtectionStatus,
		Size:                uint64(e.Size),
		Parent:              parent,
		AssociationType:     assocType,
		Filename:            e.Name,
		CaptureDateRaw:      dateRaw,
		ModificationDateRaw: dateRaw,
	}
}
