package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMetricsStateTransitionsDoNotLeakOrMixCameras(t *testing.T) {
	m := New()
	m.SetState("6d2", "idle")
	m.SetState("g9x", "offline")
	m.SetState("6d2", "downloading")
	m.CameraUp.WithLabelValues("6d2").Set(1)
	m.FilesTotal.WithLabelValues("6d2").Inc()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()

	require.Contains(t, body, `ptpdrop_camera_state{camera="6d2",state="downloading"} 1`)
	require.Contains(t, body, `ptpdrop_camera_state{camera="g9x",state="offline"} 1`)
	require.NotContains(t, body, `ptpdrop_camera_state{camera="6d2",state="idle"}`)
	require.Contains(t, body, `ptpdrop_camera_up{camera="6d2"} 1`)
	require.Contains(t, body, `ptpdrop_files_downloaded_total{camera="6d2"} 1`)

	// Bounded labels: every metric line only uses label keys from an allowlist.
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "ptpdrop_") {
			continue
		}
		open := strings.IndexByte(line, '{')
		if open < 0 {
			continue
		}
		closeIdx := strings.IndexByte(line, '}')
		require.Greater(t, closeIdx, open)
		labels := line[open+1 : closeIdx]
		require.NotContains(t, labels, "filename=")
		require.NotContains(t, labels, "ip=")
		require.NotContains(t, labels, "handle=")
	}
}
