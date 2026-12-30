package plan

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/store"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func makeCam(t *testing.T, dir string, extra string) config.Camera {
	t.Helper()
	cfg, err := config.Parse([]byte(`
state_dir = "` + filepath.ToSlash(t.TempDir()) + `"
[[cameras]]
name = "6d2"
ip = "192.0.2.93"
dir = "` + filepath.ToSlash(dir) + `"
` + extra))
	require.NoError(t, err)
	return cfg.Cameras[0]
}

func obj(name string, size uint64, date string) ptp.ObjectInfo {
	return ptp.ObjectInfo{
		Filename:       name,
		Size:           size,
		CaptureDateRaw: date,
	}
}

func TestPlanSkipsOnDiskAndISOCollisionSuffix(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	dir := t.TempDir()
	require.NoError(t, st.ReplaceDirFiles(ctx, "6d2", []store.DirEntry{
		{RelPath: "IMG_0001.JPG", Filename: "IMG_0001.JPG", ByteSize: 1000},
	}))
	snap, err := st.LoadDedupSnapshot(ctx, "6d2")
	require.NoError(t, err)

	cam := makeCam(t, dir, "")
	cands := []Candidate{
		{Handle: 1, Info: obj("IMG_0001.JPG", 1000, "20261229T143022"), FolderName: "100CANON"}, // matches on disk -> skip_on_disk
		{Handle: 2, Info: obj("IMG_0001.JPG", 2000, "20261229T143022"), FolderName: "100CANON"}, // different size -> new with ISO suffix
		{Handle: 3, Info: obj("IMG_0001.JPG", 3000, "20261229T143022"), FolderName: "100CANON"}, // same target as #2 would be -> unique suffix
	}
	items, counts := Run(cands, Input{
		Camera:       cam,
		Dedup:        snap,
		FallbackTime: time.Date(2026, 12, 29, 14, 30, 22, 0, time.UTC),
		OccupiedRel:  map[string]bool{"IMG_0001.JPG": true},
	})
	require.Len(t, items, 3)
	require.Equal(t, 2, counts.Download)
	require.Equal(t, 1, counts.OnDisk)

	byHandle := map[uint32]Item{}
	for _, it := range items {
		byHandle[it.Handle] = it
	}
	require.Equal(t, ActionSkipOnDisk, byHandle[1].Action)
	require.Equal(t, ActionDownload, byHandle[2].Action)
	require.Equal(t, "IMG_0001-20261229T143022.JPG", byHandle[2].TargetRel)
	require.Equal(t, ActionDownload, byHandle[3].Action)
	require.NotEqual(t, byHandle[2].TargetRel, byHandle[3].TargetRel)
}

func TestTransfersHistorySurvivesLocalDeletionAndForce(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	capture := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	require.NoError(t, st.RecordTransfer(ctx, store.TransferRecord{
		DirRoot:      "/d",
		CameraSerial: "S1",
		CameraName:   "6d2",
		Filename:     "IMG_2222.JPG",
		ByteSize:     4096,
		CaptureUnix:  capture.Unix(),
		LocalPath:    "/d/IMG_2222.JPG",
		UploadedAt:   time.Now(),
	}))
	// Simulate local file deleted (dir_files mirror no longer has it).
	require.NoError(t, st.ReplaceDirFiles(ctx, "6d2", nil))
	snap, err := st.LoadDedupSnapshot(ctx, "6d2")
	require.NoError(t, err)

	cam := makeCam(t, t.TempDir(), "")
	cands := []Candidate{{Handle: 9, Info: obj("IMG_2222.JPG", 4096, "20261229T120000")}}
	items, _ := Run(cands, Input{Camera: cam, Dedup: snap, FallbackTime: capture})
	require.Equal(t, ActionSkipUpload, items[0].Action)

	itemsForce, _ := Run(cands, Input{Camera: cam, Dedup: snap, FallbackTime: capture, Force: true})
	require.Equal(t, ActionDownload, itemsForce[0].Action)
}

func TestModesAndCriteriaFiltering(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	snap, err := st.LoadDedupSnapshot(ctx, "6d2")
	require.NoError(t, err)

	protectedInfo := obj("IMG_1.CR2", 100, "20261229T100000")
	protectedInfo.ProtectionStatus = 1
	cands := []Candidate{
		{Handle: 1, Info: protectedInfo, FolderName: "100CANON"},
		{Handle: 2, Info: obj("IMG_2.CR2", 100, "20261229T100001"), FolderName: "100CANON"},
		{Handle: 3, Info: obj("IMG_3.THM", 100, "20261229T100002"), FolderName: "100CANON"},
	}

	camProt := makeCam(t, t.TempDir(), `mode = "protected"`)
	_, counts := Run(cands, Input{Camera: camProt, Dedup: snap, FallbackTime: time.Now()})
	require.Equal(t, 1, counts.Download)
	require.Equal(t, 2, counts.Filtered)

	camManual := makeCam(t, t.TempDir(), `mode = "manual"`)
	_, c0 := Run(cands, Input{Camera: camManual, Dedup: snap})
	require.Equal(t, 0, c0.Download)
}

func TestManualSelectionAndLayoutDateTemplate(t *testing.T) {
	dir := t.TempDir()
	cam := makeCam(t, dir, `layout = "date"`)
	cands := []Candidate{
		{Handle: 5, Info: obj("IMG_5.JPG", 500, "20261229T100000"), FolderName: "100CANON"},
	}
	snap, err := func() (*store.DedupSnapshot, error) {
		st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "s.db"))
		require.NoError(t, err)
		defer func() { _ = st.Close() }()
		return st.LoadDedupSnapshot(context.Background(), "6d2")
	}()
	require.NoError(t, err)

	camM := cam
	camM.Mode = config.ModeManual
	items, counts := Run(cands, Input{
		Camera:         camM,
		Dedup:          snap,
		ManualSelected: map[uint32]bool{5: true},
	})
	require.Equal(t, 1, counts.Download)
	require.Equal(t, filepath.ToSlash(filepath.Join(dir, "2026", "2026-12-29", "IMG_5.JPG")), filepath.ToSlash(items[0].TargetFull))
	_ = items
}
