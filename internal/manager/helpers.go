package manager

import (
	"context"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// SerialFor returns last known camera serial for a configured camera (empty until first connected).
func (m *Manager) SerialFor(name string) string {
	m.mu.Lock()
	r, ok := m.runners[name]
	m.mu.Unlock()
	if !ok {
		return ""
	}
	return r.getSerial()
}

// ModelFor returns last known camera model string for a configured camera.
func (m *Manager) ModelFor(name string) string {
	m.mu.Lock()
	r, ok := m.runners[name]
	m.mu.Unlock()
	if !ok {
		return ""
	}
	return r.getModel()
}

// EnumerateObjects returns last cached card objects from object_cache for a camera (may be empty).
func (m *Manager) EnumerateObjects(ctx context.Context, name string) map[uint32]ptp.ObjectInfo {
	objects, err := m.st.CachedObjectsForCamera(ctx, name)
	if err != nil {
		return nil
	}
	return objects
}
