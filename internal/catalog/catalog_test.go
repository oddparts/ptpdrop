package catalog

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type testItem struct {
	info   ptp.ObjectInfo
	handle uint32
}

type mockCam struct {
	mu          sync.Mutex
	items       map[uint32]ptp.ObjectInfo
	folders     []uint32
	batchOK     bool
	batchErrOn  map[uint32]uint16
	handlesErr0 uint16
	cancelAfter int
	cancelFn    context.CancelFunc

	oiCalls     int
	fileOICalls int
	batchCalls  int
	handlesCalls int
}

func newMockCam() *mockCam {
	return &mockCam{items: map[uint32]ptp.ObjectInfo{}, batchOK: true, batchErrOn: map[uint32]uint16{}}
}

func (m *mockCam) addFolder(h uint32, parent uint32, name string) {
	m.items[h] = ptp.ObjectInfo{
		StorageID: 0x10001, Format: 0x3001, AssociationType: 1,
		Parent: parent, Filename: name, CaptureDateRaw: "20261220T090000", ModificationDateRaw: "20261220T090000",
	}
	m.folders = append(m.folders, h)
}

func (m *mockCam) addFile(h uint32, parent uint32, name string, size int, idx int) {
	m.items[h] = ptp.ObjectInfo{
		StorageID: 0x10001, Format: 0x3801, Size: uint64(size), Parent: parent,
		Filename: name, CaptureDateRaw: "20261229T100000", ModificationDateRaw: "20261229T100000",
	}
}

func (m *mockCam) Exec(ctx context.Context, op uint16, params []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch op {
	case ptp.OpGetDeviceInfo:
		ops := []uint16{ptp.OpGetDeviceInfo, ptp.OpOpenSession, ptp.OpGetStorageIDs, ptp.OpGetObjectHandles, ptp.OpGetObjectInfo}
		if m.batchOK {
			ops = append(ops, canon.OpEOSGetObjectInfoEx)
		}
		di := &ptp.DeviceInfo{Manufacturer: "Canon Inc.", Model: "Mock6D2", SerialNumber: "SERIAL-1", OperationsSupported: ops}
		_, _ = dst.Write(ptp.MarshalDeviceInfo(di))
		return nil, nil
	case ptp.OpGetStorageIDs:
		_, _ = dst.Write(ptp.MarshalStorageIDs([]uint32{0x10001}))
		return nil, nil
	case ptp.OpGetObjectHandles:
		m.handlesCalls++
		parent := params[2]
		if parent == 0 && m.handlesErr0 != 0 {
			return nil, &ptpip.ResponseError{Op: op, Code: m.handlesErr0}
		}
		var out []uint32
		for h, inf := range m.items {
			if parent == 0 || (parent == 0xFFFFFFFF && inf.Parent == 0) || inf.Parent == parent {
				out = append(out, h)
			}
		}
		_, _ = dst.Write(ptp.MarshalStorageIDs(out))
		return nil, nil
	case ptp.OpGetObjectInfo:
		m.oiCalls++
		if m.cancelAfter > 0 && m.oiCalls >= m.cancelAfter && m.cancelFn != nil {
			m.cancelFn()
		}
		h := params[0]
		inf, ok := m.items[h]
		if !ok {
			return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespInvalidObjectHandle}
		}
		if !inf.IsFolder() {
			m.fileOICalls++
		}
		_, _ = dst.Write(ptp.MarshalObjectInfo(&inf))
		return nil, nil
	case canon.OpEOSGetObjectInfoEx:
		m.batchCalls++
		parent := params[1]
		if code, fail := m.batchErrOn[parent]; fail {
			return nil, &ptpip.ResponseError{Op: op, Code: code}
		}
		_, _ = dst.Write(encodeBatchForParent(m.items, parent))
		return nil, nil
	default:
		return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespOperationNotSupported}
	}
}

func encodeBatchForParent(items map[uint32]ptp.ObjectInfo, parent uint32) []byte {
	var hs []uint32
	for h, inf := range items {
		match := inf.Parent == parent
		if parent == 0xFFFFFFFF {
			match = inf.Parent == 0
		}
		if match {
			hs = append(hs, h)
		}
	}
	out := make([]byte, 4, 4+56*len(hs))
	binary.LittleEndian.PutUint32(out[0:4], uint32(len(hs)))
	for _, h := range hs {
		inf := items[h]
		rec := make([]byte, 56)
		binary.LittleEndian.PutUint32(rec[0:4], 56)
		binary.LittleEndian.PutUint32(rec[4:8], h)
		binary.LittleEndian.PutUint32(rec[8:12], 0x10001)
		binary.LittleEndian.PutUint16(rec[12:14], inf.Format)
		binary.LittleEndian.PutUint16(rec[14:16], inf.ProtectionStatus)
		if inf.ProtectionStatus != 0 {
			rec[20] = 1
		}
		binary.LittleEndian.PutUint32(rec[24:28], uint32(inf.Size))
		name := inf.Filename
		if len(name) > 16 {
			name = name[:16]
		}
		copy(rec[36:52], name)
		tm, _ := time.Parse("20060102T150405", inf.CaptureDateRaw)
		binary.LittleEndian.PutUint32(rec[52:56], uint32(tm.Unix()))
		out = append(out, rec...)
	}
	return out
}

