package config

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testCameraConfig(fields string) []byte {
	return []byte("state_dir = \"/tmp/state\"\n[[cameras]]\nname = \"sample\"\nip = \"192.0.2.10\"\ndir = \"/tmp/photos\"\n" + fields)
}

func TestCameraPollAndChunkDefaultsAndTOML(t *testing.T) {
	cfg, err := Parse(testCameraConfig(""))
	require.NoError(t, err)
	require.Equal(t, 15*time.Second, cfg.Cameras[0].EffectivePollInterval())
	require.Equal(t, uint32(128<<10), cfg.Cameras[0].EffectiveChunkSize())

	cfg, err = Parse(testCameraConfig("poll_interval = \"20s\"\nchunk_size = 131072\n"))
	require.NoError(t, err)
	require.Equal(t, 20*time.Second, cfg.Cameras[0].EffectivePollInterval())
	require.Equal(t, uint32(131072), cfg.Cameras[0].EffectiveChunkSize())
}

func TestCameraPollAndChunkValidation(t *testing.T) {
	for _, tc := range []struct {
		field string
		value string
	}{
		{"poll_interval", "\"-1s\""},
		{"poll_interval", "\"1.999s\""},
		{"poll_interval", "\"30m1s\""},
		{"chunk_size", "16383"},
		{"chunk_size", "4194305"},
		{"chunk_size", "16385"},
	} {
		t.Run(tc.field+tc.value, func(t *testing.T) {
			_, err := Parse(testCameraConfig(fmt.Sprintf("%s = %s\n", tc.field, tc.value)))
			require.ErrorContains(t, err, "camera \"sample\" "+tc.field)
		})
	}
	for _, fields := range []string{
		"poll_interval = \"0s\"\nchunk_size = 0\n",
		"poll_interval = \"2s\"\nchunk_size = 16384\n",
		"poll_interval = \"30m\"\nchunk_size = 4194304\n",
	} {
		cfg, err := Parse(testCameraConfig(fields))
		require.NoError(t, err)
		require.NotNil(t, cfg)
	}
	_, err := Parse([]byte("poll_interval = \"20s\"\n" + string(testCameraConfig(""))))
	require.ErrorContains(t, err, "poll_interval")
}
