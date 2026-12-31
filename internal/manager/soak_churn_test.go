package manager

import (
	"bytes"
	"context"
	"fmt"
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

func soakCountFiles(t *testing.T, dir string) int {
	t.Helper()
	es, err := os.ReadDir(dir)
	require.NoError(t, err)
	n := 0
	for _, e := range es {
		if !e.IsDir() {
			n++
		}
	}
	return n
}

func TestManagerManualModeOnlyDownloadsSelectedThree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	sim := ptpsim.New(ptpsim.Config{Model: "Canon EOS 6D Mark II", Serial: "manual3"})
	_, err := sim.Start("127.0.0.62:15740")
	require.NoError(t, err)
	defer func() { _ = sim.Close() }()

	want := map[string][]byte{}
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("IMG_%04d.JPG", 1000+i)
		b := bytes.Repeat([]byte{byte(0x30 + i)}, (120+i*17)*1024)
		want[name] = b
		sim.AddFile("DCIM/100CANON/"+name, b, time.Date(2025, 5, 1, 12, i, 0, 0, time.Local))
	}

	outDir := t.TempDir()
	tomlText := fmt.Sprintf(`
state_dir = %q
[notify]
quiet_period = "1s"
[[cameras]]
name = "6d2"
ip = "127.0.0.62"
dir = %q
mode = "manual"
extensions = [".JPG"]
layout = "flat"
`, filepath.ToSlash(t.TempDir()), filepath.ToSlash(outDir))
	cfg, err := config.Parse([]byte(tomlText))
	require.NoError(t, err)

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	mgr := NewManager(cfg, st, metrics.New(), "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	mgr.SetMountRefRoot("")
	runCtx, runCancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mgr.Run(runCtx) }()
	defer func() {
		runCancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("manager.Run did not stop")
		}
	}()

	require.Eventually(t, func() bool {
		return len(mgr.EnumerateObjects(ctx, "6d2")) >= 10
	}, 20*time.Second, 200*time.Millisecond)
	time.Sleep(3 * time.Second)
	require.Equal(t, 0, soakCountFiles(t, outDir), "ModeManual must not auto-download on idle")

	var handles []uint32
	picked := map[string]bool{}
	for h, inf := range mgr.EnumerateObjects(ctx, "6d2") {
		if len(handles) < 3 && !inf.IsFolder() {
			handles = append(handles, h)
			picked[inf.Filename] = true
		}
	}
	require.Len(t, handles, 3)
	require.True(t, mgr.QueueDownload("6d2", handles, false, false))

	require.Eventually(t, func() bool {
		return soakCountFiles(t, outDir) == 3
	}, 30*time.Second, 200*time.Millisecond)
	time.Sleep(2 * time.Second)

	es, err := os.ReadDir(outDir)
	require.NoError(t, err)
	filesSeen := 0
	for _, e := range es {
		if e.IsDir() {
			continue
		}
		filesSeen++
		require.True(t, picked[e.Name()], "unexpected non-selected file downloaded: %s", e.Name())
		got, rerr := os.ReadFile(filepath.Join(outDir, e.Name()))
		require.NoError(t, rerr)
		require.True(t, bytes.Equal(got, want[e.Name()]), "bytes mismatch for %s", e.Name())
	}
	require.Equal(t, 3, filesSeen)
	lf, _, err := st.Totals(ctx, "6d2")
	require.NoError(t, err)
	require.Equal(t, int64(3), lf)

	require.True(t, mgr.QueueDownload("6d2", handles, false, false))
	time.Sleep(4 * time.Second)
	require.Equal(t, 3, soakCountFiles(t, outDir))
	lf2, _, err := st.Totals(ctx, "6d2")
	require.NoError(t, err)
	require.Equal(t, int64(3), lf2)
}

func TestManagerSoakWiFiChurnWithMidTransferCuts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()

	sim := ptpsim.New(ptpsim.Config{Model: "Canon EOS 6D Mark II", Serial: "soak-churn"})
	_, err := sim.Start("127.0.0.63:15740")
	require.NoError(t, err)
	defer func() { _ = sim.Close() }()

	want := map[string][]byte{}
	mt := time.Date(2026, 1, 10, 9, 0, 0, 0, time.Local)
	addShot := func(name string, size int, b byte) {
		data := bytes.Repeat([]byte{b}, size)
		want[name] = data
		sim.AddFile("DCIM/100CANON/"+name, data, mt)
	}
	addShot("IMG_8000.JPG", 260*1024, 0x21)

	outDir := t.TempDir()
	tomlText := fmt.Sprintf(`
state_dir = %q
[notify]
quiet_period = "1s"
[[cameras]]
name = "6d2"
ip = "127.0.0.63"
dir = %q
extensions = [".JPG", ".CR2"]
layout = "flat"
`, filepath.ToSlash(t.TempDir()), filepath.ToSlash(outDir))
	cfg, err := config.Parse([]byte(tomlText))
	require.NoError(t, err)

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	mgr := NewManager(cfg, st, metrics.New(), "soak", slog.New(slog.NewTextHandler(io.Discard, nil)))
	mgr.SetMountRefRoot("")
	runCtx, runCancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mgr.Run(runCtx) }()
	defer func() {
		runCancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("manager.Run did not stop")
		}
	}()

	waitForFile(t, filepath.Join(outDir, "IMG_8000.JPG"), want["IMG_8000.JPG"], 30*time.Second)

	const cycles = 8
	for i := 0; i < cycles; i++ {
		name := fmt.Sprintf("IMG_%04d.JPG", 8001+i)
		addShot(name, (280+i*53)*1024, byte(0x40+i*11))
		if i%2 == 0 {
			sim.SetOnline(false)
			time.Sleep(300 * time.Millisecond)
			sim.DropNextTransferAfter(int64(96 * 1024))
			sim.SetOnline(true)
		} else {
			sim.DropBeforeResponseOnce()
			time.Sleep(200 * time.Millisecond)
		}
		waitForFile(t, filepath.Join(outDir, name), want[name], 45*time.Second)
	}

	for name, data := range want {
		got, rerr := os.ReadFile(filepath.Join(outDir, name))
		require.NoError(t, rerr)
		require.True(t, bytes.Equal(got, data), "final bytes mismatch for %s", name)
	}
	require.Equal(t, len(want), soakCountFiles(t, outDir), "unexpected extra/duplicate files")

	partDir := filepath.Join(outDir, ".ptpdrop-partial")
	if es, rerr := os.ReadDir(partDir); rerr == nil {
		require.Empty(t, es, "partial dir must be empty after all downloads complete")
	}

	lf, _, err := st.Totals(context.Background(), "6d2")
	require.NoError(t, err)
	require.Equal(t, int64(len(want)), lf, "ledger must record each shot exactly once")
}