type memCacheStore struct {
	mu        sync.Mutex
	data      map[uint32]ptp.ObjectInfo
	saveCalls int
}

func (s *memCacheStore) LoadObjectCache(_ context.Context, _ string) (map[uint32]ptp.ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[uint32]ptp.ObjectInfo, len(s.data))
	for k, v := range s.data {
		out[k] = v
	}
	return out, nil
}

func (s *memCacheStore) ReplaceObjectCache(_ context.Context, _ string, objects map[uint32]ptp.ObjectInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = make(map[uint32]ptp.ObjectInfo, len(objects))
	for k, v := range objects {
		s.data[k] = v
	}
	s.saveCalls++
	return nil
}

func buildLargeCam(batch bool, folders, perFolder int) *mockCam {
	m := newMockCam()
	m.batchOK = batch
	h := uint32(100)
	for f := 0; f < folders; f++ {
		fh := uint32(1000 + f)
		m.addFolder(fh, 0, fmt.Sprintf("%03dCANON", f+1))
		for j := 0; j < perFolder; j++ {
			h++
			m.addFile(h, fh, fmt.Sprintf("IMG_%05d.JPG", h), 50000+f+j, j)
		}
	}
	return m
}

func assertComplete(t *testing.T, got map[uint32]ptp.ObjectInfo, cam *mockCam) {
	t.Helper()
	wantFiles := 0
	for h, inf := range cam.items {
		if inf.IsFolder() {
			continue
		}
		wantFiles++
		g, ok := got[h]
		require.True(t, ok, "missing handle %d in catalog result", h)
		require.Equal(t, inf.Filename, g.Filename, "filename mismatch on handle %d", h)
		require.Equal(t, inf.Size, g.Size, "size mismatch on handle %d", h)
	}
	gotFiles := 0
	for _, g := range got {
		if !g.IsFolder() {
			gotFiles++
		}
	}
	require.Equal(t, wantFiles, gotFiles, "file count mismatch")
}

func TestBatchColdEnumerationCoversThousandsWithZeroPerFileOI(t *testing.T) {
	cam := buildLargeCam(true, 10, 200) // 2,000 files across 10 folders.
	cli := ptp.NewClient(cam)
	cs := &memCacheStore{}

	objects, st, err := Enumerate(t.Context(), cli, cs, Options{})
	require.NoError(t, err)
	assertComplete(t, objects, cam)
	require.True(t, st.UsedBatch)
	require.Equal(t, 0, st.OICalls, "batch should cover all metadata without any per-file GetObjectInfo")
	require.GreaterOrEqual(t, st.BatchCalls, 10)
	require.Less(t, st.BatchCalls, 25, "expected O(folders) batch calls, got %d", st.BatchCalls)
	require.Len(t, cs.data, len(cam.items))
}

func TestBatchFallbackCoversUncoveredHandlesCompletely(t *testing.T) {
	t.Run("some folders fail batch", func(t *testing.T) {
		cam := buildLargeCam(true, 10, 100) // 1,000 files.
		cam.batchErrOn[1002] = ptp.RespGeneralError
		cam.batchErrOn[1005] = ptp.RespGeneralError
		cli := ptp.NewClient(cam)
		objects, st, err := Enumerate(t.Context(), cli, &memCacheStore{}, Options{})
		require.NoError(t, err)
		assertComplete(t, objects, cam)
		require.Equal(t, 200, cam.fileOICalls, "only files in failed batch folders need per-file GetObjectInfo")
		require.Greater(t, st.FromBatch, 0)
	})

	t.Run("batch unsupported falls back to all handles", func(t *testing.T) {
		cam := buildLargeCam(false, 5, 50) // 250 files.
		cli := ptp.NewClient(cam)
		objects, st, err := Enumerate(t.Context(), cli, &memCacheStore{}, Options{})
		require.NoError(t, err)
		assertComplete(t, objects, cam)
		require.False(t, st.UsedBatch)
		require.Equal(t, 0, st.BatchCalls)
		require.Equal(t, 0, cam.batchCalls)
		require.Equal(t, 250, cam.fileOICalls)
		require.GreaterOrEqual(t, cam.handlesCalls, 1)
	})

	t.Run("root batch fails on all root candidates", func(t *testing.T) {
		cam := buildLargeCam(true, 4, 30)
		cam.batchErrOn[0xFFFFFFFF] = ptp.RespGeneralError
		cam.batchErrOn[0] = ptp.RespGeneralError
		cli := ptp.NewClient(cam)
		objects, _, err := Enumerate(t.Context(), cli, &memCacheStore{}, Options{})
		require.NoError(t, err)
		assertComplete(t, objects, cam)
	})
}

