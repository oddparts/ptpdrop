package test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCrossOracleLibgphoto2Client(t *testing.T) {
	if os.Getenv("PTPDROP_CROSS_ORACLE") != "1" {
		t.Skip("set PTPDROP_CROSS_ORACLE=1 to run cross-implementation oracle tests")
	}
	camBin := os.Getenv("PTPDROP_FAKE_CAMERA_BIN")
	require.NotEmpty(t, camBin, "PTPDROP_FAKE_CAMERA_BIN is required")
	gpBin, err := exec.LookPath("gphoto2")
	require.NoError(t, err, "gphoto2 binary must be on PATH in oracle image")

	fixtures := t.TempDir()
	files := map[string]int{
		"DCIM/100CANON/IMG_0001.JPG": 310_321,
		"DCIM/100CANON/IMG_0002.CR2": 2_500_999,
		"DCIM/100CANON/MVI_0003.MP4": 740_003,
		"TOP.JPG":                    88_777,
	}
	wantByBase := map[string][]byte{}
	for rel, sz := range files {
		data := make([]byte, sz)
		for i := range data {
			data[i] = byte((i*37 + len(rel)*11) % 253)
		}
		full := filepath.Join(fixtures, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, data, 0o644))
		wantByBase[filepath.Base(rel)] = data
	}

	addr := "127.0.0.74:15740"
	startFakeCameraProc(t, camBin, addr, fixtures)
	homeDir := t.TempDir()
	portArg := "ptpip:" + addr

	runGP := func(dir string, args ...string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		fullArgs := append([]string{"--port", portArg}, args...)
		cmd := exec.CommandContext(ctx, gpBin, fullArgs...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "HOME="+homeDir)
		out, rerr := cmd.CombinedOutput()
		return string(out), rerr
	}

	siOut, err := runGP(t.TempDir(), "--storage-info")
	t.Logf("gphoto2 --storage-info:\n%s", siOut)
	require.NoError(t, err, "gphoto2 --storage-info failed")
	require.Contains(t, siOut, "/store_00010001")

	sumOut, err := runGP(t.TempDir(), "--summary")
	t.Logf("gphoto2 --summary:\n%s", sumOut)
	require.NoError(t, err, "gphoto2 --summary failed (camera model auto-detect should work)")
	require.Contains(t, sumOut, "Canon EOS 6D Mark II")

	lfOut, err := runGP(t.TempDir(), "--list-files", "--recurse")
	t.Logf("gphoto2 --list-files --recurse:\n%s", lfOut)
	require.NoError(t, err, "gphoto2 --list-files failed")
	for base := range wantByBase {
		require.Contains(t, lfOut, base, "gphoto2 --list-files must list %s", base)
	}

	outDir := t.TempDir()
	dlOut, err := runGP(outDir, "--get-all-files", "--recurse")
	t.Logf("gphoto2 --get-all-files --recurse:\n%s", dlOut)
	require.NoError(t, err, "gphoto2 download failed: %v", err)

	entries, err := os.ReadDir(outDir)
	require.NoError(t, err)
	require.Len(t, entries, len(files), "gphoto2 must download every fixture file with no extras")
	for base, want := range wantByBase {
		got, rerr := os.ReadFile(filepath.Join(outDir, base))
		require.NoError(t, rerr, "gphoto2 missing downloaded file %s", base)
		require.Greater(t, len(got), 0, "downloaded file %s is empty", base)
		require.True(t, bytes.Equal(got, want), "gphoto2 downloaded bytes mismatch for %s", base)
	}
}
