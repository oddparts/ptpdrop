package dirmirror

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/internal/store"
)

func TestScanDirSkipsPartialsAndHidden(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".ptpdrop-partial"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "IMG_1.JPG"), []byte("abc"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "IMG_2.JPG.part"), []byte("part"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".hidden"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".ptpdrop-partial", "tmp.part"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "IMG_3.CR2"), []byte("cr2"), 0o644))

	entries, err := ScanDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}

func TestMirrorLiveFsnotifyUpdates(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, os.WriteFile(filepath.Join(dir, "A.JPG"), []byte("12345"), 0o644))
	m, err := New(dir, "cam1", st, nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.Start(ctx)
	defer func() { _ = m.Close() }()

	select {
	case <-m.DoneInitial():
	case <-time.After(5 * time.Second):
		t.Fatal("initial scan did not finish")
	}
	snap, err := st.LoadDedupSnapshot(ctx, "cam1")
	require.NoError(t, err)
	require.Equal(t, store.DedupOnDisk, snap.Lookup("A.JPG", 5, 0).Kind)

	// New file dropped into dir after startup is mirrored automatically via fsnotify.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "B.JPG"), []byte("abcdefgh"), 0o644))
	deadline := time.Now().Add(5 * time.Second)
	foundB := false
	for time.Now().Before(deadline) {
		s, serr := st.LoadDedupSnapshot(ctx, "cam1")
		require.NoError(t, serr)
		if s.Lookup("B.JPG", 8, 0).Kind == store.DedupOnDisk {
			foundB = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	require.True(t, foundB, "fsnotify mirror did not pick up new file")

	// Removed file disappears from dir_files mirror.
	require.NoError(t, os.Remove(filepath.Join(dir, "A.JPG")))
	deadline = time.Now().Add(5 * time.Second)
	goneA := false
	for time.Now().Before(deadline) {
		s, serr := st.LoadDedupSnapshot(ctx, "cam1")
		require.NoError(t, serr)
		if s.Lookup("A.JPG", 5, 0).Kind != store.DedupOnDisk {
			goneA = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	require.True(t, goneA, "removed file stayed in dir_files mirror")
}
