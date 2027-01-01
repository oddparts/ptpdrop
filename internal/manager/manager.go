package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"sync"
	"syscall"
	"time"

	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/dirmirror"
	"oddparts.dev/ptpdrop/internal/metrics"
	"oddparts.dev/ptpdrop/internal/notify"
	"oddparts.dev/ptpdrop/internal/store"
	"oddparts.dev/ptpdrop/internal/transfer"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Manager coordinates per-camera daemon workers and exposes status and actions to web/CLI.
type Manager struct {
	cfg          *config.Config
	st           *store.Store
	logger       *slog.Logger
	m            *metrics.Metrics
	notifier     *notify.Notifier
	version      string
	startedAt    time.Time
	mountRefRoot string

	mu      sync.Mutex
	runners map[string]*runner
}

// NewManager wires dependencies and creates runners (workers start only via Run).
func NewManager(cfg *config.Config, st *store.Store, m *metrics.Metrics, version string, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	mgr := &Manager{
		cfg:          cfg,
		st:           st,
		logger:       logger,
		m:            m,
		version:      version,
		startedAt:    time.Now(),
		mountRefRoot: "/",
		runners:      map[string]*runner{},
	}
	mgr.notifier = notify.New(cfg.Notify.NtfyURL, cfg.Notify.QuietPeriod, getenvNtfyToken(), logger, func(s notify.Summary) {
		mgr.recordBatchSummary(s)
	})
	for i := range cfg.Cameras {
		r := newRunner(mgr, &cfg.Cameras[i])
		mgr.runners[r.cam.Name] = r
		mgr.m.CameraUp.WithLabelValues(r.cam.Name).Set(0)
		mgr.m.ActiveDone.WithLabelValues(r.cam.Name).Set(0)
		mgr.m.ActiveTotal.WithLabelValues(r.cam.Name).Set(0)
		mgr.m.SetState(r.cam.Name, StateOffline)
	}
	return mgr
}

var getenvNtfyToken = func() string { return os.Getenv("PTPDROP_NTFY_TOKEN") }

// Notifier returns the shared batch notifier (for starting its loop).
func (m *Manager) Notifier() *notify.Notifier {
	return m.notifier
}

func (m *Manager) recordBatchSummary(s notify.Summary) {
	m.mu.Lock()
	r, ok := m.runners[s.Camera]
	m.mu.Unlock()
	if !ok {
		return
	}
	r.mu.Lock()
	r.lastBatch = s.Message
	r.mu.Unlock()
	_ = m.st.TouchCameraState(context.Background(), store.CameraState{
		CameraName:    s.Camera,
		LastBatchJSON: encodeMessageJSON(s.Message),
	})
}

// Run starts background per-camera workers plus notifier and blocks until ctx is canceled.
func (m *Manager) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); m.notifier.Run(ctx) }()

	m.mu.Lock()
	list := make([]*runner, 0, len(m.runners))
	for _, r := range m.runners {
		list = append(list, r)
	}
	m.mu.Unlock()

	for _, r := range list {
		wg.Add(1)
		go func(r *runner) {
			defer wg.Done()
			m.runDaemonWorker(ctx, r)
		}(r)
	}
	wg.Wait()
	return nil
}

