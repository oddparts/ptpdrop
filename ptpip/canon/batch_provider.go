package canon

import (
	"context"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpcat"
)

const maxBatchBytes = uint32(0x200000) // 2 MiB response budget per folder batch call.

// BatchProvider adapts Canon EOS GetObjectInfoEx (0x9109) to ptpcat.
type BatchProvider struct {
	CLI *ptp.Client
}

// NewBatchProvider returns a Canon batch directory provider.
func NewBatchProvider(cli *ptp.Client) *BatchProvider { return &BatchProvider{CLI: cli} }

// BatchFolder lists one directory. The root sentinel is 0xffffffff, matching
// the verified EOS operation convention used by the catalog enumerator.
func (p *BatchProvider) BatchFolder(ctx context.Context, storageID, parentHandle uint32) ([]ptpcat.BatchEntry, error) {
	hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	entries, err := GetEOSObjectInfoEx(hctx, p.CLI, storageID, parentHandle, maxBatchBytes)
	if err != nil {
		return nil, err
	}
	out := make([]ptpcat.BatchEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, ptpcat.BatchEntry{Handle: entry.Handle, Info: EOSDirEntryToObjectInfo(entry, parentHandle, time.Local)})
	}
	return out, nil
}
