package manager

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/metrics"
	"oddparts.dev/ptpdrop/internal/store"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func waitForFile(t *testing.T, path string, want []byte, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && bytes.Equal(b, want) {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	b, err := os.ReadFile(path)
	t.Fatalf("file %s not matching (len=%d, err=%v) after %s", path, len(b), err, timeout)
}

func TestManagerDaemonAutoSkipsLegacyAndHandlesOfflineAndNewShots(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()

	sim := ptpsim.New(ptpsim.Config{Model: "Canon EOS 6D Mark II", Serial: "12345678", DotZeroDates: true})
	// Bind on non-.1 loopback IP so fixed port 15740 matches config.Addr().
	addr, err := sim.Start("127.0.0.42:15740")
	require.NoError(t, err)
	defer func() { _ = sim.Close() }()
	_ = addr

	mt := time.Date(2026, 12, 29, 10, 0, 0, 0, time.Local)
	legacyBytes := bytes.Repeat([]byte{0x11}, 64*1024)
	new1 := bytes.Repeat([]byte{0x22}, 1_500_000)
	sim.AddFile("100CANON/IMG_0001.JPG", legacyBytes, mt)
	sim.AddFile("100CANON/IMG_0002.CR2", new1, mt.Add(time.Minute))

	dir := t.TempDir()
	// Pre-populate destination with a file airnef already downloaded earlier (same name & size).
	require.NoError(t, os.WriteFile(filepath.Join(dir, "IMG_0001.JPG"), legacyBytes, 0o644))

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg, err := config.Parse([]byte(`
state_dir = "` + filepath.ToSlash(t.TempDir()) + `"
[notify]
quiet_period = "1s"
[[cameras]]
name = "6d2"
ip = "127.0.0.42"
dir = "` + filepath.ToSlash(dir) + `"
extensions = [".CR2", ".JPG"]
layout = "flat"
`))
	require.NoError(t, err)

	m := metrics.New()
	mgr := NewManager(cfg, st, m, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	mgr.SetMountRefRoot("")

	runCtx, runCancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mgr.Run(runCtx) }()
	defer func() {
		runCancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("manager.Run did not stop cleanly after cancel")
		}
	}()

	// Legacy file skipped; new CR2 downloaded.
	waitForFile(t, filepath.Join(dir, "IMG_0002.CR2"), new1, 25*time.Second)
	legacyAfter, err := os.ReadFile(filepath.Join(dir, "IMG_0001.JPG"))
	require.NoError(t, err)
	require.True(t, bytes.Equal(legacyAfter, legacyBytes))

	// Legacy file was not written to transfers as a new download by daemon (only CR2 uploaded).
	lf, _, err := st.Totals(context.Background(), "6d2")
	require.NoError(t, err)
	require.Equal(t, int64(1), lf)

	// Live shot added while idle auto-downloads without touching camera.
	liveBytes := bytes.Repeat([]byte{0x33}, 700_000)
	sim.AddFile("100CANON/IMG_0003.CR2", liveBytes, mt.Add(2*time.Minute))
	waitForFile(t, filepath.Join(dir, "IMG_0003.CR2"), liveBytes, 25*time.Second)

	// Wi-Fi off/on cycle: camera goes offline, photo taken offline, Wi-Fi back on -> auto resumes.
	sim.SetOnline(false)
	time.Sleep(500 * time.Millisecond)
	offlineBytes := bytes.Repeat([]byte{0x44}, 800_000)
	sim.AddFile("100CANON/IMG_0004.CR2", offlineBytes, mt.Add(3*time.Minute))
	sim.SetOnline(true)
	waitForFile(t, filepath.Join(dir, "IMG_0004.CR2"), offlineBytes, 30*time.Second)
}

func TestManagerManualDownloadAndForce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	sim := ptpsim.New(ptpsim.Config{Model: "Canon PowerShot G9 X", Serial: "G9X01"})
	_, err := sim.Start("127.0.0.43:15740")
	require.NoError(t, err)
	defer func() { _ = sim.Close() }()

	f1 := bytes.Repeat([]byte{0xAA}, 200_000)
	f2 := bytes.Repeat([]byte{0xBB}, 300_000)
	sim.AddFile("IMG_100.JPG", f1, time.Now())
	sim.AddFile("IMG_101.JPG", f2, time.Now())

	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	cfg, err := config.Parse([]byte(`
state_dir = "` + filepath.ToSlash(t.TempDir()) + `"
[[cameras]]
name = "g9x"
ip = "127.0.0.43"
dir = "` + filepath.ToSlash(dir) + `"
mode = "manual"
extensions = [".JPG"]
`))
	require.NoError(t, err)
	mgr := NewManager(cfg, st, metrics.New(), "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	mgr.SetMountRefRoot("")

	runCtx, runCancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mgr.Run(runCtx) }()
	defer func() { runCancel(); <-done }()

	// Wait until camera enumerated objects into cache (worker connects & idles in manual mode).
	deadline := time.Now().Add(20 * time.Second)
	var handles []uint32
	for time.Now().Before(deadline) {
		objs := mgr.EnumerateObjects(context.Background(), "g9x")
		for h, o := range objs {
			if !o.IsFolder() {
				handles = append(handles, h)
			}
		}
		if len(handles) >= 2 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	require.GreaterOrEqual(t, len(handles), 2, "expected worker to enumerate manual-mode card")

	// Still nothing auto-downloaded.
	_, err = os.Stat(filepath.Join(dir, "IMG_100.JPG"))
	require.True(t, os.IsNotExist(err))

	// Download only first handle.
	require.True(t, mgr.QueueDownload("g9x", handles[:1], false, false))
	var picked string
	for _, h := range handles[:1] {
		objs := mgr.EnumerateObjects(context.Background(), "g9x")
		picked = objs[h].Filename
	}
	wantPicked := f1
	if picked == "IMG_101.JPG" {
		wantPicked = f2
	}
	waitForFile(t, filepath.Join(dir, picked), wantPicked, 20*time.Second)
	otherPath := filepath.Join(dir, "IMG_101.JPG")
	if picked == "IMG_101.JPG" {
		otherPath = filepath.Join(dir, "IMG_100.JPG")
	}
	if _, err := os.Stat(otherPath); !os.IsNotExist(err) {
		t.Fatalf("other manual file should not have downloaded: %s", otherPath)
	}
}