func (m *Manager) runDaemonWorker(ctx context.Context, r *runner) {
	// Acquire per-camera flock (retry politely if a standalone pull currently holds it).
	var lockF *os.File
	for ctx.Err() == nil {
		f, err := AcquireCameraLock(m.cfg.StateDir, r.cam.Name, false)
		if err == nil {
			lockF = f
			break
		}
		r.setState(StateOffline, "camera busy in another ptpdrop process — waiting for lock", err.Error())
		if !sleepInterruptible(ctx, r.scanCh, 5*time.Second) {
			return
		}
	}
	if lockF != nil {
		defer func() {
			_ = syscall.Flock(int(lockF.Fd()), syscall.LOCK_UN)
			_ = lockF.Close()
		}()
	}

	mirror, err := dirmirror.New(r.cam.Dir, r.cam.Name, m.st, m.logger)
	if err == nil {
		r.mu.Lock()
		r.mirror = mirror
		r.mu.Unlock()
		mirror.Start(ctx)
		defer func() { _ = mirror.Close() }()
	}

	if r.cam.Advertise {
		closer, aerr := canon.Advertise(ctx, canon.AdvertiseConfig{
			FriendlyName: "ptpdrop-" + r.cam.Name,
			ModelName:    "ptpdrop",
		})
		if aerr != nil {
			r.mgr.logger.Warn("UPnP host advertisement unavailable", "camera", r.cam.Name, "error", aerr)
		} else if closer != nil {
			defer func() { _ = closer.Close() }()
		}
	}

	defer r.closeSession()
	connBackoff := 3 * time.Second

	for ctx.Err() == nil {
		if err := transfer.CheckMount(r.cam.Dir, m.mountRefRoot); err != nil {
			r.closeSession()
			r.setState(StateStorageMissing, "destination storage directory is unavailable or not mounted", err.Error())
			if !sleepInterruptible(ctx, r.scanCh, 5*time.Second) {
				return
			}
			continue
		}

		if err := r.connect(ctx); err != nil {
			r.closeSession()
			st, wait, plain := classifyConnectError(err, connBackoff)
			r.setState(st, plain, err.Error())
			r.mgr.logger.Debug("camera connect failed", "camera", r.cam.Name, "state", st, "retry_in", wait, "error", err)
			if !sleepInterruptible(ctx, r.scanCh, wait) {
				return
			}
			if st != StatePairingRequired {
				connBackoff = nextBackoff(connBackoff, 30*time.Second)
			}
			continue
		}
		r.mgr.logger.Info("camera connected", "camera", r.cam.Name, "model", r.getModel(), "serial", r.getSerial())
		connBackoff = 3 * time.Second
		madeProgress := false
	sessionLoop:
		for ctx.Err() == nil {
			for _, req := range r.popManual() {
				reqCopy := req
				n, err := r.runPlanned(ctx, &reqCopy)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					break sessionLoop
				}
				madeProgress = madeProgress || n > 0
			}
			if ctx.Err() != nil {
				return
			}

			if !r.isPaused() {
				n, err := r.planAndRunAuto(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					if errors.Is(err, ErrModeUnsupported) {
						r.closeSession()
						if !sleepInterruptible(ctx, r.scanCh, 60*time.Second) {
							return
						}
						break sessionLoop
					}
					madeProgress = madeProgress || n > 0
					break sessionLoop
				}
				madeProgress = madeProgress || n > 0
			} else {
				r.setState(StatePaused, "", "")
			}

			if r.hasManual() {
				continue
			}
			if !r.isPaused() {
				r.setState(StateIdle, "", "")
			} else {
				r.setState(StatePaused, "", "")
			}
			reason := r.idleWait(ctx, r.cam.EffectivePollInterval())
			switch reason {
			case "ctx":
				return
			case "event", "scan", "poll", "manual":
				// Re-enumerate with cache reuse and download new items.
			default:
				break sessionLoop
			}
		}

		r.closeSession()
		if ctx.Err() != nil {
			return
		}
		if !madeProgress {
			connBackoff = nextBackoff(connBackoff, 30*time.Second)
		} else {
			connBackoff = 3 * time.Second
		}
		wait := connBackoff
		r.mgr.logger.Debug("session ended; backing off", "camera", r.cam.Name, "retry_in", wait)
		if !sleepInterruptible(ctx, r.scanCh, wait) {
			return
		}
	}
}

func (r *runner) idleWait(ctx context.Context, d time.Duration) string {
	t := time.NewTimer(d)
	defer t.Stop()
	var evCh <-chan ptpip.Event
	if r.conn != nil {
		evCh = r.conn.Events()
	}
	for {
		select {
		case <-ctx.Done():
			return "ctx"
		case <-t.C:
			return "poll"
		case <-r.scanCh:
			if r.hasManual() {
				return "manual"
			}
			return "scan"
		case ev, ok := <-evCh:
			if !ok {
				return "disconnect"
			}
			_ = ev
			return "event"
		}
	}
}

func sleepInterruptible(ctx context.Context, kick <-chan struct{}, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-kick:
		return true
	case <-t.C:
		return true
	}
}

func nextBackoff(cur, maxDur time.Duration) time.Duration {
	next := cur * 2
	if next > maxDur {
		next = maxDur
	}
	jitter := 0.8 + 0.4*rand.Float64()
	return time.Duration(float64(next) * jitter)
}

