package ptpcat

import (
	"context"
	"sync"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// MemoryCacheStore keeps per-key object metadata snapshots in memory.
type MemoryCacheStore struct {
	mu   sync.Mutex
	data map[string]map[uint32]ptp.ObjectInfo
}

// NewMemoryCacheStore creates an empty, concurrency-safe cache store.
func NewMemoryCacheStore() *MemoryCacheStore {
	return &MemoryCacheStore{data: make(map[string]map[uint32]ptp.ObjectInfo)}
}

// LoadObjectCache returns an independent snapshot for the given key.
func (s *MemoryCacheStore) LoadObjectCache(_ context.Context, key string) (map[uint32]ptp.ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyObjectCache(s.data[key]), nil
}

// ReplaceObjectCache replaces one key's snapshot without retaining the caller's map.
func (s *MemoryCacheStore) ReplaceObjectCache(_ context.Context, key string, objects map[uint32]ptp.ObjectInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = make(map[string]map[uint32]ptp.ObjectInfo)
	}
	s.data[key] = copyObjectCache(objects)
	return nil
}

// Len counts cached object entries across all keys.
func (s *MemoryCacheStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, objects := range s.data {
		count += len(objects)
	}
	return count
}

func copyObjectCache(objects map[uint32]ptp.ObjectInfo) map[uint32]ptp.ObjectInfo {
	out := make(map[uint32]ptp.ObjectInfo, len(objects))
	for handle, info := range objects {
		out[handle] = info
	}
	return out
}

// CacheStoreFuncs adapts optional functions; nil loads return an empty map and nil replaces do nothing.
type CacheStoreFuncs struct {
	LoadObjectCacheFunc    func(context.Context, string) (map[uint32]ptp.ObjectInfo, error)
	ReplaceObjectCacheFunc func(context.Context, string, map[uint32]ptp.ObjectInfo) error
}

// LoadObjectCache calls LoadObjectCacheFunc, or returns an empty snapshot if unset.
func (f CacheStoreFuncs) LoadObjectCache(ctx context.Context, key string) (map[uint32]ptp.ObjectInfo, error) {
	if f.LoadObjectCacheFunc == nil {
		return map[uint32]ptp.ObjectInfo{}, nil
	}
	return f.LoadObjectCacheFunc(ctx, key)
}

// ReplaceObjectCache calls ReplaceObjectCacheFunc, or succeeds without saving if unset.
func (f CacheStoreFuncs) ReplaceObjectCache(ctx context.Context, key string, objects map[uint32]ptp.ObjectInfo) error {
	if f.ReplaceObjectCacheFunc == nil {
		return nil
	}
	return f.ReplaceObjectCacheFunc(ctx, key, objects)
}

var (
	_ CacheStore = (*MemoryCacheStore)(nil)
	_ CacheStore = CacheStoreFuncs{}
)
