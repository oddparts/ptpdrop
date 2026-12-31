// Package catalog enumerates card object metadata efficiently with batch, cache and safe fallback.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

const (
	maxBatchBytes                    = uint32(0x200000) // 2 MiB max response budget per batch folder call.
	maxBatchFolders                  = 10000
	oiHandleTimeout                  = 20 * time.Second
	respAccessDenied          uint16 = 0x200F // PIMA Table 20 AccessDenied.
	respParameterNotSupported uint16 = 0x2006 // PIMA Table 20 ParameterNotSupported.
)

// CacheStore persists ObjectInfo entries per camera serial (*store.Store satisfies it).
type CacheStore interface {
	LoadObjectCache(ctx context.Context, serial string) (map[uint32]ptp.ObjectInfo, error)
	ReplaceObjectCache(ctx context.Context, serial string, objects map[uint32]ptp.ObjectInfo) error
}

// Stats records how one enumeration pass obtained metadata (for observability and benchmarks).
type Stats struct {
	Serial      string
	Handles     int
	FromCache   int
	FromBatch   int
	BatchCalls  int
	OICalls     int // Standard GetObjectInfo (0x1008) calls issued.
	SkippedGone int
	CacheValid  bool
	UsedBatch   bool
	Elapsed     time.Duration
}

// Options configures an enumeration pass.
type Options struct {
	StorageID  uint32 // 0 selects populated storage via GetStorageIDs.
	Serial     string // Optional known camera serial; otherwise read from DeviceInfo.
	DeviceInfo *ptp.DeviceInfo
	Progress   func(done, total int) // Optional progress callback for standard ObjectInfo fetches.
	Logger     *slog.Logger
}

// Enumerate returns metadata for every live handle on the selected storage.
// Completeness always comes from the ground-truth GetObjectHandles set: cached and batch
// sources only fill entries, and any handle still uncovered falls back to GetObjectInfo.
// Cache is written only after a complete pass so cancellations never persist partial metadata.
func Enumerate(ctx context.Context, cli *ptp.Client, st CacheStore, opts Options) (map[uint32]ptp.ObjectInfo, Stats, error) {
	start := time.Now()
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	stt := Stats{}

	dev := opts.DeviceInfo
	if dev == nil {
		var err error
		dev, err = cli.GetDeviceInfo(ctx)
		if err != nil {
			return nil, stt, fmt.Errorf("GetDeviceInfo: %w", err)
		}
	}
	serial := opts.Serial
	if serial == "" {
		serial = dev.SerialNumber
	}
	stt.Serial = serial

	sid, err := chooseStorage(ctx, cli, opts.StorageID)
	if err != nil {
		return nil, stt, err
	}

	handles, err := liveHandles(ctx, cli, sid)
	if err != nil {
		return nil, stt, err
	}
	sort.Slice(handles, func(i, j int) bool { return handles[i] < handles[j] })
	stt.Handles = len(handles)
	handleSet := make(map[uint32]bool, len(handles))
	for _, h := range handles {
		handleSet[h] = true
	}

	objects := map[uint32]ptp.ObjectInfo{}
	satisfied := map[uint32]bool{}

	if st != nil && len(handles) > 0 {
		if cached, cerr := st.LoadObjectCache(ctx, serial); cerr == nil && len(cached) > 0 {
			if warm, ok := loadValidatedCache(ctx, cli, cached, handles, handleSet, &stt); ok {
				stt.CacheValid = true
				for _, h := range handles {
					if c, exists := warm[h]; exists {
						objects[h] = c
						satisfied[h] = true
						if !c.IsFolder() {
							stt.FromCache++
						}
					}
				}
			}
		}
	}

	remaining := uncovered(handles, satisfied)
	batchSupported := hasOp(dev.OperationsSupported, canon.OpEOSGetObjectInfoEx)
	if batchSupported && len(remaining) > 0 {
		bm := batchCover(ctx, cli, sid, remaining, logger, &stt)
		for _, h := range remaining {
			if obj, ok := bm[h]; ok {
				objects[h] = obj
				satisfied[h] = true
				if !obj.IsFolder() {
					stt.FromBatch++
				}
			}
		}
	}

	remaining = uncovered(handles, satisfied)
	for i, h := range remaining {
		if err := ctx.Err(); err != nil {
			return nil, stt, fmt.Errorf("enumeration canceled: %w", err)
		}
		hctx, cancel := context.WithTimeout(ctx, oiHandleTimeout)
		info, gerr := cli.GetObjectInfo(hctx, h)
		cancel()
		stt.OICalls++
		if gerr != nil {
			if errors.Is(gerr, context.DeadlineExceeded) && ctx.Err() != nil {
				return nil, stt, fmt.Errorf("enumeration canceled: %w", ctx.Err())
			}
			if ptpip.IsResponseCode(gerr, ptp.RespInvalidObjectHandle) {
				stt.SkippedGone++
				continue
			}
			return nil, stt, fmt.Errorf("GetObjectInfo for handle %d: %w", h, gerr)
		}
		objects[h] = *info
		if opts.Progress != nil && ((i+1)%25 == 0 || i+1 == len(remaining)) {
			opts.Progress(i+1, len(remaining))
		}
	}

	if err := expandFolderChildren(ctx, cli, sid, objects, handleSet, &stt); err != nil {
		return nil, stt, err
	}
	stt.Handles = len(objects)

	if st != nil && ctx.Err() == nil {
		if err := st.ReplaceObjectCache(ctx, serial, objects); err != nil {
			logger.Debug("saving object_cache failed", "error", err)
		}
	}
	stt.Elapsed = time.Since(start)
	logger.Debug("card metadata enumerated",
		"handles", stt.Handles, "cache_valid", stt.CacheValid, "from_cache", stt.FromCache,
		"batch_calls", stt.BatchCalls, "from_batch", stt.FromBatch, "oi_calls", stt.OICalls, "elapsed_ms", stt.Elapsed.Milliseconds())
	return objects, stt, nil
}

