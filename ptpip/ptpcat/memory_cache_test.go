package ptpcat_test

import (
	"context"
	"sync"
	"testing"

	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpcat"
)

func TestMemoryCacheStoreSnapshotsAndKeys(t *testing.T) {
	cache := ptpcat.NewMemoryCacheStore()
	ctx := context.Background()
	original := map[uint32]ptp.ObjectInfo{1: {Filename: "one"}}
	if err := cache.ReplaceObjectCache(ctx, "first", original); err != nil {
		t.Fatal(err)
	}
	original[1] = ptp.ObjectInfo{Filename: "mutated"}
	if err := cache.ReplaceObjectCache(ctx, "second", map[uint32]ptp.ObjectInfo{2: {Filename: "two"}}); err != nil {
		t.Fatal(err)
	}
	got, err := cache.LoadObjectCache(ctx, "first")
	if err != nil || got[1].Filename != "one" || cache.Len() != 2 {
		t.Fatalf("load=%v, err=%v, len=%d", got, err, cache.Len())
	}
	delete(got, 1)
	got, _ = cache.LoadObjectCache(ctx, "first")
	if len(got) != 1 {
		t.Fatal("load modified stored snapshot")
	}
	if err := cache.ReplaceObjectCache(ctx, "first", nil); err != nil || cache.Len() != 1 {
		t.Fatalf("replace err=%v, len=%d", err, cache.Len())
	}
}

func TestMemoryCacheStoreConcurrentAccess(t *testing.T) {
	cache := ptpcat.NewMemoryCacheStore()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if err := cache.ReplaceObjectCache(context.Background(), "camera", map[uint32]ptp.ObjectInfo{1: {Filename: "file"}}); err != nil {
					t.Error(err)
				}
				if _, err := cache.LoadObjectCache(context.Background(), "camera"); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if cache.Len() != 1 {
		t.Fatalf("len=%d", cache.Len())
	}
}

func TestCacheStoreFuncsMissingFunctions(t *testing.T) {
	ctx := context.Background()
	var funcs ptpcat.CacheStoreFuncs
	got, err := funcs.LoadObjectCache(ctx, "missing")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("load=%v, err=%v", got, err)
	}
	if err := funcs.ReplaceObjectCache(ctx, "missing", nil); err != nil {
		t.Fatal(err)
	}
	funcs.LoadObjectCacheFunc = func(_ context.Context, key string) (map[uint32]ptp.ObjectInfo, error) {
		return map[uint32]ptp.ObjectInfo{7: {Filename: key}}, nil
	}
	got, err = funcs.LoadObjectCache(ctx, "present")
	if err != nil || got[7].Filename != "present" {
		t.Fatalf("load=%v, err=%v", got, err)
	}
}
