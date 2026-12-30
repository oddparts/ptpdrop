package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeCfg(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	return p
}

func TestRunCLIHelpShowsPublicCommandsAndHidesHealthcheck(t *testing.T) {
	var out, errOut bytes.Buffer
	rc := runCLI(context.Background(), []string{"ptpdrop", "--help"}, &out, &errOut)
	require.Equal(t, 0, rc, "stderr: %s", errOut.String())
	text := out.String()
	for _, name := range []string{"run", "pull", "preview", "list", "check-config"} {
		require.Contains(t, text, name)
	}
	require.NotContains(t, text, "healthcheck")
}

func TestRunCLICheckConfigAndPreviewSample(t *testing.T) {
	cfg := writeCfg(t, `
state_dir = "`+filepath.ToSlash(t.TempDir())+`"
[[cameras]]
name = "6d2"
ip = "192.0.2.93"
dir = "/photos/6d2"
`)
	var out, errOut bytes.Buffer
	rc := runCLI(context.Background(), []string{"ptpdrop", "check-config", "-c", cfg}, &out, &errOut)
	require.Equal(t, 0, rc, "err: %s", errOut.String())
	require.Contains(t, out.String(), "configuration OK")

	out.Reset()
	rc = runCLI(context.Background(), []string{"ptpdrop", "preview", "--sample", "--preset", "date", "-c", cfg}, &out, &errOut)
	require.Equal(t, 0, rc, "err: %s", errOut.String())
	require.Contains(t, out.String(), "download:")
	require.Contains(t, out.String(), "2026/")

	out.Reset()
	rc = runCLI(context.Background(), []string{"ptpdrop", "preview", "--sample", "--json", "-c", cfg}, &out, &errOut)
	require.Equal(t, 0, rc)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
	require.NotNil(t, parsed["cameras"])

	// Unknown key config fails check-config cleanly with non-zero exit code.
	badCfg := writeCfg(t, "state_dir = \"/tmp/x\"\nunknown_thing = 1\n")
	out.Reset()
	errOut.Reset()
	rc = runCLI(context.Background(), []string{"ptpdrop", "check-config", "-c", badCfg}, &out, &errOut)
	require.NotEqual(t, 0, rc)
	require.True(t, strings.Contains(errOut.String(), "unknown_thing"))

	// pull with neither --camera nor --all exits non-zero.
	errOut.Reset()
	rc = runCLI(context.Background(), []string{"ptpdrop", "pull", "-c", cfg}, &out, &errOut)
	require.NotEqual(t, 0, rc)
}