// expandFolderChildren fetches child handles for folders already in objects to cover cameras
// whose aggregated GetObjectHandles parent=0 returns only top-level folders.
func expandFolderChildren(ctx context.Context, cli *ptp.Client, sid uint32, objects map[uint32]ptp.ObjectInfo, handleSet map[uint32]bool, stt *Stats) error {
	queue := make([]uint32, 0, len(objects))
	for h, obj := range objects {
		if obj.IsFolder() {
			queue = append(queue, h)
		}
	}
	visited := map[uint32]bool{}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("folder walk canceled: %w", err)
		}
		fh := queue[0]
		queue = queue[1:]
		if visited[fh] {
			continue
		}
		visited[fh] = true
		children, err := cli.GetObjectHandles(ctx, sid, 0, fh)
		if err != nil {
			return fmt.Errorf("listing folder handle %d: %w", fh, err)
		}
		for _, ch := range children {
			if _, known := objects[ch]; known {
				continue
			}
			hctx, cancel := context.WithTimeout(ctx, oiHandleTimeout)
			info, gerr := cli.GetObjectInfo(hctx, ch)
			cancel()
			stt.OICalls++
			if gerr != nil {
				if ptpip.IsResponseCode(gerr, ptp.RespInvalidObjectHandle) {
					stt.SkippedGone++
					continue
				}
				return fmt.Errorf("GetObjectInfo for folder child handle %d: %w", ch, gerr)
			}
			objects[ch] = *info
			handleSet[ch] = true
			if info.IsFolder() {
				queue = append(queue, ch)
			}
		}
	}
	return nil
}

func chooseStorage(ctx context.Context, cli *ptp.Client, storageID uint32) (uint32, error) {
	if storageID != 0 {
		return storageID, nil
	}
	sids, err := cli.GetStorageIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("GetStorageIDs: %w", err)
	}
	if len(sids) == 0 {
		return 0, errors.New("camera reports zero storage IDs")
	}
	sid := sids[0]
	for _, s := range sids {
		if s&1 != 0 {
			sid = s
			break
		}
	}
	return sid, nil
}

func liveHandles(ctx context.Context, cli *ptp.Client, sid uint32) ([]uint32, error) {
	hs, err := cli.GetObjectHandles(ctx, sid, 0, 0)
	if err != nil {
		if ptpip.IsResponseCode(err, respAccessDenied) || ptpip.IsResponseCode(err, respParameterNotSupported) {
			return cli.GetObjectHandles(ctx, sid, 0, 0xFFFFFFFF)
		}
		return nil, fmt.Errorf("GetObjectHandles: %w", err)
	}
	return hs, nil
}

