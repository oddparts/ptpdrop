package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChunkedDownloadDefaultsFalseAndParsesOptIn(t *testing.T) {
	cfg, err := Parse([]byte(`
state_dir = "/tmp/ptpdrop-state"

[[cameras]]
name = "a"
ip = "10.0.0.1"
dir = "/tmp/a"

[[cameras]]
name = "b"
ip = "10.0.0.2"
dir = "/tmp/b"
chunked_download = true
`))
	require.NoError(t, err)
	require.Len(t, cfg.Cameras, 2)
	require.False(t, cfg.Cameras[0].ChunkedDownload)
	require.True(t, cfg.Cameras[1].ChunkedDownload)
}
