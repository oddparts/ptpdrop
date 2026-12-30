package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestStoreTransfersAndDirFilesDedup(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	capture := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, st.RecordTransfer(ctx, TransferRecord{
		DirRoot:      "/d",
		CameraSerial: "S1",
		CameraName:   "6d2",
		Filename:     "IMG_0001.CR2",
		ByteSize:     5000,
		CaptureUnix:  capture.Unix(),
		SHA256:       "abc",
		LocalPath:    "/d/IMG_0001.CR2",
		UploadedAt:   time.Now(),
	}))
	// Duplicate insert ignored (INSERT OR IGNORE).
	require.NoError(t, st.RecordTransfer(ctx, TransferRecord{
		DirRoot: "/d", CameraSerial: "S1", CameraName: "6d2", Filename: "IMG_0001.CR2",
		ByteSize: 5000, CaptureUnix: capture.Unix(), LocalPath: "/d/IMG_0001.CR2", UploadedAt: time.Now(),
	}))
	count, bytesSum, err := st.Totals(ctx, "6d2")
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	require.Equal(t, int64(5000), bytesSum)

	snap, err := st.LoadDedupSnapshot(ctx, "6d2")
	require.NoError(t, err)
	require.Equal(t, DedupUploaded, snap.Lookup("IMG_0001.CR2", 5000, capture.Unix()).Kind)
	require.Equal(t, DedupNew, snap.Lookup("IMG_0001.CR2", 6000, capture.Unix()).Kind)

	// Pre-existing on-disk file (not in transfers) matches on filename + size.
	require.NoError(t, st.ReplaceDirFiles(ctx, "g9x", []DirEntry{{RelPath: "IMG_0001.CR2", Filename: "IMG_0001.CR2", ByteSize: 5000}}))
	gsnap, err := st.LoadDedupSnapshot(ctx, "g9x")
	require.NoError(t, err)
	require.Equal(t, DedupOnDisk, gsnap.Lookup("IMG_0001.CR2", 5000, capture.Unix()).Kind)

	// Object cache round-trip.
	require.NoError(t, st.TouchCameraState(ctx, CameraState{CameraName: "6d2", CameraSerial: "S1", Model: "M"}))
	require.NoError(t, st.ReplaceObjectCache(ctx, "S1", map[uint32]ptp.ObjectInfo{
		10: {Filename: "A.JPG", Size: 100, CaptureDateRaw: "20260101T000000"},
		11: {Filename: "F", Format: ptp.FormatAssociation, AssociationType: ptp.AssocGenericFolder},
	}))
	objs, err := st.CachedObjectsForCamera(ctx, "6d2")
	require.NoError(t, err)
	require.Len(t, objs, 2)
	o11 := objs[11]
	require.True(t, o11.IsFolder())
}
