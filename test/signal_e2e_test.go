package test

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBinaryListExitsPromptlyOnSIGINTDuringStalledDial(t *testing.T) {
	bin := os.Getenv("PTPDROP_TEST_BIN")
	if bin == "" {
		t.Skip("set PTPDROP_TEST_BIN to path of built ptpdrop binary")
	}

	ln, err := net.Listen("tcp", "127.0.0.91:15740")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()

	gotInit := make(chan struct{}, 1)
	go func() {
		nc, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer func() { _ = nc.Close() }()
		_ = nc.SetReadDeadline(time.Now().Add(10 * time.Second))
		hdr := make([]byte, 4)
		if _, rerr := io.ReadFull(nc, hdr); rerr != nil {
			return
		}
		n := binary.LittleEndian.Uint32(hdr)
		if n < 8 || n > 1<<20 {
			return
		}
		if _, rerr := io.ReadFull(nc, make([]byte, int(n)-4)); rerr != nil {
			return
		}
		gotInit <- struct{}{}
		time.Sleep(8 * time.Second)
	}()

	root := t.TempDir()
	cfgPath := filepath.Join(root, "c.toml")
	cfg := fmt.Sprintf(`state_dir = %q
[[cameras]]
name = "6d2"
ip = "127.0.0.91"
dir = %q
extensions = [".JPG"]
`, filepath.Join(root, "state"), filepath.Join(root, "dir"))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "dir"), 0o755))
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfg), 0o644))

	cmd := exec.Command(bin, "list", "--config", cfgPath, "--camera", "6d2")
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() { _ = cmd.Process.Kill() }()

	select {
	case <-gotInit:
	case <-time.After(5 * time.Second):
		t.Fatal("client never sent InitCommandRequest")
	}

	start := time.Now()
	require.NoError(t, cmd.Process.Signal(syscall.SIGINT))
	select {
	case <-done:
		require.Less(t, time.Since(start), 3*time.Second, "SIGINT should abort stalled Dial promptly, not wait ioTimeout")
	case <-time.After(3 * time.Second):
		t.Fatal("process did not exit within 3s of first SIGINT during stalled Dial")
	}
}
