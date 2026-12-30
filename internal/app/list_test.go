package app

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestListRequiresCameraFlag(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "c.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`
state_dir = "`+filepath.ToSlash(filepath.Join(dir, "state"))+`"
[[cameras]]
name = "6d2"
ip = "10.0.0.2"
dir = "`+filepath.ToSlash(dir)+`"
extensions = [".JPG"]
`), 0o644))
	var out bytes.Buffer
	err := List(t.Context(), ListOptions{ConfigPath: cfgPath}, &out)
	require.Error(t, err)
	require.Contains(t, err.Error(), "--camera NAME is required")
}
