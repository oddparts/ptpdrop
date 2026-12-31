package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChunkedDownloadDefaultsFalseAndParsesOptIn(t *testing.T) {
	cfg, err := Parse([]byte("state_dir = \"/tmp/ptpdrop-state\"\n\n[[cameras]]\nname = \"a\"\nip = \"10.0.0.1\"\ndir = \"/tmp/a\"\n\n[[cameras]]\nname = \"b\"\nip = \"10.0.0.2\"\ndir = \"/tmp/b\"\nchunked_download = true\n"))
	require.NoError(t, err)
	require.Len(t, cfg.Cameras, 2)
	require.False(t, cfg.Cameras[0].ChunkedDownload)
	require.True(t, cfg.Cameras[1].ChunkedDownload)
}
