// Package ptpcat enumerates object metadata from PTP storages.
package ptpcat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// BatchEntry pairs a camera handle with metadata returned by a batch operation.
type BatchEntry struct {
	Handle uint32
	Info   ptp.ObjectInfo
}

// BatchProvider supplies one directory listing. parentHandle is the camera's
// directory handle; root is represented by 0xffffffff, as in Canon's 0x9109.
type BatchProvider interface {
	BatchFolder(context.Context, uint32, uint32) ([]BatchEntry, error)
}

// CacheStore loads and replaces object metadata snapshots by camera key.
type CacheStore interface {
	LoadObjectCache(context.Context, string) (map[uint32]ptp.ObjectInfo, error)
	ReplaceObjectCache(context.Context, string, map[uint32]ptp.ObjectInfo) error
}

// Options configures an enumeration pass.
type Options struct {
	StorageID  uint32
	Cache      CacheStore
	CacheKey   string
	Batch      BatchProvider
	DeviceInfo *ptp.DeviceInfo
	Progress   func(done, total int)
	Logger     *slog.Logger
}

// Entry is an object and its stable camera handle and root-relative path.
type Entry struct {
	Handle uint32
	Info   ptp.ObjectInfo
	Path   string
}

// Stats records how metadata was obtained.
type Stats struct {
	StorageID   uint32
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

// Result is a complete snapshot of the selected storage.
type Result struct {
	Objects map[uint32]ptp.ObjectInfo
	Entries []Entry
	Stats   Stats
}

// Enumerate returns metadata for every live object handle on one storage.
func Enumerate(ctx context.Context, cli *ptp.Client, opts Options) (*Result, error) {
	started := time.Now()
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	var err error
	if opts.DeviceInfo == nil {
		if _, err = cli.GetDeviceInfo(ctx); err != nil {
			return nil, fmt.Errorf("GetDeviceInfo: %w", err)
		}
	}
	sid, err := storageID(ctx, cli, opts.StorageID)
	if err != nil {
		return nil, err
	}
	handles, err := rootHandles(ctx, cli, sid)
	if err != nil {
		return nil, err
	}
	sort.Slice(handles, func(i, j int) bool { return handles[i] < handles[j] })
	live := make(map[uint32]bool, len(handles))
	for _, h := range handles {
		live[h] = true
	}
	objects := make(map[uint32]ptp.ObjectInfo, len(handles))
	filled := make(map[uint32]bool, len(handles))
	st := Stats{StorageID: sid, Handles: len(handles)}

	if opts.Cache != nil && opts.CacheKey != "" {
		if cached, loadErr := opts.Cache.LoadObjectCache(ctx, opts.CacheKey); loadErr == nil {
			if valid, ok := validateCache(ctx, cli, cached, live, &st); ok {
				st.CacheValid = true
				for _, h := range handles {
					if v, exists := valid[h]; exists {
						objects[h], filled[h] = v, true
						if !v.IsFolder() {
							st.FromCache++
						}
					}
				}
			}
		}
	}
	if opts.Batch != nil && len(filled) < len(handles) {
		batchObjects(ctx, opts.Batch, sid, live, objects, filled, &st)
	}
	remaining := make([]uint32, 0, len(handles))
	for _, h := range handles {
		if !filled[h] {
			remaining = append(remaining, h)
		}
	}
	for i, h := range remaining {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("enumeration canceled: %w", err)
		}
		info, getErr := cli.GetObjectInfo(ctx, h)
		st.OICalls++
		if getErr != nil {
			if ptpip.IsResponseCode(getErr, ptp.RespInvalidObjectHandle) {
				st.SkippedGone++
				continue
			}
			return nil, fmt.Errorf("GetObjectInfo for handle %d: %w", h, getErr)
		}
		objects[h], filled[h] = *info, true
		if opts.Progress != nil {
			opts.Progress(i+1, len(remaining))
		}
	}
	if err := expand(ctx, cli, sid, objects, live, &st); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("enumeration canceled: %w", err)
	}
	st.Handles = len(objects)
	if opts.Cache != nil && opts.CacheKey != "" && ctx.Err() == nil {
		if saveErr := opts.Cache.ReplaceObjectCache(ctx, opts.CacheKey, objects); saveErr != nil {
			logger.Debug("saving object cache failed", "error", saveErr)
		}
	}
	result := &Result{Objects: objects, Stats: st}
	result.Entries = makeEntries(objects)
	result.Stats.Elapsed = time.Since(started)
	return result, nil
}

func storageID(ctx context.Context, cli *ptp.Client, requested uint32) (uint32, error) {
	if requested != 0 {
		return requested, nil
	}
	ids, err := cli.GetStorageIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("GetStorageIDs: %w", err)
	}
	if len(ids) == 0 {
		return 0, errors.New("camera reports zero storage IDs")
	}
	return ids[0], nil
}

func rootHandles(ctx context.Context, cli *ptp.Client, sid uint32) ([]uint32, error) {
	hs, err := cli.GetObjectHandles(ctx, sid, 0, 0)
	if err == nil {
		return hs, nil
	}
	if ptpip.IsResponseCode(err, ptp.RespAccessDenied) || ptpip.IsResponseCode(err, ptp.RespParameterNotSupported) {
		hs, err = cli.GetObjectHandles(ctx, sid, 0, 0xffffffff)
	}
	if err != nil {
		return nil, fmt.Errorf("GetObjectHandles: %w", err)
	}
	return hs, nil
}

