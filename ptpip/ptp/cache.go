package ptp

import (
	"context"
	"sync"

	"oddparts.dev/ptpdrop/ptpip"
)

// ObjectCache stores in-session ObjectInfo copies; Generation marks handle-list changes.
type ObjectCache struct {
	mu         sync.RWMutex
	entries    map[uint32]ObjectInfo
	generation uint64
}

// NewObjectCache returns an empty concurrent object cache.
func NewObjectCache() *ObjectCache { return &ObjectCache{entries: make(map[uint32]ObjectInfo)} }

// Get returns only still-valid cached entries.
func (c *ObjectCache) Get(handle uint32) (ObjectInfo, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.entries[handle]
	return v, ok
}

// Put replaces an entry with a value copy.
func (c *ObjectCache) Put(handle uint32, info ObjectInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[handle] = info
}

// GetMany partitions handles into cached values and missing handles.
func (c *ObjectCache) GetMany(handles []uint32) (map[uint32]ObjectInfo, []uint32) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	found := make(map[uint32]ObjectInfo)
	var missing []uint32
	for _, h := range handles {
		if v, ok := c.entries[h]; ok {
			found[h] = v
		} else {
			missing = append(missing, h)
		}
	}
	return found, missing
}

// Invalidate discards an entry.
func (c *ObjectCache) Invalidate(handle uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, handle)
	c.generation++
}

// InvalidateStorage discards entries from a changed store and invalidates handle lists.
func (c *ObjectCache) InvalidateStorage(id uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for h, v := range c.entries {
		if v.StorageID == id {
			delete(c.entries, h)
		}
	}
	c.generation++
}

// InvalidateAll discards all entries and invalidates handle lists.
func (c *ObjectCache) InvalidateAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.generation++
}

// Len returns the number of valid entries.
func (c *ObjectCache) Len() int { c.mu.RLock(); defer c.mu.RUnlock(); return len(c.entries) }

// Generation advances when object enumeration may have changed.
func (c *ObjectCache) Generation() uint64 { c.mu.RLock(); defer c.mu.RUnlock(); return c.generation }

// ApplyEvent invalidates conservatively when event loss or storage changes are reported.
func (c *ObjectCache) ApplyEvent(ev Event) {
	if ev.Dropped > 0 {
		c.InvalidateAll()
		return
	}
	switch ev.Code {
	case EventStoreAdded, EventStoreRemoved, EventDeviceReset, EventUnreportedStatus:
		c.InvalidateAll()
	case EventObjectAdded:
		c.mu.Lock()
		c.generation++
		c.mu.Unlock()
	case EventObjectRemoved:
		c.mu.Lock()
		if len(ev.Params) > 0 {
			delete(c.entries, ev.Params[0])
		} else {
			clear(c.entries)
		}
		c.generation++
		c.mu.Unlock()
	case EventObjectInfoChanged:
		if len(ev.Params) > 0 {
			c.Invalidate(ev.Params[0])
		} else {
			c.InvalidateAll()
		}
	}
}

// Resolve fetches missing entries; InvalidObjectHandle errors evict the handle.
func (c *ObjectCache) Resolve(ctx context.Context, cli *Client, handle uint32) (*ObjectInfo, error) {
	if v, ok := c.Get(handle); ok {
		return &v, nil
	}
	generation := c.Generation()
	v, err := cli.GetObjectInfo(ctx, handle)
	if err != nil {
		if ptpip.IsResponseCode(err, RespInvalidObjectHandle) {
			c.Invalidate(handle)
		}
		return nil, err
	}
	c.mu.Lock()
	if c.generation == generation {
		c.entries[handle] = *v
	}
	c.mu.Unlock()
	copyV := *v
	return &copyV, nil
}
