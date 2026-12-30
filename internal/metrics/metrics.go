// Package metrics exposes Prometheus metrics for ptpdrop.
package metrics

import (
	"net/http"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics holds registered metric vecs with bounded label sets.
type Metrics struct {
	reg *prometheus.Registry

	CameraUp     *prometheus.GaugeVec
	CameraState  *prometheus.GaugeVec
	FilesTotal   *prometheus.CounterVec
	BytesTotal   *prometheus.CounterVec
	FailedTotal  *prometheus.CounterVec
	ActiveDone   *prometheus.GaugeVec
	ActiveTotal  *prometheus.GaugeVec
	LastFileTime *prometheus.GaugeVec

	mu        sync.Mutex
	lastState map[string]string
}

// New constructs and registers metrics on a dedicated registry.
func New() *Metrics {
	r := prometheus.NewRegistry()
	m := &Metrics{
		reg:       r,
		lastState: map[string]string{},
		CameraUp: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ptpdrop_camera_up",
			Help: "Whether the camera PTP session is currently open and ready.",
		}, []string{"camera"}),
		CameraState: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ptpdrop_camera_state",
			Help: "Current camera worker state (1 for active state label).",
		}, []string{"camera", "state"}),
		FilesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ptpdrop_files_downloaded_total",
			Help: "Total files downloaded over PTP by ptpdrop (excludes already-on-disk skips).",
		}, []string{"camera"}),
		BytesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ptpdrop_bytes_downloaded_total",
			Help: "Total bytes downloaded over PTP by ptpdrop.",
		}, []string{"camera"}),
		FailedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ptpdrop_transfers_failed_total",
			Help: "Total interrupted or failed transfer attempts.",
		}, []string{"camera"}),
		ActiveDone: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ptpdrop_active_file_bytes_downloaded",
			Help: "Bytes downloaded of the currently active file.",
		}, []string{"camera"}),
		ActiveTotal: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ptpdrop_active_file_bytes_total",
			Help: "Total size of the currently active file.",
		}, []string{"camera"}),
		LastFileTime: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ptpdrop_last_file_download_timestamp_seconds",
			Help: "Unix timestamp when the last file finished downloading.",
		}, []string{"camera"}),
	}
	r.MustRegister(
		m.CameraUp, m.CameraState, m.FilesTotal, m.BytesTotal, m.FailedTotal,
		m.ActiveDone, m.ActiveTotal, m.LastFileTime,
	)
	return m
}

// Handler returns the HTTP handler serving /metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// SetState updates the current state label for a camera without affecting other cameras.
func (m *Metrics) SetState(camera, state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if prev, ok := m.lastState[camera]; ok && prev != state {
		m.CameraState.DeleteLabelValues(camera, prev)
	}
	m.lastState[camera] = state
	m.CameraState.WithLabelValues(camera, state).Set(1)
}