func validateCache(ctx context.Context, cli *ptp.Client, cached map[uint32]ptp.ObjectInfo, live map[uint32]bool, st *Stats) (map[uint32]ptp.ObjectInfo, bool) {
	folders := make(map[uint32]ptp.ObjectInfo)
	for h, info := range cached {
		if !info.IsFolder() {
			continue
		}
		if !live[h] {
			return nil, false
		}
		fresh, err := cli.GetObjectInfo(ctx, h)
		st.OICalls++
		// Batch folder timestamps can differ from GetObjectInfo; stable identity fields validate the folder.
		if err != nil || fresh.Filename != info.Filename || fresh.Parent != info.Parent || fresh.Format != info.Format || fresh.AssociationType != info.AssociationType {
			return nil, false
		}
		folders[h] = *fresh
	}
	out := make(map[uint32]ptp.ObjectInfo, len(cached))
	for h := range live {
		if f, ok := folders[h]; ok {
			out[h] = f
		} else if c, ok := cached[h]; ok && !c.IsFolder() {
			out[h] = c
		}
	}
	return out, true
}

func batchObjects(ctx context.Context, provider BatchProvider, sid uint32, live map[uint32]bool, objects map[uint32]ptp.ObjectInfo, filled map[uint32]bool, st *Stats) {
	root := uint32(0xffffffff)
	entries, err := provider.BatchFolder(ctx, sid, root)
	st.BatchCalls++
	if err != nil {
		entries, err = provider.BatchFolder(ctx, sid, 0)
		st.BatchCalls++
	}
	if err != nil {
		return
	}
	st.UsedBatch = true
	queue := []uint32{root}
	seen := make(map[uint32]bool)
	apply := func(parent uint32, es []BatchEntry) {
		for _, entry := range es {
			if !live[entry.Handle] {
				continue
			}
			info := entry.Info
			if info.Parent == 0 && parent != root {
				info.Parent = parent
			}
			if !filled[entry.Handle] {
				objects[entry.Handle], filled[entry.Handle] = info, true
				if !info.IsFolder() {
					st.FromBatch++
				}
			}
			if info.IsFolder() && !seen[entry.Handle] {
				queue = append(queue, entry.Handle)
			}
		}
	}
	apply(root, entries)
	seen[root] = true
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		if seen[parent] {
			continue
		}
		seen[parent] = true
		es, callErr := provider.BatchFolder(ctx, sid, parent)
		st.BatchCalls++
		if callErr != nil {
			continue
		}
		apply(parent, es)
	}
}

func expand(ctx context.Context, cli *ptp.Client, sid uint32, objects map[uint32]ptp.ObjectInfo, live map[uint32]bool, st *Stats) error {
	queue := make([]uint32, 0)
	for h, info := range objects {
		if info.IsFolder() {
			queue = append(queue, h)
		}
	}
	seen := make(map[uint32]bool)
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("folder walk canceled: %w", err)
		}
		parent := queue[0]
		queue = queue[1:]
		if seen[parent] {
			continue
		}
		seen[parent] = true
		children, err := cli.GetObjectHandles(ctx, sid, 0, parent)
		if err != nil {
			if ptpip.IsResponseCode(err, ptp.RespInvalidObjectHandle) {
				continue
			}
			return fmt.Errorf("listing folder handle %d: %w", parent, err)
		}
		for _, h := range children {
			if _, exists := objects[h]; exists {
				continue
			}
			live[h] = true
			info, getErr := cli.GetObjectInfo(ctx, h)
			st.OICalls++
			if getErr != nil {
				if ptpip.IsResponseCode(getErr, ptp.RespInvalidObjectHandle) {
					st.SkippedGone++
					continue
				}
				return getErr
			}
			objects[h] = *info
			if info.IsFolder() {
				queue = append(queue, h)
			}
		}
	}
	return nil
}

func makeEntries(objects map[uint32]ptp.ObjectInfo) []Entry {
	paths := make(map[uint32]string, len(objects))
	var path func(uint32, map[uint32]bool) string
	path = func(h uint32, visiting map[uint32]bool) string {
		if p, ok := paths[h]; ok {
			return p
		}
		if visiting[h] {
			return ""
		}
		visiting[h] = true
		info, ok := objects[h]
		if !ok {
			return ""
		}
		name := strings.Trim(info.Filename, "/")
		parent := info.Parent
		if parent == 0 || objects[parent].Filename == "" {
			paths[h] = name
			return name
		}
		base := path(parent, visiting)
		if base == "" {
			paths[h] = name
			return name
		}
		paths[h] = base + "/" + name
		return paths[h]
	}
	out := make([]Entry, 0, len(objects))
	for h, info := range objects {
		out = append(out, Entry{Handle: h, Info: info, Path: path(h, map[uint32]bool{})})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path == out[j].Path {
			return out[i].Handle < out[j].Handle
		}
		return out[i].Path < out[j].Path
	})
	return out
}
