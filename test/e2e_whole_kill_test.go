package test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func TestFullE2ESIGKILLWholeObjectDefaultRestartsCleanly(t *testing.T) {
	bin := fullTestBin(t)

	const fileSize = 6*1024*1024 + 321
	raw := make([]byte, fileSize)
	for i := range raw {
		raw[i] = byte((i*17 + (i >> 9)) % 251)
	}
	wantSum := sha256.Sum256(raw)

	sim := ptpsim.New(ptpsim.Config{Model: "Canon EOS 6D Mark II", Serial: "wholekill"})
	sim.AddFile("WHOLE_0001.JPG", raw, time.Date(2026, 12, 27, 16, 30, 0, 0, time.Local))

	var objCalls atomic.Int32
	var partCalls atomic.Int32
	enteredFirst := make(chan struct{})
	var enterOnce sync.Once
	releaseFirst := make(chan struct{})
	var relOnce sync.Once
	release := func() { relOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)

	sim.OnOp = func(op uint16, _ []uint32) (uint16, bool) {
		switch op {
		case ptp.OpGetObject:
			objCalls.Add(1)
			if objCalls.Load() == 1 {
				enterOnce.Do(func() { close(enteredFirst) })
				<-releaseFirst
			}
		case ptp.OpGetPartialObject:
			partCalls.Add(1)
		}
		return 0, false
	}
	_, err := sim.Start("127.0.0.65:15740")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sim.Close() })

	rootDir := pickStorageTestRoot(t)
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })
	dir := filepath.Join(rootDir, "wholekill")
	stateDir := filepath.Join(rootDir, "state-whole")
	require.NoError(t, os.MkdirAll(dir, 0o775))

	// Default config omits chunked_download, so runner must stream GetObject.
	cfgPath := writeFullConfig(t, stateDir, freePort(t), "", fmt.Sprintf(`
name = "wholecam"
ip = "127.0.0.65"
dir = %q
extensions = [".JPG"]
layout = "flat"
`, dir))

	d1 := startFullDaemon(t, bin, cfgPath)
	select {
	case <-enteredFirst:
	case <-time.After(45 * time.Second):
		t.Fatalf("timed out waiting for initial GetObject: %s", d1.logs.String())
	}
	require.NoError(t, syscall.Kill(d1.cmd.Process.Pid, syscall.SIGKILL))
	select {
	case <-d1.exited:
	case <-time.After(15 * time.Second):
		t.Fatal("daemon 1 did not exit after SIGKILL")
	}
	release()
	require.NoFileExists(t, filepath.Join(dir, "WHOLE_0001.JPG"))

	d2 := startFullDaemon(t, bin, cfgPath)
	finalPath := filepath.Join(dir, "WHOLE_0001.JPG")
	waitFullEventually(t, 45*time.Second, "completed whole-object file after restart", func() bool {
		fi, serr := os.Stat(finalPath)
		return serr == nil && fi.Size() == int64(fileSize)
	})

	f, err := os.Open(finalPath)
	require.NoError(t, err)
	h := sha256.New()
	_, err = io.Copy(h, f)
	_ = f.Close()
	require.NoError(t, err)
	require.Equal(t, hex.EncodeToString(wantSum[:]), hex.EncodeToString(h.Sum(nil)), "whole-object restart SHA-256 mismatch")

	total, names := countFullTransfers(t, stateDir, "wholecam")
	require.EqualValues(t, 1, total)
	require.Equal(t, []string{"WHOLE_0001.JPG"}, names)
	require.GreaterOrEqual(t, objCalls.Load(), int32(2), "expected killed GetObject plus restarted GetObject")
	require.Zero(t, partCalls.Load(), "default whole-object mode must not call GetPartialObject")

	partialDir := filepath.Join(dir, ".ptpdrop-partial")
	if entries, rerr := os.ReadDir(partialDir); rerr == nil {
		require.Empty(t, entries, ".ptpdrop-partial must be empty after whole download completes")
	} else {
		require.True(t, errors.Is(rerr, os.ErrNotExist))
	}
	require.Equal(t, []string{"WHOLE_0001.JPG"}, visibleFullRelFiles(t, dir))

	d2.stopSIGTERM(t)
}