// loadValidatedCache reuses cached non-folder entries only when every cached folder
// still exists in the live handle set and fresh folder ObjectInfo matches its cached copy.
func loadValidatedCache(ctx context.Context, cli *ptp.Client, cached map[uint32]ptp.ObjectInfo, handles []uint32, handleSet map[uint32]bool, stt *Stats) (map[uint32]ptp.ObjectInfo, bool) {
	fresh := make(map[uint32]ptp.ObjectInfo)
	for h, c := range cached {
		if !c.IsFolder() {
			continue
		}
		if !handleSet[h] {
			return nil, false
		}
		hctx, cancel := context.WithTimeout(ctx, oiHandleTimeout)
		info, err := cli.GetObjectInfo(hctx, h)
		cancel()
		stt.OICalls++
		if err != nil || info.Filename != c.Filename || info.Parent != c.Parent || info.Format != c.Format || info.CaptureDateRaw != c.CaptureDateRaw {
			return nil, false
		}
		fresh[h] = *info
	}
	out := make(map[uint32]ptp.ObjectInfo, len(cached))
	for _, h := range handles {
		if c, ok := cached[h]; ok && !c.IsFolder() {
			out[h] = c
		} else if f, ok := fresh[h]; ok {
			out[h] = f
		}
	}
	return out, true
}

// batchCover walks folders via EOS_GetObjectInfoEx (0x9109) filling only wanted handles.
// Folders that fail batch calls are skipped here and covered by standard fallback in caller.
func batchCover(ctx context.Context, cli *ptp.Client, sid uint32, remaining []uint32, logger *slog.Logger, stt *Stats) map[uint32]ptp.ObjectInfo {
	want := make(map[uint32]bool, len(remaining))
	for _, h := range remaining {
		want[h] = true
	}
	out := map[uint32]ptp.ObjectInfo{}

	rootParent := uint32(0xFFFFFFFF)
	rootEntries, err := fetchBatchFolder(ctx, cli, sid, rootParent, stt)
	if err != nil {
		rootParent = 0
		rootEntries, err = fetchBatchFolder(ctx, cli, sid, rootParent, stt)
	}
	if err != nil {
		logger.Debug("EOS batch root unavailable; using standard fallback for uncovered handles", "error", err)
		return out
	}
	stt.UsedBatch = true

	queue := []uint32{rootParent}
	visited := map[uint32]bool{}
	apply := func(entries []canon.EOSDirEntry, parent uint32) {
		for _, e := range entries {
			h := e.Handle
			oi := canon.EOSDirEntryToObjectInfo(e, parent, time.Local)
			oi.StorageID = sid
			if want[h] {
				if _, dup := out[h]; !dup {
					out[h] = oi
				}
			}
			if oi.IsFolder() && !visited[h] {
				queue = append(queue, h)
			}
		}
	}
	apply(rootEntries, rootParent)

	for len(queue) > 0 && len(visited) < maxBatchFolders {
		if ctx.Err() != nil {
			break
		}
		parent := queue[0]
		queue = queue[1:]
		if visited[parent] {
			continue
		}
		visited[parent] = true
		entries, ferr := fetchBatchFolder(ctx, cli, sid, parent, stt)
		if ferr != nil {
			logger.Debug("EOS batch folder failed; covering its handles via fallback", "parent", parent, "error", ferr)
			continue
		}
		apply(entries, parent)
	}
	return out
}

func fetchBatchFolder(ctx context.Context, cli *ptp.Client, sid, parent uint32, stt *Stats) ([]canon.EOSDirEntry, error) {
	hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	entries, err := canon.GetEOSObjectInfoEx(hctx, cli, sid, parent, maxBatchBytes)
	stt.BatchCalls++
	return entries, err
}

func uncovered(handles []uint32, satisfied map[uint32]bool) []uint32 {
	out := make([]uint32, 0, len(handles))
	for _, h := range handles {
		if !satisfied[h] {
			out = append(out, h)
		}
	}
	return out
}

func hasOp(ops []uint16, want uint16) bool {
	for _, op := range ops {
		if op == want {
			return true
		}
	}
	return false
}
