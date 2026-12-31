// Package catalog is the daemon compatibility wrapper around public ptpcat.
package catalog

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpcat"
)

const (
	respAccessDenied          uint16 = 0x200F
	respParameterNotSupported uint16 = 0x2006
)

// CacheStore persists ObjectInfo entries per camera serial.
type CacheStore = ptpcat.CacheStore

// Stats preserves the daemon enumeration statistics contract.
type Stats struct {
	Serial      string
	Handles     int
	FromCache   int
	FromBatch   int
	BatchCalls  int
	OICalls     int
	SkippedGone int
	CacheValid  bool
	UsedBatch   bool
	Elapsed     time.Duration
}

// Options configures a daemon enumeration pass.
type Options struct {
	StorageID  uint32
	Serial     string
	DeviceInfo *ptp.DeviceInfo
	// Progress is called with (done, total) during fallback ObjectInfo fetches.
	Progress func(done, total int)
	Logger   *slog.Logger
}

// Enumerate delegates enumeration to the public vendor-neutral package.
func Enumerate(ctx context.Context, cli *ptp.Client, st CacheStore, opts Options) (map[uint32]ptp.ObjectInfo, Stats, error) {
	dev := opts.DeviceInfo
	if dev == nil {
		var err error
		dev, err = cli.GetDeviceInfo(ctx)
		if err != nil {
			return nil, Stats{}, fmt.Errorf("GetDeviceInfo: %w", err)
		}
	}
	key := opts.Serial
	if key == "" {
		key = dev.SerialNumber
	}
	var batch ptpcat.BatchProvider
	if hasOp(dev.OperationsSupported, canon.OpEOSGetObjectInfoEx) {
		batch = canon.NewBatchProvider(cli)
	}
	res, err := ptpcat.Enumerate(ctx, cli, ptpcat.Options{StorageID: opts.StorageID, Cache: st, CacheKey: key, Batch: batch, DeviceInfo: dev, Progress: opts.Progress, Logger: opts.Logger})
	if err != nil {
		return nil, Stats{}, err
	}
	stats := Stats{
		Serial:      key,
		Handles:     res.Stats.Handles,
		FromCache:   res.Stats.FromCache,
		FromBatch:   res.Stats.FromBatch,
		BatchCalls:  res.Stats.BatchCalls,
		OICalls:     res.Stats.OICalls,
		SkippedGone: res.Stats.SkippedGone,
		CacheValid:  res.Stats.CacheValid,
		UsedBatch:   res.Stats.UsedBatch,
		Elapsed:     res.Stats.Elapsed,
	}
	return res.Objects, stats, nil
}

func hasOp(ops []uint16, want uint16) bool {
	for _, op := range ops {
		if op == want {
			return true
		}
	}
	return false
}
