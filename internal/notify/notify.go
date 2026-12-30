// Package notify sends debounced batch summaries to ntfy and dashboard callbacks.
package notify

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Summary is one completed batch notification payload.
type Summary struct {
	Camera   string    `json:"camera"`
	Files    int       `json:"files"`
	Bytes    int64     `json:"bytes"`
	Title    string    `json:"title"`
	Message  string    `json:"message"`
	Complete bool      `json:"complete"`
	At       time.Time `json:"at"`
}

type camBatch struct {
	files    int
	bytes    int64
	extCount map[string]int
	lastFile time.Time
	pending  int
	dirty    bool
}

// Notifier accumulates file completions per camera and flushes debounced summaries.
type Notifier struct {
	url     string
	quiet   time.Duration
	token   string
	logger  *slog.Logger
	client  *http.Client
	onFlush func(Summary)

	mu    sync.Mutex
	batch map[string]*camBatch
}

// New creates a Notifier. If url is empty, summaries are logged and passed to onFlush only.
func New(url string, quiet time.Duration, token string, logger *slog.Logger, onFlush func(Summary)) *Notifier {
	if quiet <= 0 {
		quiet = 15 * time.Second
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Notifier{
		url:     strings.TrimSpace(url),
		quiet:   quiet,
		token:   token,
		logger:  logger,
		client:  &http.Client{Timeout: 8 * time.Second},
		onFlush: onFlush,
		batch:   map[string]*camBatch{},
	}
}

func (n *Notifier) getBatchLocked(cam string) *camBatch {
	b := n.batch[cam]
	if b == nil {
		b = &camBatch{extCount: map[string]int{}}
		n.batch[cam] = b
	}
	return b
}

// AddFile records a completed file in the camera's current batch.
func (n *Notifier) AddFile(cam, filename string, size int64) {
	ext := strings.ToUpper(strings.TrimPrefix(fileExt(filename), "."))
	if ext == "" {
		ext = "FILE"
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	b := n.getBatchLocked(cam)
	b.files++
	b.bytes += size
	b.extCount[ext]++
	b.lastFile = time.Now()
	b.dirty = true
}

// SetPending updates remaining pending file count for a camera batch.
func (n *Notifier) SetPending(cam string, pending int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	b := n.getBatchLocked(cam)
	b.pending = pending
}

func (n *Notifier) flushReady(now time.Time, force bool) {
	type toSend struct {
		s Summary
		u string
	}
	var ready []toSend

	n.mu.Lock()
	for cam, b := range n.batch {
		if !b.dirty || b.files == 0 {
			continue
		}
		idleEnough := now.Sub(b.lastFile) >= n.quiet
		if !force && !idleEnough {
			continue
		}
		// Don't claim "safe to turn off" while files are still queued for download.
		if b.pending > 0 && !force {
			// Keep accumulating while still actively downloading unless quiet stalled for 4x quiet period.
			if now.Sub(b.lastFile) < 4*n.quiet {
				continue
			}
		}
		s := makeSummary(cam, b)
		b.files = 0
		b.bytes = 0
		b.extCount = map[string]int{}
		b.dirty = false
		ready = append(ready, toSend{s: s, u: n.url})
	}
	n.mu.Unlock()

	for _, item := range ready {
		n.logger.Info("batch summary", "camera", item.s.Camera, "files", item.s.Files, "bytes", item.s.Bytes, "complete", item.s.Complete, "message", item.s.Message)
		if n.onFlush != nil {
			n.onFlush(item.s)
		}
		if item.u != "" {
			go n.post(item.u, item.s)
		}
	}
}

func (n *Notifier) post(u string, s Summary) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader([]byte(s.Message)))
	if err != nil {
		n.logger.Warn("building ntfy request failed", "error", err)
		return
	}
	req.Header.Set("Title", s.Title)
	req.Header.Set("Tags", "camera")
	if n.token != "" {
		req.Header.Set("Authorization", "Bearer "+n.token)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		n.logger.Warn("posting batch notification failed", "camera", s.Camera, "error", err)
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		n.logger.Warn("ntfy endpoint returned non-2xx status", "camera", s.Camera, "status", resp.StatusCode)
	}
}

// Run runs the debounce loop until ctx is canceled.
func (n *Notifier) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			n.flushReady(time.Now(), true)
			return
		case now := <-t.C:
			n.flushReady(now, false)
		}
	}
}

func makeSummary(cam string, b *camBatch) Summary {
	complete := b.pending == 0
	title := fmt.Sprintf("ptpdrop: %s upload complete", cam)
	msg := fmt.Sprintf("%s: %d %s (%.1f MB)", cam, b.files, plural(b.files), float64(b.bytes)/(1024*1024))
	if b.files == 1 {
		msg = fmt.Sprintf("%s: 1 file (%.2f MB)", cam, float64(b.bytes)/(1024*1024))
	}
	if complete {
		msg += " uploaded — safe to turn off"
	} else {
		title = fmt.Sprintf("ptpdrop: %s upload incomplete", cam)
		msg = fmt.Sprintf("%s: %d files uploaded, %d still on card — will resume when camera reconnects", cam, b.files, b.pending)
	}
	if complete && len(b.extCount) > 0 {
		msg += " (" + extBreakdown(b.extCount) + ")"
	}
	return Summary{
		Camera:   cam,
		Files:    b.files,
		Bytes:    b.bytes,
		Title:    title,
		Message:  msg,
		Complete: complete,
		At:       time.Now(),
	}
}

func fileExt(name string) string {
	idx := strings.LastIndexByte(name, '.')
	if idx < 0 || idx == len(name)-1 {
		return ""
	}
	return name[idx:]
}

func plural(n int) string {
	if n == 1 {
		return "file"
	}
	return "files"
}

func extBreakdown(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d %s", m[k], k))
	}
	return strings.Join(parts, ", ")
}