func classifyConnectError(err error, baseWait time.Duration) (state string, wait time.Duration, plain string) {
	var ife *ptpip.InitFailError
	if errors.As(err, &ife) {
		if ife.IsRejected() {
			return StatePairingRequired, pairingSlowRetry, "pairing needed on camera — create or select our Wi-Fi profile on the camera, then press Scan now"
		}
		if ife.IsBusy() {
			return StateOffline, maxDuration(5*time.Second, baseWait), "camera Wi-Fi is busy with another connection"
		}
	}
	if ptpip.IsResponseCode(err, ptp.RespDeviceBusy) {
		return StateOffline, maxDuration(5*time.Second, baseWait), "camera is busy — retrying"
	}
	return StateOffline, baseWait, "camera not reachable on Wi-Fi — will retry automatically"
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

// ScanNow triggers an immediate reconnect/rescan for one camera (or all if name == "").
func (m *Manager) ScanNow(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if name == "" {
		for _, r := range m.runners {
			r.kickScan()
		}
		return true
	}
	r, ok := m.runners[name]
	if ok {
		r.kickScan()
	}
	return ok
}

// SetPaused sets or clears runtime pause on a camera.
func (m *Manager) SetPaused(name string, paused bool) bool {
	m.mu.Lock()
	r, ok := m.runners[name]
	m.mu.Unlock()
	if !ok {
		return false
	}
	r.setPaused(paused)
	return true
}

// QueueDownload queues explicit download work for a camera.
func (m *Manager) QueueDownload(name string, handles []uint32, allNew, force bool) bool {
	m.mu.Lock()
	r, ok := m.runners[name]
	m.mu.Unlock()
	if !ok {
		return false
	}
	r.queueManual(manualReq{handles: handles, allNew: allNew, force: force})
	return true
}

// Snapshot builds the current status snapshot from runner memory and SQLite history.
func (m *Manager) Snapshot(ctx context.Context) Snapshot {
	snap := Snapshot{
		Version:       m.version,
		UptimeSeconds: int64(time.Since(m.startedAt).Seconds()),
	}
	m.mu.Lock()
	list := make([]*runner, 0, len(m.runners))
	seen := map[string]bool{}
	for _, r := range m.runners {
		list = append(list, r)
		if !seen[r.cam.Dir] {
			seen[r.cam.Dir] = true
		}
	}
	m.mu.Unlock()

	for _, r := range list {
		snap.Cameras = append(snap.Cameras, r.status(ctx))
	}
	var free uint64
	if len(m.cfg.Cameras) > 0 {
		free = freeBytesOn(m.cfg.Cameras[0].Dir)
	}
	snap.StorageFreeBytes = free
	return snap
}

// RunOnce performs one standalone batch pull synchronously (used by `ptpdrop pull`).
// Acquires non-blocking camera lock and returns clear error if daemon owns it.
func (m *Manager) RunOnce(ctx context.Context, camName string, force bool, out io.Writer) (int, error) {
	m.mu.Lock()
	r, ok := m.runners[camName]
	m.mu.Unlock()
	if !ok {
		return 0, fmt.Errorf("unknown camera %q in config", camName)
	}
	f, err := AcquireCameraLock(m.cfg.StateDir, camName, false)
	if err != nil {
		if errors.Is(err, ErrLockHeld) {
			return 0, fmt.Errorf("camera %s is managed by the running daemon — trigger a download from the dashboard instead", camName)
		}
		return 0, err
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}()

	if err := transfer.CheckMount(r.cam.Dir, m.mountRefRoot); err != nil {
		return 0, err
	}
	entries, err := dirmirror.ScanDir(r.cam.Dir)
	if err != nil {
		return 0, fmt.Errorf("initial scan of dir failed: %w", err)
	}
	if err := m.st.ReplaceDirFiles(ctx, r.cam.Name, entries); err != nil {
		return 0, err
	}

	defer r.closeSession()
	// Connect (with short retries until ctx deadline if camera Wi-Fi not up yet).
	for {
		err = r.connect(ctx)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return 0, fmt.Errorf("timed out connecting to camera %s: %w", camName, ctx.Err())
		}
		_, wait, plain := classifyConnectError(err, 3*time.Second)
		if plain != "" {
			_, _ = fmt.Fprintf(out, "%s (%s) — retrying...\n", plain, err.Error())
		}
		t := time.NewTimer(min(wait, 3*time.Second))
		select {
		case <-ctx.Done():
			t.Stop()
			return 0, ctx.Err()
		case <-t.C:
		}
	}
	_, _ = fmt.Fprintf(out, "Connected to %s (%s, serial %s)\n", r.getModel(), camName, r.getSerial())
	n, err := r.runPlanned(ctx, &manualReq{allNew: true, force: force})
	if err != nil {
		return n, err
	}
	_, _ = fmt.Fprintf(out, "Done: %d file(s) downloaded for %s.\n", n, camName)
	return n, nil
}

// SetMountRefRoot overrides mount reference path for mount guard (used in tests with temp dirs on root overlay).
func (m *Manager) SetMountRefRoot(path string) {
	m.mountRefRoot = path
}

func encodeMessageJSON(msg string) string {
	b, err := json.Marshal(map[string]string{"message": msg})
	if err != nil {
		return "{}"
	}
	return string(b)
}
