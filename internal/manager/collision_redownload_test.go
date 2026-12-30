package manager

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/metrics"
	"oddparts.dev/ptpdrop/internal/store"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func TestCollisionRenamedFileIsNotDownloadedAgainOnNextPoll(t *testing.T) {
	sim := ptpsim.New(ptpsim.Config{Model: "Canon EOS 6D Mark II", Serial: "COL1"})
	_, err := sim.Start("127.0.0.44:15740")
	require.NoError(t, err)
	defer func() { _ = sim.Close() }()

	mt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.Local)
	camData := bytes.Repeat([]byte{0x5b}, 60_000)
	sim.AddFile("100CANON/IMG_0001.JPG", camData, mt)

	dir := t.TempDir()
	legacy := bytes.Repeat([]byte{0xaa}, 5000)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "IMG_0001.JPG"), legacy, 0o644))

	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg, err := config.Parse([]byte(`
state_dir = "` + filepath.ToSlash(t.TempDir()) + `"
[notify]
quiet_period = "1s"
[[cameras]]
name = "6d2"
ip = "127.0.0.44"
dir = "` + filepath.ToSlash(dir) + `"
extensions = [".JPG"]
layout = "flat"
`))
	require.NoError(t, err)

	mgr := NewManager(cfg, st, metrics.New(), "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	mgr.SetMountRefRoot("")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- mgr.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("manager did not stop")
		}
	}()

	// Wait for first download into a collision-suffixed file.
	require.Eventually(t, func() bool {
		matches, _ := filepath.Glob(filepath.Join(dir, "IMG_0001-*.JPG"))
		return len(matches) == 1
	}, 20*time.Second, 100*time.Millisecond, "expected one collision-suffixed download")

	// Force additional passes well beyond multiple poll cycles.
	for i := 0; i < 3; i++ {
		mgr.ScanNow("6d2")
		time.Sleep(1600 * time.Millisecond)
	}

	matches, err := filepath.Glob(filepath.Join(dir, "IMG_0001*.JPG"))
	require.NoError(t, err)
	var nonSuffixed []string
	for _, m := range matches {
		base := filepath.Base(m)
		if strings.HasPrefix(base, "IMG_0001-") {
			nonSuffixed = append(nonSuffixed, base)
		}
	}
	require.Len(t, nonSuffixed, 1, "collision-renamed file must be deduped on subsequent passes, got %v", matches)

	gotLegacy, err := os.ReadFile(filepath.Join(dir, "IMG_0001.JPG"))
	require.NoError(t, err)
	require.True(t, bytes.Equal(legacy, gotLegacy), "pre-existing file must never be modified")

	totalFiles, _, err := st.Totals(t.Context(), "6d2")
	require.NoError(t, err)
	require.Equal(t, int64(1), totalFiles)
}
