// Package web serves the dashboard UI, JSON API, SSE stream and metrics.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/layout"
	"oddparts.dev/ptpdrop/internal/manager"
	"oddparts.dev/ptpdrop/internal/metrics"
	"oddparts.dev/ptpdrop/internal/plan"
	"oddparts.dev/ptpdrop/internal/store"
)

//go:embed static/*
var staticFiles embed.FS

// Server holds HTTP handler dependencies.
type Server struct {
	cfg    *config.Config
	mgr    *manager.Manager
	st     *store.Store
	m      *metrics.Metrics
	logger *slog.Logger
	mux    *http.Handler
}

// New builds a Server with routes and optional base_path support.
func New(cfg *config.Config, mgr *manager.Manager, st *store.Store, m *metrics.Metrics, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{cfg: cfg, mgr: mgr, st: st, m: m, logger: logger}
	mux := http.NewServeMux()

	indexBytes, _ := staticFiles.ReadFile("static/index.html")
	sub, _ := fs.Sub(staticFiles, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static", http.FileServer(http.FS(sub))))

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexBytes)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.Handle("GET /metrics", m.Handler())

	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /api/cameras/{name}/objects", s.handleObjects)
	mux.HandleFunc("POST /api/preview", s.handlePreview)
	mux.HandleFunc("POST /api/cameras/{name}/scan", s.handleScan)
	mux.HandleFunc("POST /api/cameras/{name}/download", s.handleDownload)
	mux.HandleFunc("POST /api/cameras/{name}/pause", func(w http.ResponseWriter, r *http.Request) {
		s.handlePause(w, r, true)
	})
	mux.HandleFunc("POST /api/cameras/{name}/resume", func(w http.ResponseWriter, r *http.Request) {
		s.handlePause(w, r, false)
	})

	var h http.Handler = mux
	basePath := cfg.Web.BasePath
	if basePath != "" {
		inner := http.StripPrefix(basePath, mux)
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == basePath {
				http.Redirect(w, r, basePath+"/", http.StatusFound)
				return
			}
			if !strings.HasPrefix(r.URL.Path, basePath+"/") {
				http.NotFound(w, r)
				return
			}
			inner.ServeHTTP(w, r)
		})
	}
	s.mux = &h
	return s
}

// Handler returns the root HTTP handler (usable directly in httptest tests).
func (s *Server) Handler() http.Handler {
	return *s.mux
}

