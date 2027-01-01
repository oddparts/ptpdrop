package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/manager"
	"oddparts.dev/ptpdrop/internal/metrics"
	"oddparts.dev/ptpdrop/internal/store"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func setupWeb(t *testing.T, basePath string) (*httptest.Server, *store.Store) {
	t.Helper()
	ts, st, _ := setupWebWithDir(t, basePath)
	return ts, st
}

func setupWebWithDir(t *testing.T, basePath string) (*httptest.Server, *store.Store, string) {
	t.Helper()
	cameraDir := t.TempDir()
	cfg, err := config.Parse([]byte(`
state_dir = "` + filepath.ToSlash(t.TempDir()) + `"
[web]
listen = "127.0.0.1:8787"
base_path = "` + basePath + `"
[[cameras]]
name = "6d2"
ip = "192.0.2.93"
dir = "` + filepath.ToSlash(cameraDir) + `"
`))
	require.NoError(t, err)
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "s.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	require.NoError(t, st.TouchCameraState(ctx, store.CameraState{CameraName: "6d2", CameraSerial: "S1", Model: "Canon EOS 6D Mark II"}))
	require.NoError(t, st.ReplaceObjectCache(ctx, "S1", map[uint32]ptp.ObjectInfo{
		11: {Filename: "IMG_0001.JPG", Size: 12345, CaptureDateRaw: "20261229T120000"},
	}))

	m := metrics.New()
	mgr := manager.NewManager(cfg, st, m, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	mgr.SetMountRefRoot("")
	srv := New(cfg, mgr, st, m, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st, cameraDir
}

func TestStatusPreviewAndObjectsEndpoints(t *testing.T) {
	ts, st := setupWeb(t, "")
	ctx := context.Background()
	require.NoError(t, st.ReplaceDirFiles(ctx, "6d2", []store.DirEntry{{RelPath: "IMG_0001.JPG", Filename: "IMG_0001.JPG", ByteSize: 12345}}))

	r, err := http.Get(ts.URL + "/")
	require.NoError(t, err)
	body, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Contains(t, string(body), "./static/app.js")

	r, err = http.Get(ts.URL + "/api/status")
	require.NoError(t, err)
	var snap map[string]any
	require.NoError(t, json.NewDecoder(r.Body).Decode(&snap))
	_ = r.Body.Close()
	require.Equal(t, http.StatusOK, r.StatusCode)
	require.Len(t, snap["cameras"], 1)

	// Object list shows on_disk status for matching dir_files row.
	r, err = http.Get(ts.URL + "/api/cameras/6d2/objects")
	require.NoError(t, err)
	var objs map[string]any
	require.NoError(t, json.NewDecoder(r.Body).Decode(&objs))
	_ = r.Body.Close()
	require.EqualValues(t, 1, objs["total"])

	// Preview with custom template override.
	r, err = http.Post(
		ts.URL+"/api/preview",
		"application/json",
		bytes.NewBufferString(`{"camera":"6d2","layout":"date","dir_template":"{{ .Year }}/{{ .Date }}","filename_template":"{{ .Filename }}"}`),
	)
	require.NoError(t, err)
	var prev map[string]any
	require.NoError(t, json.NewDecoder(r.Body).Decode(&prev))
	_ = r.Body.Close()
	require.Equal(t, true, prev["ok"])

	// Invalid path traversal template returns ok=false JSON error cleanly.
	r, err = http.Post(ts.URL+"/api/preview", "application/json", bytes.NewBufferString(`{"camera":"6d2","layout":"custom","dir_template":"../escape"}`))
	require.NoError(t, err)
	require.NoError(t, json.NewDecoder(r.Body).Decode(&prev))
	_ = r.Body.Close()
	require.Equal(t, false, prev["ok"])

	// Invalid download body rejected 400; valid accepted 202; unknown camera 404.
	r, _ = http.Post(ts.URL+"/api/cameras/6d2/download", "application/json", bytes.NewBufferString(`{}`))
	require.Equal(t, http.StatusBadRequest, r.StatusCode)
	_ = r.Body.Close()
	r, _ = http.Post(ts.URL+"/api/cameras/6d2/download", "application/json", bytes.NewBufferString(`{"all_new":true}`))
	require.Equal(t, http.StatusAccepted, r.StatusCode)
	_ = r.Body.Close()
	r, _ = http.Get(ts.URL + "/api/cameras/nope/objects")
	require.Equal(t, http.StatusNotFound, r.StatusCode)
	_ = r.Body.Close()

	r, _ = http.Get(ts.URL + "/healthz")
	require.Equal(t, http.StatusOK, r.StatusCode)
	_ = r.Body.Close()
	r, _ = http.Get(ts.URL + "/metrics")
	mb, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	require.Contains(t, string(mb), "ptpdrop_")
}

func TestStatusResumablePartialsRequireReadableJournal(t *testing.T) {
	ts, _, dir := setupWebWithDir(t, "")
	getCount := func() float64 {
		t.Helper()
		resp, err := http.Get(ts.URL + "/api/status")
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var snap struct {
			Cameras []struct {
				ResumablePartials float64   `json:"resumable_partials"`
				ActiveFile        *struct{} `json:"active_file"`
			} `json:"cameras"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&snap))
		require.Len(t, snap.Cameras, 1)
		return snap.Cameras[0].ResumablePartials
	}
	require.Zero(t, getCount())
	partialDir := filepath.Join(dir, ".ptpdrop-partial")
	require.NoError(t, os.MkdirAll(partialDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(partialDir, "bare.part"), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(partialDir, "tmp.part"), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(partialDir, "tmp.part.journal.json.tmp"), []byte("{}"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(partialDir, "folder.part"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(partialDir, "folder.part.journal.json"), []byte("{}"), 0o600))
	require.Zero(t, getCount())
	require.NoError(t, os.WriteFile(filepath.Join(partialDir, "valid.part"), []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(partialDir, "valid.part.journal.json"), []byte("{}"), 0o600))
	require.Equal(t, float64(1), getCount())
}

func TestSSEFirstFrameAndCoalescingStream(t *testing.T) {
	ts, _ := setupWeb(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	br := bufio.NewReader(resp.Body)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		line, err := br.ReadString('\n')
		require.NoError(t, err)
		if strings.HasPrefix(line, "data: ") {
			require.Contains(t, line, "cameras")
			return
		}
	}
	t.Fatal("no SSE data frame received before timeout")
}

func TestBasePathMount(t *testing.T) {
	ts, _ := setupWeb(t, "/ptpdrop")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	r, err := client.Get(ts.URL + "/ptpdrop/api/status")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, r.StatusCode)
	_ = r.Body.Close()

	r, err = client.Get(ts.URL + "/ptpdrop")
	require.NoError(t, err)
	require.Equal(t, http.StatusFound, r.StatusCode)
	require.Equal(t, "/ptpdrop/", r.Header.Get("Location"))
	_ = r.Body.Close()

	r, err = client.Get(ts.URL + "/api/status")
	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, r.StatusCode)
	_ = r.Body.Close()

	r, err = client.Get(ts.URL + "/ptpdrop/")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, r.StatusCode)
	_ = r.Body.Close()
}