func TestWarmCacheSkipsUnchangedFilesAndInvalidatesOnFolderChange(t *testing.T) {
	cam := buildLargeCam(true, 5, 100) // 500 files.
	cs := &memCacheStore{}
	cli := ptp.NewClient(cam)
	_, _, err := Enumerate(t.Context(), cli, cs, Options{})
	require.NoError(t, err)

	// Second pass: 2 new files, 1 deleted file, unchanged folders -> zero standard file GetObjectInfo calls.
	delete(cam.items, findHandleByName(cam.items, "IMG_01010.JPG"))
	cam.addFile(900001, 1000, "NEW_0001.JPG", 111, 0)
	cam.addFile(900002, 1001, "NEW_0002.JPG", 222, 0)
	cam.oiCalls, cam.fileOICalls, cam.batchCalls = 0, 0, 0

	objects, st, err := Enumerate(t.Context(), cli, cs, Options{})
	require.NoError(t, err)
	require.True(t, st.CacheValid)
	require.Equal(t, 0, cam.fileOICalls, "batch covers the 2 new handles, cache covers unchanged files")
	require.Greater(t, st.FromCache, 490)
	assertComplete(t, objects, cam)

	// Third pass with batch disabled: cache still avoids per-file calls except the new files (none new now).
	cam.batchOK = false
	cam.oiCalls, cam.fileOICalls = 0, 0
	_, st, err = Enumerate(t.Context(), cli, cs, Options{})
	require.NoError(t, err)
	require.True(t, st.CacheValid)
	require.Equal(t, 0, cam.fileOICalls, "with valid cache and no new files, zero file GetObjectInfo calls needed")

	// Folder metadata changed on camera -> invalidates whole cross-session cache, falls back cleanly.
	fh := cam.folders[0]
	changed := cam.items[fh]
	changed.Filename = "RENAMED"
	cam.items[fh] = changed
	objects, st, err = Enumerate(t.Context(), cli, cs, Options{})
	require.NoError(t, err)
	require.False(t, st.CacheValid)
	assertComplete(t, objects, cam)
}

func findHandleByName(items map[uint32]ptp.ObjectInfo, name string) uint32 {
	for h, inf := range items {
		if inf.Filename == name {
			return h
		}
	}
	return 0
}

func TestHandleAccessDeniedAndEmptyCardAndCancelSafety(t *testing.T) {
	t.Run("access denied parent 0 falls back to root", func(t *testing.T) {
		cam := newMockCam()
		cam.handlesErr0 = respAccessDenied
		cam.addFolder(1001, 0, "100CANON")
		cam.addFile(50, 1001, "A.JPG", 100, 0)
		objects, _, err := Enumerate(t.Context(), ptp.NewClient(cam), nil, Options{})
		require.NoError(t, err)
		require.Contains(t, objects, uint32(50))
	})

	t.Run("empty card clears cache", func(t *testing.T) {
		cam := newMockCam()
		cs := &memCacheStore{data: map[uint32]ptp.ObjectInfo{999: {Filename: "OLD.JPG"}}}
		objects, st, err := Enumerate(t.Context(), ptp.NewClient(cam), cs, Options{})
		require.NoError(t, err)
		require.Empty(t, objects)
		require.Equal(t, 0, st.Handles)
		require.Empty(t, cs.data)
	})

	t.Run("cancel mid-enumeration never writes partial cache", func(t *testing.T) {
		cam := buildLargeCam(false, 1, 100)
		ctx, cancel := context.WithCancel(context.Background())
		cam.cancelAfter = 3
		cam.cancelFn = cancel
		cs := &memCacheStore{}
		_, _, err := Enumerate(ctx, ptp.NewClient(cam), cs, Options{})
		require.Error(t, err)
		require.Equal(t, 0, cs.saveCalls)
	})
}
