package ptp_test

import (
	"sync"
	"testing"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestObjectCacheConcurrency(t *testing.T) {
	c := ptp.NewObjectCache()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				c.Put(uint32(j), ptp.ObjectInfo{StorageID: 1})
				_, _ = c.Get(uint32(j))
				c.ApplyEvent(ptp.Event{Code: ptp.EventObjectInfoChanged, Params: []uint32{uint32(j)}})
				_ = c.Generation()
			}
		}()
	}
	wg.Wait()
	c.Put(9, ptp.ObjectInfo{StorageID: 1})
	c.ApplyEvent(ptp.Event{Code: ptp.EventObjectAdded})
	if _, ok := c.Get(9); !ok {
		t.Fatal("added evicted stable entry")
	}
	c.ApplyEvent(ptp.Event{Dropped: 1})
	if c.Len() != 0 {
		t.Fatal("dropped event left stale cache")
	}
}
