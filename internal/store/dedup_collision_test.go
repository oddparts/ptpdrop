package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCollisionRenamedRecordMatchesCameraNameAndDiskName(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	dirRoot := t.TempDir()
	rec := TransferRecord{
		DirRoot: dirRoot, CameraSerial: "111", CameraName: "6d2",
		Filename: "IMG_0001.JPG", ByteSize: 5000, CaptureUnix: 123456,
		LocalPath: filepath.Join(dirRoot, "IMG_0001-20261229T100000.JPG"),
		SHA256:    "abcd", UploadedAt: time.Unix(123500, 0),
	}
	require.NoError(t, st.RecordTransfer(ctx, rec))

	snap, err := st.LoadDedupSnapshot(ctx, "6d2")
	require.NoError(t, err)
	require.Equal(t, DedupUploaded, snap.Lookup("IMG_0001.JPG", 5000, 123456).Kind,
		"camera original name + capture + size must match transfers after collision rename")
	require.Equal(t, DedupNew, snap.Lookup("IMG_0001.JPG", 5000, 999999).Kind,
		"different capture time with same name/size is a genuinely new shot")
	require.Equal(t, DedupOnDisk, snap.Lookup("IMG_0001-20261229T100000.JPG", 5000, 777).Kind,
		"dir_files mirror must track actual on-disk basename")
}

func TestTouchCameraStateEmptyFieldsPreserveExistingSerialModel(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, st.TouchCameraState(ctx, CameraState{
		CameraName: "6d2", CameraSerial: "SER123", Model: "6D2", LastSeenAt: time.Unix(500, 0), HasLastSeen: true,
	}))
	require.NoError(t, st.TouchCameraState(ctx, CameraState{
		CameraName: "6d2", LastBatchJSON: `{"message":"ok"}`,
	}))

	// CachedObjectsForCamera reads camera_serial from camera_state; a batch summary must not wipe it.
	objs, err := st.CachedObjectsForCamera(ctx, "6d2")
	require.NoError(t, err)
	_ = objs
	require.Empty(t, objs) // no cache rows yet, but lookup must succeed without error.

	var serial, model string
	err = st.db.QueryRowContext(ctx, `SELECT camera_serial, model FROM camera_state WHERE camera_name = ?`, "6d2").Scan(&serial, &model)
	require.NoError(t, err)
	require.Equal(t, "SER123", serial)
	require.Equal(t, "6D2", model)
}
