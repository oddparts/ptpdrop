package test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCrossOracleLibpictClient(t *testing.T) {
	if os.Getenv("PTPDROP_CROSS_ORACLE") != "1" {
		t.Skip("set PTPDROP_CROSS_ORACLE=1 to run cross-implementation oracle tests")
	}
	camBin := os.Getenv("PTPDROP_FAKE_CAMERA_BIN")
	require.NotEmpty(t, camBin, "PTPDROP_FAKE_CAMERA_BIN is required")
	pictBin, err := exec.LookPath("pict-client")
	require.NoError(t, err, "pict-client binary must be on PATH in oracle image")

	fixtures := t.TempDir()
	files := map[string]int{
		"DCIM/100CANON/IMG_0001.JPG": 300_123,
		"DCIM/100CANON/IMG_0002.CR2": 1_200_456,
		"DCIM/100CANON/MVI_0003.MP4": 450_001,
		"TOP.JPG":                    90_123,
	}
	wantByBase := map[string][]byte{}
	for rel, sz := range files {
		data := make([]byte, sz)
		for i := range data {
			data[i] = byte((i*29 + len(rel)*7) % 251)
		}
		full := filepath.Join(fixtures, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, data, 0o644))
		wantByBase[filepath.Base(rel)] = data
	}

	addr := "127.0.0.75:15740"
	startFakeCameraProc(t, camBin, addr, fixtures)

	outDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, pictBin, "127.0.0.75", "15740", outDir)
	rawOut, err := cmd.CombinedOutput()
	out := string(rawOut)
	t.Logf("pict-client output:\n%s", out)
	require.NoError(t, err, "pict-client failed: %v", err)

	require.Contains(t, out, "MODEL Canon EOS 6D Mark II")
	require.Contains(t, out, "QUERYCHECK root=", "GetObjectHandles format/parent query assertions must pass")
	require.Contains(t, out, " OK\n")
	require.Contains(t, out, fmt.Sprintf("TOTAL_FILES %d\n", len(files)))

	entries, err := os.ReadDir(outDir)
	require.NoError(t, err)
	require.Len(t, entries, len(files), "libpict must download exactly the fixture files (folders skipped)")
	gotByBase := map[string][]byte{}
	for _, e := range entries {
		require.False(t, e.IsDir(), "unexpected subdir %s", e.Name())
		_, base, ok := strings.Cut(e.Name(), "_")
		require.True(t, ok, "expected <index>_<base> filename from pict-client, got %s", e.Name())
		data, rerr := os.ReadFile(filepath.Join(outDir, e.Name()))
		require.NoError(t, rerr)
		require.NotEmpty(t, data, "downloaded file %s is empty", base)
		require.NotContains(t, gotByBase, base, "duplicate download for %s", base)
		gotByBase[base] = data
	}
	require.Len(t, gotByBase, len(wantByBase))
	for base, want := range wantByBase {
		got, ok := gotByBase[base]
		require.True(t, ok, "libpict did not download %s", base)
		require.True(t, bytes.Equal(got, want), "libpict bytes mismatch for %s (got %d bytes, want %d)", base, len(got), len(want))
	}
}
