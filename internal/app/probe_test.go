package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/internal/manager"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func probeTestConfig(t *testing.T, ip string) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	state := filepath.Join(root, "state")
	dir := filepath.Join(root, "photos")
	cfg := filepath.Join(root, "config.toml")
	body := "state_dir = " + strconvQuote(state) + "\n[[cameras]]\nname = \"test\"\nip = " + strconvQuote(ip) +
		"\ndir = " + strconvQuote(dir) + "\nremote_mode = true\nevent_mode = true\n"
	require.NoError(t, os.WriteFile(cfg, []byte(body), 0o644))
	return cfg, state, dir
}

func strconvQuote(s string) string { return `"` + filepath.ToSlash(s) + `"` }

func TestProbeCapabilitiesOfflineValidationAndLock(t *testing.T) {
	cfg, state, _ := probeTestConfig(t, "192.0.2.55")
	for _, tc := range []struct {
		opts ProbeOptions
		want string
	}{
		{ProbeOptions{ConfigPath: cfg, Capabilities: true}, "--camera NAME is required"},
		{ProbeOptions{ConfigPath: cfg, Camera: "missing", Capabilities: true}, `unknown camera "missing"`},
		{ProbeOptions{ConfigPath: cfg, Camera: "test"}, "only --capabilities"},
	} {
		var out bytes.Buffer
		err := ProbeCapabilities(t.Context(), tc.opts, &out, &bytes.Buffer{})
		require.ErrorContains(t, err, tc.want)
		require.Empty(t, out.String())
	}
	lock, err := manager.AcquireCameraLock(state, "test", false)
	require.NoError(t, err)
	defer func() { _ = lock.Close() }()
	var out bytes.Buffer
	err = ProbeCapabilities(t.Context(), ProbeOptions{ConfigPath: cfg, Camera: "test", Capabilities: true}, &out, &bytes.Buffer{})
	require.ErrorContains(t, err, "managed by running ptpdrop run")
	require.Empty(t, out.String())
}

func TestProbeCapabilitiesLoopbackReadOnlyJSON(t *testing.T) {
	sim := ptpsim.New(ptpsim.Config{
		Model: "test camera", Serial: "test-serial", BatchInfoSupport: true,
		FS: ptpsim.NewMapFS(),
	})
	const ip = "127.0.0.19"
	_, err := sim.Start(ip + ":15740")
	require.NoError(t, err)
	defer func() { _ = sim.Close() }()
	var calls []uint16
	sim.OnOp = func(op uint16, _ []uint32) (uint16, bool) {
		calls = append(calls, op)
		return 0, false
	}
	cfg, _, dir := probeTestConfig(t, ip)
	var out, errOut bytes.Buffer
	err = ProbeCapabilities(context.Background(), ProbeOptions{ConfigPath: cfg, Camera: "test", Capabilities: true}, &out, &errOut)
	require.NoError(t, err, errOut.String())
	var report canon.Capabilities
	require.NoError(t, json.Unmarshal(out.Bytes(), &report))
	require.Equal(t, "test camera", report.Model)
	require.True(t, report.SupportsEOSBatchInfo)
	require.NotNil(t, report.EOSBatchProbe)
	require.True(t, report.EOSBatchProbe.Attempted)
	require.Contains(t, calls, ptp.OpGetDeviceInfo)
	require.Contains(t, calls, ptp.OpOpenSession)
	require.Contains(t, calls, ptp.OpCloseSession)
	for _, op := range calls {
		require.NotContains(t, []uint16{canon.OpSetRemoteMode, canon.OpSetEventMode, ptp.OpDeleteObject, ptp.OpSendObject}, op)
	}
	_, err = os.Stat(dir)
	require.True(t, os.IsNotExist(err), "probe created destination files: %v", err)
	require.Equal(t, 1, strings.Count(strings.TrimSpace(out.String()), "\n")+1, "expected one compact JSON object")
}
