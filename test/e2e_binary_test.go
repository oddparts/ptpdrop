package test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func pickStorageTestRoot(t *testing.T) string {
	t.Helper()
	rfi, err := os.Stat("/")
	require.NoError(t, err)
	rst := rfi.Sys().(*syscall.Stat_t)
	for _, base := range []string{"/dev/shm", os.TempDir(), "/var/tmp"} {
		bi, berr := os.Stat(base)
		if berr != nil {
			continue
		}
		if ds, ok := bi.Sys().(*syscall.Stat_t); ok && ds.Dev != rst.Dev {
			d, merr := os.MkdirTemp(base, "ptpdrop-e2e-")
			require.NoError(t, merr)
			return d
		}
	}
	t.Skip("no writable mount point with a separate filesystem device available for mount guard E2E")
	return ""
}

// safeBuffer serializes daemon log reads from the healthcheck loop against exec writer goroutines.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func TestBinaryDaemonAndCLIEndToEnd(t *testing.T) {
	bin := os.Getenv("PTPDROP_TEST_BIN")
	if bin == "" {
		t.Skip("set PTPDROP_TEST_BIN to path of built ptpdrop binary to run process-level E2E")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()

	// Two cameras on separate loopback IPs with fixed PTP port 15740.
	sim6d2 := ptpsim.New(ptpsim.Config{Model: "Canon EOS 6D Mark II", Serial: "111"})
	_, err := sim6d2.Start("127.0.0.51:15740")
	require.NoError(t, err)
	defer func() { _ = sim6d2.Close() }()

	simG9x := ptpsim.New(ptpsim.Config{Model: "Canon PowerShot G9 X", Serial: "222"})
	_, err = simG9x.Start("127.0.0.52:15740")
	require.NoError(t, err)
	defer func() { _ = simG9x.Close() }()

	mt := time.Date(2026, 12, 29, 11, 0, 0, 0, time.Local)
	fA := bytes.Repeat([]byte{0x12}, 250_000)
	fB := bytes.Repeat([]byte{0x34}, 300_000)
	sim6d2.AddFile("IMG_0001.CR2", fA, mt)
	simG9x.AddFile("IMG_2001.JPG", fB, mt)

	rootDir := pickStorageTestRoot(t)
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })
	dirA := filepath.Join(rootDir, "d6d2")
	dirB := filepath.Join(rootDir, "dg9x")
	require.NoError(t, os.MkdirAll(dirA, 0o775))
	require.NoError(t, os.MkdirAll(dirB, 0o775))

	webPort := freePort(t)
	cfgPath := filepath.Join(rootDir, "config.toml")
	toml := fmt.Sprintf(`
state_dir = %q
[web]
listen = %q
base_path = "/ptpdrop"
[[cameras]]
name = "6d2"
ip = "127.0.0.51"
dir = %q
extensions = [".CR2", ".JPG"]
layout = "flat"
[[cameras]]
name = "g9x"
ip = "127.0.0.52"
dir = %q
extensions = [".JPG"]
layout = "flat"
`, filepath.Join(rootDir, "state"), "127.0.0.1:"+strconv.Itoa(webPort), dirA, dirB)
	require.NoError(t, os.WriteFile(cfgPath, []byte(toml), 0o644))

	// check-config offline exits 0.
	ck := exec.CommandContext(ctx, bin, "check-config", "--config", cfgPath)
	out, err := ck.CombinedOutput()
	require.NoError(t, err, string(out))

	// preview --sample works before any daemon run.
	pv := exec.CommandContext(ctx, bin, "preview", "--sample", "--config", cfgPath, "--camera", "6d2")
	out, err = pv.CombinedOutput()
	require.NoError(t, err, string(out))

	// Start daemon binary with base_path=/ptpdrop.
	daemon := exec.Command(bin, "run", "--config", cfgPath, "--log-level", "warn", "--log-format", "text")
	var dlog safeBuffer
	daemon.Stdout = &dlog
	daemon.Stderr = &dlog
	require.NoError(t, daemon.Start())
	daemonDone := make(chan error, 1)
	go func() { daemonDone <- daemon.Wait() }()
	stopped := false
	defer func() {
		if !stopped {
			_ = daemon.Process.Kill()
			<-daemonDone
		}
	}()

	healthURL := fmt.Sprintf("http://127.0.0.1:%d/ptpdrop/healthz", webPort)
	deadline := time.Now().Add(15 * time.Second)
	healthy := false
	for time.Now().Before(deadline) {
		hc := exec.CommandContext(ctx, bin, "healthcheck", "--url", healthURL)
		if hc.Run() == nil {
			healthy = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	require.True(t, healthy, "daemon never became healthy: %s", dlog.String())

	// Wait for initial downloads from both cameras.
	waitBinFile(t, filepath.Join(dirA, "IMG_0001.CR2"), fA, 30*time.Second)
	waitBinFile(t, filepath.Join(dirB, "IMG_2001.JPG"), fB, 30*time.Second)

	// API under subpath returns both cameras.
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/ptpdrop/api/status", webPort))
	require.NoError(t, err)
	var status map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&status))
	_ = resp.Body.Close()
	require.Len(t, status["cameras"], 2)

	// While daemon running, standalone `pull` on same camera refuses via lock (non-zero exit).
	pl := exec.CommandContext(ctx, bin, "pull", "--config", cfgPath, "--camera", "6d2", "--timeout", "15s")
	pout, _ := pl.CombinedOutput()
	require.NotNil(t, pl.ProcessState)
	require.NotEqual(t, 0, pl.ProcessState.ExitCode(), "expected non-zero exit: %s", string(pout))

	// Cached preview and list --cached work while daemon runs and reflect real state (nothing left to download).
	pvCached := exec.CommandContext(ctx, bin, "preview", "--config", cfgPath, "--camera", "6d2", "--json")
	pvOut, err := pvCached.CombinedOutput()
	require.NoError(t, err, string(pvOut))
	require.Contains(t, string(pvOut), `"cameras"`)

	listCached := exec.CommandContext(ctx, bin, "list", "--cached", "--config", cfgPath, "--camera", "6d2")
	lOut, err := listCached.CombinedOutput()
	require.NoError(t, err, string(lOut))
	require.Contains(t, string(lOut), "IMG_0001.CR2")

	// Graceful SIGTERM exits daemon with code 0 within 15s.
	require.NoError(t, daemon.Process.Signal(syscall.SIGTERM))
	select {
	case werr := <-daemonDone:
		stopped = true
		require.NoError(t, werr, "daemon SIGTERM exit should be clean: %s", dlog.String())
	case <-time.After(15 * time.Second):
		t.Fatal("daemon did not exit cleanly within 15s of SIGTERM")
	}

	// After daemon stops, add new photo and run standalone `pull` -> exits 0 and downloads it.
	fD := bytes.Repeat([]byte{0x78}, 280_000)
	simG9x.AddFile("IMG_2002.JPG", fD, mt.Add(10*time.Minute))
	pl2 := exec.CommandContext(ctx, bin, "pull", "--config", cfgPath, "--camera", "g9x", "--timeout", "30s")
	po, err := pl2.CombinedOutput()
	require.NoError(t, err, string(po))
	waitBinFile(t, filepath.Join(dirB, "IMG_2002.JPG"), fD, 5*time.Second)

	// Live `list` against camera (no daemon running) exits 0 and lists card files.
	liveList := exec.CommandContext(ctx, bin, "list", "--config", cfgPath, "--camera", "g9x")
	liveOut, err := liveList.CombinedOutput()
	require.NoError(t, err, string(liveOut))
	require.Contains(t, string(liveOut), "IMG_2002.JPG")
}

func waitBinFile(t *testing.T, path string, want []byte, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && bytes.Equal(b, want) {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}