// HTTPServer builds an http.Server without WriteTimeout so SSE streams stay open.
func (s *Server) HTTPServer() *http.Server {
	return &http.Server{
		Addr:              s.cfg.Web.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}

func writeErrJSON(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
}

func (s *Server) statusSnapshot(ctx context.Context) manager.Snapshot {
	snap := s.mgr.Snapshot(ctx)
	for i := range snap.Cameras {
		if cam := s.cfg.CameraByName(snap.Cameras[i].Name); cam != nil {
			snap.Cameras[i].ResumablePartials = resumablePartials(cam.Dir)
		}
	}
	return snap
}

func resumablePartials(dir string) int {
	partialDir := filepath.Join(dir, ".ptpdrop-partial")
	entries, err := os.ReadDir(partialDir)
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".part") || !entry.Type().IsRegular() {
			continue
		}
		journal, openErr := os.Open(filepath.Join(partialDir, entry.Name()+".journal.json"))
		if openErr != nil {
			continue
		}
		info, statErr := journal.Stat()
		_ = journal.Close()
		if statErr == nil && info.Mode().IsRegular() {
			count++
		}
	}
	return count
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.statusSnapshot(ctx))
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErrJSON(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sendSnap := func() bool {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		data, err := json.Marshal(s.statusSnapshot(ctx))
		if err != nil {
			return true
		}
		_, err = fmt.Fprintf(w, "event: status\ndata: %s\n\n", data)
		if err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !sendSnap() {
		return
	}
	ticker := time.NewTicker(750 * time.Millisecond)
	defer ticker.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if !sendSnap() {
				return
			}
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleObjects(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	camCfg := s.cfg.CameraByName(name)
	if camCfg == nil {
		writeErrJSON(w, http.StatusNotFound, "unknown camera")
		return
	}
	q := r.URL.Query()
	offset := atoiDefault(q.Get("offset"), 0)
	if offset < 0 {
		offset = 0
	}
	limit := atoiDefault(q.Get("limit"), 100)
	if limit < 1 || limit > 500 {
		limit = 100
	}
	pendingOnly := q.Get("pending") == "1"

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	objects := s.mgr.EnumerateObjects(ctx, name)
	cands := plan.CandidatesFromObjects(objects)
	snap, err := s.st.LoadDedupSnapshot(ctx, name)
	if err != nil {
		writeErrJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	occupied, _ := s.st.LoadDirOccupied(ctx, name)
	planCam := *camCfg
	if planCam.Mode == config.ModeManual {
		planCam.Mode = config.ModeAll // Show new-file eligibility per criteria even in manual mode.
	}
	items, _ := plan.Run(cands, plan.Input{Camera: planCam, Dedup: snap, OccupiedRel: occupied})

	type objJSON struct {
		Handle   uint32 `json:"handle"`
		Filename string `json:"filename"`
		Size     uint64 `json:"size"`
		Capture  string `json:"capture_time"`
		Status   string `json:"status"`
	}
	all := []objJSON{}
	for _, it := range items {
		st := actionLabel(it.Action)
		if pendingOnly && it.Action != plan.ActionDownload {
			continue
		}
		all = append(all, objJSON{
			Handle:   it.Handle,
			Filename: it.SourceFilename,
			Size:     it.Size,
			Capture:  it.Capture,
			Status:   st,
		})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Filename < all[j].Filename })
	total := len(all)
	if offset > total {
		offset = total
	}
	end := min(offset+limit, total)
	page := all[offset:end]
	if page == nil {
		page = []objJSON{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total":  total,
		"offset": offset,
		"limit":  limit,
		"items":  page,
	})
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

func actionLabel(a plan.Action) string {
	switch a {
	case plan.ActionDownload:
		return "new"
	case plan.ActionSkipUpload:
		return "uploaded"
	case plan.ActionSkipOnDisk:
		return "on_disk"
	default:
		return "filtered"
	}
}

type previewRequest struct {
	Camera           string `json:"camera"`
	Layout           string `json:"layout"`
	DirTemplate      string `json:"dir_template"`
	FilenameTemplate string `json:"filename_template"`
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	var req previewRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErrJSON(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	camCfg := s.cfg.CameraByName(req.Camera)
	if camCfg == nil {
		writeErrJSON(w, http.StatusNotFound, "unknown camera")
		return
	}
	camCopy := *camCfg
	if req.Layout != "" {
		camCopy.Layout = req.Layout
	}
	camCopy.DirTemplate = req.DirTemplate
	camCopy.FilenameTemplate = req.FilenameTemplate

	tmpl, err := layout.Compile(camCopy.Layout, camCopy.DirTemplate, camCopy.FilenameTemplate)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	camCopy.Templates = tmpl

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	objects := s.mgr.EnumerateObjects(ctx, req.Camera)
	source := "card"
	if len(objects) == 0 {
		source = "sample"
	}
	cands := plan.CandidatesFromObjects(objects)
	if len(cands) == 0 {
		cands = plan.SampleCandidates()
	}
	snap, err := s.st.LoadDedupSnapshot(ctx, req.Camera)
	if err != nil {
		writeErrJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	occupied, _ := s.st.LoadDirOccupied(ctx, req.Camera)
	planCam := camCopy
	if planCam.Mode == config.ModeManual {
		planCam.Mode = config.ModeAll // Layout preview shows where matching files would land.
	}
	items, counts := plan.Run(cands, plan.Input{
		Camera:       planCam,
		Dedup:        snap,
		CameraModel:  s.mgr.ModelFor(req.Camera),
		Serial:       s.mgr.SerialFor(req.Camera),
		OccupiedRel:  occupied,
		FallbackTime: time.Now(),
	})
	totalItems := len(items)
	if len(items) > 50 {
		items = items[:50]
	}
	if items == nil {
		items = []plan.Item{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"source":      source,
		"counts":      counts,
		"items":       items,
		"total_items": totalItems,
	})
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.mgr.ScanNow(name) {
		writeErrJSON(w, http.StatusNotFound, "unknown camera")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handlePause(w http.ResponseWriter, r *http.Request, pause bool) {
	name := r.PathValue("name")
	if !s.mgr.SetPaused(name, pause) {
		writeErrJSON(w, http.StatusNotFound, "unknown camera")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var body struct {
		Handles []uint32 `json:"handles"`
		AllNew  bool     `json:"all_new"`
		Force   bool     `json:"force"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeErrJSON(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if !body.AllNew && len(body.Handles) == 0 {
		writeErrJSON(w, http.StatusBadRequest, "provide handles or all_new")
		return
	}
	if !s.mgr.QueueDownload(name, body.Handles, body.AllNew, body.Force) {
		writeErrJSON(w, http.StatusNotFound, "unknown camera")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}
