package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	for _, name := range []string{"run", "pull", "probe", "preview", "list", "check-config"} {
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

func TestRunCLIPullCameraFlagValidation(t *testing.T) {
	cfg := writeCfg(t, `
state_dir = "`+filepath.ToSlash(t.TempDir())+`"
[[cameras]]
name = "6d2"
ip = "192.0.2.93"
dir = "/photos/6d2"
`)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "neither camera nor all",
			args: []string{"pull", "-c", cfg},
			want: "specify either --camera NAME or --all",
		},
		{
			name: "both camera and all",
			args: []string{"pull", "-c", cfg, "--camera", "6d2", "--all"},
			want: "specify either --camera NAME or --all",
		},
		{
			name: "unknown camera name",
			args: []string{"pull", "-c", cfg, "--camera", "nope"},
			want: `unknown camera "nope" in config`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			rc := runCLI(context.Background(), append([]string{"ptpdrop"}, tc.args...), &out, &errOut)
			require.NotEqual(t, 0, rc, "expected non-zero exit; stdout=%s stderr=%s", out.String(), errOut.String())
			require.Contains(t, errOut.String(), tc.want)
		})
	}
}

func TestRunCLIListAndPreviewValidation(t *testing.T) {
	cfg := writeCfg(t, `
state_dir = "`+filepath.ToSlash(t.TempDir())+`"
[[cameras]]
name = "6d2"
ip = "192.0.2.93"
dir = "/photos/6d2"
`)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "list missing camera",
			args: []string{"list", "-c", cfg},
			want: "--camera NAME is required",
		},
		{
			name: "list unknown camera cached",
			args: []string{"list", "-c", cfg, "--camera", "missing", "--cached"},
			want: `unknown camera "missing" in config`,
		},
		{
			name: "preview unknown camera",
			args: []string{"preview", "--sample", "-c", cfg, "--camera", "missing"},
			want: `unknown camera "missing" in config`,
		},
		{
			name: "preview unknown preset",
			args: []string{"preview", "--sample", "-c", cfg, "--preset", "bogus"},
			want: `unknown layout preset "bogus"`,
		},
		{
			name: "preview escaping dir template",
			args: []string{"preview", "--sample", "-c", cfg, "--dir-template", "../escape"},
			want: "dir_template",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			rc := runCLI(context.Background(), append([]string{"ptpdrop"}, tc.args...), &out, &errOut)
			require.NotEqual(t, 0, rc, "stdout=%s stderr=%s", out.String(), errOut.String())
			require.Contains(t, errOut.String(), tc.want)
		})
	}

	// app.Preview does not reject --sample with --live: --sample takes precedence offline.
	var out, errOut bytes.Buffer
	rc := runCLI(context.Background(), []string{"ptpdrop", "preview", "--sample", "--live", "--json", "-c", cfg}, &out, &errOut)
	require.Equal(t, 0, rc, "stderr: %s", errOut.String())
	require.Contains(t, out.String(), `"source":"sample"`)
}

func TestRunCLIProbeAndPullJSONFlagValidation(t *testing.T) {
	cfg := writeCfg(t, `
state_dir = "`+filepath.ToSlash(t.TempDir())+`"
[[cameras]]
name = "test"
ip = "192.0.2.93"
dir = "`+filepath.ToSlash(t.TempDir())+`"
`)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"probe", "-c", cfg}, "--camera NAME is required"},
		{[]string{"probe", "-c", cfg, "--camera", "missing"}, `unknown camera "missing"`},
		{[]string{"probe", "-c", cfg, "--camera", "test", "--capabilities=false"}, "only --capabilities"},
		{[]string{"probe", "-c", cfg, "--camera", "test", "--sample-handle=-1"}, "--sample-handle must"},
		{[]string{"probe", "-c", cfg, "--camera", "test", "--sample-handle=4294967296"}, "--sample-handle must"},
	} {
		var out, errOut bytes.Buffer
		rc := runCLI(t.Context(), append([]string{"ptpdrop"}, tc.args...), &out, &errOut)
		require.Equal(t, 1, rc)
		require.Contains(t, errOut.String(), tc.want)
		require.Empty(t, out.String())
	}
	var out, errOut bytes.Buffer
	rc := runCLI(t.Context(), []string{"ptpdrop", "pull", "-c", cfg, "--camera", "missing", "--json"}, &out, &errOut)
	require.Equal(t, 1, rc)
	require.Contains(t, errOut.String(), `unknown camera "missing"`)
	require.Empty(t, out.String())
}

func TestRunCLIInvalidLogFlagsFailBeforeStarting(t *testing.T) {
	cfg := writeCfg(t, `
state_dir = "`+filepath.ToSlash(t.TempDir())+`"
[[cameras]]
name = "6d2"
ip = "192.0.2.93"
dir = "/photos/6d2"
`)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "invalid log level",
			args: []string{"run", "-c", cfg, "--log-level", "verbose"},
			want: "invalid log-level",
		},
		{
			name: "invalid log format",
			args: []string{"run", "-c", cfg, "--log-format", "yaml"},
			want: "invalid log-format",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var out, errOut bytes.Buffer
			rc := runCLI(ctx, append([]string{"ptpdrop"}, tc.args...), &out, &errOut)
			require.Equal(t, 1, rc, "stdout=%s stderr=%s", out.String(), errOut.String())
			require.Contains(t, errOut.String(), tc.want)
		})
	}
}
