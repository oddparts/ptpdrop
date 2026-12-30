package config

import (
	"testing"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip/canon"
)

func TestMinimalConfigDefaults(t *testing.T) {
	cfg, err := Parse([]byte(`
state_dir = "/tmp/state"
[[cameras]]
name = "6d2"
ip = "192.0.2.93"
dir = "/photos/6d2"
`))
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:8787", cfg.Web.Listen)
	require.Equal(t, ModeAll, cfg.Cameras[0].Mode)
	require.Equal(t, "flat", cfg.Cameras[0].Layout)
	require.Equal(t, []string{".CR2", ".JPG", ".MP4"}, cfg.Cameras[0].Extensions)
	require.Equal(t, canon.DefaultGUID, cfg.Cameras[0].GUID)
	require.Equal(t, "192.0.2.93:15740", cfg.Cameras[0].Addr())
	require.NotNil(t, cfg.Cameras[0].Templates)
}

func TestUnknownKeysRejected(t *testing.T) {
	_, err := Parse([]byte(`
state_dir = "/tmp/state"
bogus_key = 42
[[cameras]]
name = "6d2"
ip = "192.0.2.93"
dir = "/photos/6d2"
`))
	require.Error(t, err)
	require.Contains(t, err.Error(), "bogus_key")
}

func TestConfigValidationErrors(t *testing.T) {
	base := `
state_dir = "/tmp/state"
[[cameras]]
name = "6d2"
ip = "192.0.2.93"
dir = "/photos/6d2"
`
	extra := `mode = "bogus"`
	_, err := Parse([]byte(base + extra))
	require.Error(t, err)

	badAuto := `
state_dir = "/tmp/state"
[[cameras]]
name = "a"
ip = "auto"
dir = "/d1"
[[cameras]]
name = "b"
ip = "10.0.0.2"
dir = "/d2"
`
	_, err = Parse([]byte(badAuto))
	require.Error(t, err)

	oneAuto := `
state_dir = "/tmp/state"
[[cameras]]
name = "a"
ip = "auto"
dir = "/d1"
`
	_, err = Parse([]byte(oneAuto))
	require.NoError(t, err)

	dupIP := `
state_dir = "/tmp/state"
[[cameras]]
name = "a"
ip = "10.0.0.5"
dir = "/d1"
[[cameras]]
name = "b"
ip = "10.0.0.5"
dir = "/d2"
`
	_, err = Parse([]byte(dupIP))
	require.Error(t, err)
}

func TestBasePathNormalized(t *testing.T) {
	cfg, err := Parse([]byte(`
state_dir = "/tmp/state"
[web]
listen = "127.0.0.1:8787"
base_path = "/ptpdrop/"
[[cameras]]
name = "g9x"
ip = "192.0.2.94"
dir = "/photos/g9x"
extensions = ["jpg", ".mp4"]
`))
	require.NoError(t, err)
	require.Equal(t, "/ptpdrop", cfg.Web.BasePath)
	require.Equal(t, []string{".JPG", ".MP4"}, cfg.Cameras[0].Extensions)
}
