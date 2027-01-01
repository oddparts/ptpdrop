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
	files     int
	bytes     int64
	extCount  map[string]int
	lastFile  time.Time
	firstFile time.Time
	pending   int
	dirty     bool
}

// Notifier accumulates file completions per camera and flushes debounced summaries.
// At most one background HTTP POST runs at a time and at most one unsent summary is queued per camera.
type Notifier struct {
	url     string
	quiet   time.Duration
	token   string
	logger  *slog.Logger
	client  *http.Client
	onFlush func(Summary)

	startOnce sync.Once
	stopOnce  sync.Once
	wake      chan struct{}
	quit      chan struct{}
	done      chan struct{}

	mu     sync.Mutex
	batch  map[string]*camBatch
	queued map[string]Summary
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
		wake:    make(chan struct{}, 1),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
		batch:   map[string]*camBatch{},
		queued:  map[string]Summary{},
	}
}

func (n *Notifier) ensureSender() {
	n.startOnce.Do(func() { go n.senderLoop() })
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
	if !b.dirty {
		b.firstFile = time.Now()
	}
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

// FlushCamera immediately flushes any pending batch summary for one camera (used on session close).
func (n *Notifier) FlushCamera(cam string) {
	s, ok := n.collectOne(cam, true)
	if ok {
		n.deliver([]Summary{s})
	}
}

func (n *Notifier) collectOne(cam string, force bool) (Summary, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	b, exists := n.batch[cam]
	if !exists {
		return Summary{}, false
	}
	s, ok := takeBatch(cam, b, time.Now(), force, n.quiet)
	return s, ok
}

func takeBatch(cam string, b *camBatch, now time.Time, force bool, quiet time.Duration) (Summary, bool) {
	if !b.dirty || b.files == 0 {
		return Summary{}, false
	}
	// Hold active batches across slow files; the ten-minute cap bounds delay under continuous traffic.
	if !force && now.Sub(b.firstFile) < 10*time.Minute && (b.pending > 0 || now.Sub(b.lastFile) < quiet) {
		return Summary{}, false
	}
	s := makeSummary(cam, b)
	b.files = 0
	b.bytes = 0
	b.extCount = map[string]int{}
	b.dirty = false
	return s, true
}

func (n *Notifier) flushReady(now time.Time, force bool) {
	var ready []Summary
	n.mu.Lock()
	for cam, b := range n.batch {
		if s, ok := takeBatch(cam, b, now, force, n.quiet); ok {
			ready = append(ready, s)
		}
	}
	n.mu.Unlock()
	n.deliver(ready)
}

func (n *Notifier) deliver(items []Summary) {
	if len(items) == 0 {
		return
	}
	for _, s := range items {
		n.logger.Info("batch summary", "camera", s.Camera, "files", s.Files, "bytes", s.Bytes, "complete", s.Complete, "message", s.Message)
		if n.onFlush != nil {
			n.onFlush(s)
		}
	}
	if n.url == "" {
		return
	}
	n.ensureSender()
	n.mu.Lock()
	for _, s := range items {
		// At most one queued unsent summary per camera; keep the newest.
		n.queued[s.Camera] = s
	}
	n.mu.Unlock()
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

func (n *Notifier) senderLoop() {
	defer close(n.done)
	for {
		n.mu.Lock()
		var next *Summary
		for _, s := range n.queued {
			sc := s
			next = &sc
			delete(n.queued, s.Camera)
			break
		}
		n.mu.Unlock()
		if next == nil {
			select {
			case <-n.wake:
				continue
			case <-n.quit:
				return
			}
		}
		n.post(*next)
	}
}

func (n *Notifier) post(s Summary) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader([]byte(s.Message)))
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

// Run runs the debounce loop until ctx is canceled, then flushes and gives queued posts a brief grace period.
func (n *Notifier) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			n.flushReady(time.Now(), true)
			n.stopOnce.Do(func() { close(n.quit) })
			select {
			case <-n.done:
			case <-time.After(3 * time.Second):
			}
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
		msg = fmt.Sprintf("%s: %d %s uploaded, %d still on card — will resume when camera reconnects", cam, b.files, plural(b.files), b.pending)
	}
	if len(b.extCount) > 0 {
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
