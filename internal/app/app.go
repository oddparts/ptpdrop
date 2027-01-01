// Package app contains command implementations separated from CLI flag parsing.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/lmittmann/tint"
	"golang.org/x/sync/errgroup"
	"oddparts.dev/ptpdrop/internal/catalog"
	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/layout"
	"oddparts.dev/ptpdrop/internal/manager"
	"oddparts.dev/ptpdrop/internal/metrics"
	"oddparts.dev/ptpdrop/internal/plan"
	"oddparts.dev/ptpdrop/internal/store"
	"oddparts.dev/ptpdrop/internal/web"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Version is injected at build time via ldflags.
var Version = "dev"

func openStore(ctx context.Context, cfg *config.Config) (*store.Store, error) {
	return store.Open(ctx, filepath.Join(cfg.StateDir, "ptpdrop.db"))
}

func newLogger(level, format string, w io.Writer) (*slog.Logger, error) {
	var lv slog.Level
	if level == "" {
		level = "info"
	}
	if err := lv.UnmarshalText([]byte(strings.ToLower(level))); err != nil {
		return nil, fmt.Errorf("invalid log-level %q (use debug, info, warn, error): %w", level, err)
	}
	switch strings.ToLower(format) {
	case "", "text":
		return slog.New(tint.NewTextHandler(w, &tint.Options{Level: lv, TimeFormat: "15:04:05"})), nil
	case "json":
		return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lv})), nil
	default:
		return nil, fmt.Errorf("invalid log-format %q (use text or json)", format)
	}
}

// CheckConfigOptions configures CheckConfig.
type CheckConfigOptions struct {
	ConfigPath string
}

// CheckConfig validates TOML and layout templates purely offline (zero network calls).
func CheckConfig(opts CheckConfigOptions, out io.Writer) error {
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "configuration OK (%d camera(s), state_dir=%s, listen=%s)\n", len(cfg.Cameras), cfg.StateDir, cfg.Web.Listen)
	samples := layout.Samples()
	for _, cam := range cfg.Cameras {
		exPath := ""
		for _, s := range samples {
			if p, perr := cam.Templates.RenderPath(s); perr == nil {
				exPath = filepath.Join(cam.Dir, filepath.FromSlash(p))
				break
			}
		}
		_, _ = fmt.Fprintf(out, "  - %s: ip=%s dir=%s mode=%s layout=%s example=%s\n",
			cam.Name, cam.IP, cam.Dir, cam.Mode, cam.Layout, exPath)
	}
	return nil
}

// RunOptions configures Run (the permanent daemon).
type RunOptions struct {
	ConfigPath string
	LogLevel   string
	LogFormat  string
}

// Run starts the permanent daemon in foreground until ctx is canceled.
func Run(ctx context.Context, opts RunOptions, errOut io.Writer) error {
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return err
	}
	logger, err := newLogger(opts.LogLevel, opts.LogFormat, errOut)
	if err != nil {
		return err
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	m := metrics.New()
	mgr := manager.NewManager(cfg, st, m, Version, logger)
	wsrv := web.New(cfg, mgr, st, m, logger)
	hs := wsrv.HTTPServer()

	logger.Info("ptpdrop starting", "version", Version, "listen", cfg.Web.Listen, "cameras", len(cfg.Cameras))

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return mgr.Run(gctx)
	})
	g.Go(func() error {
		<-gctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
		return nil
	})
	g.Go(func() error {
		err := hs.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	})
	err = g.Wait()
	if ctx.Err() != nil {
		logger.Info("ptpdrop stopped cleanly")
		return nil
	}
	return err
}

// PullOptions configures one-shot Pull.
type PullOptions struct {
	ConfigPath string
	Camera     string
	All        bool
	Force      bool
	JSON       bool
	Timeout    time.Duration
}

type pullCameraSummary struct {
	Camera          string `json:"camera"`
	FilesDownloaded int    `json:"files_downloaded"`
	BytesDownloaded int64  `json:"bytes_downloaded"`
	Complete        bool   `json:"complete"`
	Error           string `json:"error,omitempty"`
}

type pullSummary struct {
	Cameras         []pullCameraSummary `json:"cameras"`
	FilesDownloaded int                 `json:"files_downloaded"`
	BytesDownloaded int64               `json:"bytes_downloaded"`
	Complete        bool                `json:"complete"`
}

// Pull runs a one-shot batch download synchronously for one or all cameras.
func Pull(ctx context.Context, opts PullOptions, out, errOut io.Writer) error {
	if opts.All == (opts.Camera != "") {
		return errors.New("specify either --camera NAME or --all (exactly one)")
	}
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	mgr := manager.NewManager(cfg, st, metrics.New(), Version, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var targets []string
	if opts.All {
		for _, c := range cfg.Cameras {
			targets = append(targets, c.Name)
		}
	} else {
		if cfg.CameraByName(opts.Camera) == nil {
			return fmt.Errorf("unknown camera %q in config", opts.Camera)
		}
		targets = []string{opts.Camera}
	}

	var errs []error
	summary := pullSummary{Cameras: []pullCameraSummary{}, Complete: true}
	for _, name := range targets {
		progressOut := out
		if opts.JSON {
			progressOut = errOut
		}
		n, runErr := mgr.RunOnce(ctx, name, opts.Force, progressOut)
		if opts.JSON {
			entry := pullCameraSummary{Camera: name, FilesDownloaded: n, Complete: runErr == nil}
			for _, status := range mgr.Snapshot(ctx).Cameras {
				if status.Name == name {
					entry.BytesDownloaded = status.SessionBytes
					break
				}
			}
			if runErr != nil {
				entry.Error = runErr.Error()
				summary.Complete = false
			}
			summary.Cameras = append(summary.Cameras, entry)
			summary.FilesDownloaded += n
			summary.BytesDownloaded += entry.BytesDownloaded
		}
		if runErr != nil {
			_, _ = fmt.Fprintf(errOut, "pull %s failed: %v\n", name, runErr)
			errs = append(errs, fmt.Errorf("%s: %w", name, runErr))
		}
	}
	if opts.JSON {
		if err := json.NewEncoder(out).Encode(summary); err != nil {
			return fmt.Errorf("write pull JSON: %w", err)
		}
	}
	return errors.Join(errs...)
}

// PreviewOptions configures template and transfer plan simulation.
type PreviewOptions struct {
	ConfigPath string
	Camera     string
	Preset     string
	DirTmpl    string
	NameTmpl   string
	Sample     bool
	Live       bool
	Limit      int
	JSON       bool
}

// Preview runs pure simulation and prints table or JSON without side effects.
func Preview(ctx context.Context, opts PreviewOptions, out io.Writer) error {
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 25
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	var cams []*config.Camera
	if opts.Camera != "" {
		c := cfg.CameraByName(opts.Camera)
		if c == nil {
			return fmt.Errorf("unknown camera %q in config", opts.Camera)
		}
		cams = []*config.Camera{c}
	} else {
		for i := range cfg.Cameras {
			cams = append(cams, &cfg.Cameras[i])
		}
	}

	type camOut struct {
		Camera string      `json:"camera"`
		Source string      `json:"source"`
		Counts plan.Counts `json:"counts"`
		Items  []plan.Item `json:"items"`
	}
	allOut := []camOut{}

	for _, camPtr := range cams {
		cam := *camPtr
		cands, source, serial, err := gatherPreviewCandidates(ctx, st, &cam, cfg.StateDir, opts)
		if err != nil {
			return err
		}
		if opts.Preset != "" {
			cam.Layout = opts.Preset
			cam.DirTemplate = ""
		}
		if opts.DirTmpl != "" {
			cam.DirTemplate = opts.DirTmpl
		}
		if opts.NameTmpl != "" {
			cam.FilenameTemplate = opts.NameTmpl
		}
		tmpl, err := layout.Compile(cam.Layout, cam.DirTemplate, cam.FilenameTemplate)
		if err != nil {
			return fmt.Errorf("camera %s layout: %w", cam.Name, err)
		}
		cam.Templates = tmpl
		if cam.Mode == config.ModeManual {
			cam.Mode = config.ModeAll
		}
		snap, err := st.LoadDedupSnapshot(ctx, cam.Name)
		if err != nil {
			return err
		}
		occupied, err := st.LoadDirOccupied(ctx, cam.Name)
		if err != nil {
			return err
		}
		items, counts := plan.Run(cands, plan.Input{
			Camera:       cam,
			Dedup:        snap,
			CameraModel:  "",
			Serial:       serial,
			OccupiedRel:  occupied,
			FallbackTime: time.Now(),
		})
		shown := items
		if len(shown) > limit {
			shown = shown[:limit]
		}
		if shown == nil {
			shown = []plan.Item{}
		}
		allOut = append(allOut, camOut{Camera: cam.Name, Source: source, Counts: counts, Items: shown})
	}

	if opts.JSON {
		return json.NewEncoder(out).Encode(map[string]any{"cameras": allOut})
	}
	for _, co := range allOut {
		_, _ = fmt.Fprintf(out, "== %s (source: %s) ==\n", co.Camera, co.Source)
		_, _ = fmt.Fprintf(out, "download: %d (renamed: %d) | already in folder: %d | uploaded before: %d | filtered: %d | errors: %d\n\n",
			co.Counts.Download, co.Counts.Renamed, co.Counts.OnDisk, co.Counts.Uploaded, co.Counts.Filtered, co.Counts.Errors)
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "CAMERA FILE\tCAPTURE\tTARGET PATH\tACTION\tREASON")
		for _, it := range co.Items {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.SourceFilename, it.Capture, it.TargetRel, string(it.Action), it.Reason)
		}
		_ = tw.Flush()
		_, _ = fmt.Fprintln(out)
	}
	return nil
}

func gatherPreviewCandidates(ctx context.Context, st *store.Store, cam *config.Camera, stateDir string, opts PreviewOptions) ([]plan.Candidate, string, string, error) {
	if opts.Sample {
		return plan.SampleCandidates(), "sample", "", nil
	}
	if opts.Live {
		objects, serial, err := liveReadObjects(ctx, st, cam, stateDir, nil)
		if err != nil {
			return nil, "", "", err
		}
		return plan.CandidatesFromObjects(objects), "live", serial, nil
	}
	objects, err := st.CachedObjectsForCamera(ctx, cam.Name)
	if err != nil {
		return nil, "", "", err
	}
	if len(objects) > 0 {
		return plan.CandidatesFromObjects(objects), "card cache", "", nil
	}
	return plan.SampleCandidates(), "sample", "", nil
}

func liveReadObjects(ctx context.Context, st *store.Store, cam *config.Camera, stateDir string, progressW io.Writer) (map[uint32]ptp.ObjectInfo, string, error) {
	f, err := manager.AcquireCameraLock(stateDir, cam.Name, false)
	if err != nil {
		if errors.Is(err, manager.ErrLockHeld) {
			return nil, "", fmt.Errorf("camera %s is managed by running ptpdrop run — use cached mode instead", cam.Name)
		}
		return nil, "", err
	}
	defer func() { _ = f.Close() }()

	conn, err := ptpip.Dial(ctx, cam.Addr(),
		ptpip.WithGUID(cam.GUID),
		ptpip.WithFriendlyName(canon.DefaultFriendlyName),
		ptpip.WithIOTimeout(15*time.Second),
	)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = conn.Close() }()
	cli := ptp.NewClient(conn)

	dctx, dcancel := context.WithTimeout(ctx, 20*time.Second)
	dev, err := cli.GetDeviceInfo(dctx)
	dcancel()
	if err != nil {
		return nil, "", err
	}
	openCtx, openCancel := context.WithTimeout(ctx, 20*time.Second)
	err = canon.OpenSession(openCtx, cli, canon.SessionOpts{SessionID: conn.SessionID(), RemoteMode: cam.RemoteMode, EventMode: cam.EventMode})
	openCancel()
	if err != nil {
		return nil, "", err
	}
	defer func() {
		cctx, cc := context.WithTimeout(context.Background(), 3*time.Second)
		_ = cli.CloseSession(cctx)
		cc()
	}()

	var progressed bool
	progress := func(done, total int) {
		if progressW == nil {
			return
		}
		progressed = true
		_, _ = fmt.Fprintf(progressW, "\rEnumerating card metadata: %d/%d files (press Ctrl-C to cancel)   ", done, total)
	}
	objects, stats, err := catalog.Enumerate(ctx, cli, st, catalog.Options{
		StorageID:  0,
		Serial:     dev.SerialNumber,
		DeviceInfo: dev,
		Progress:   progress,
	})
	if progressed {
		_, _ = fmt.Fprintln(progressW)
	}
	if err != nil {
		return nil, dev.SerialNumber, err
	}
	return objects, stats.Serial, nil
}

// ListOptions configures read-only camera listing.
type ListOptions struct {
	ConfigPath string
	Camera     string
	Pending    bool
	Cached     bool
	JSON       bool
	ErrOut     io.Writer
}

// List lists camera media files and their dedup status without writing ledger or files.
func List(ctx context.Context, opts ListOptions, out io.Writer) error {
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(opts.Camera) == "" {
		return errors.New("--camera NAME is required")
	}
	cam := cfg.CameraByName(opts.Camera)
	if cam == nil {
		return fmt.Errorf("unknown camera %q in config", opts.Camera)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	var objects map[uint32]ptp.ObjectInfo
	serial := ""
	if opts.Cached {
		objects, err = st.CachedObjectsForCamera(ctx, cam.Name)
		if err != nil {
			return err
		}
	} else {
		objects, serial, err = liveReadObjects(ctx, st, cam, cfg.StateDir, opts.ErrOut)
		if err != nil {
			return err
		}
	}

	extSet := map[string]bool{}
	for _, e := range cam.Extensions {
		extSet[strings.ToUpper(e)] = true
	}
	cands := []plan.Candidate{}
	for _, c := range plan.CandidatesFromObjects(objects) {
		if !extSet[strings.ToUpper(filepath.Ext(c.Info.Filename))] {
			continue
		}
		cands = append(cands, c)
	}

	snap, err := st.LoadDedupSnapshot(ctx, cam.Name)
	if err != nil {
		return err
	}
	occupied, err := st.LoadDirOccupied(ctx, cam.Name)
	if err != nil {
		return err
	}
	planCam := *cam
	planCam.Mode = config.ModeAll
	items, _ := plan.Run(cands, plan.Input{
		Camera: planCam, Dedup: snap, Serial: serial, OccupiedRel: occupied, FallbackTime: time.Now(),
	})

	type row struct {
		Filename string `json:"filename"`
		Size     uint64 `json:"size"`
		Capture  string `json:"capture_time"`
		Status   string `json:"status"`
	}
	rows := []row{}
	for _, it := range items {
		var status string
		switch it.Action {
		case plan.ActionDownload:
			status = "new"
		case plan.ActionSkipUpload:
			status = "uploaded by ptpdrop"
		case plan.ActionSkipOnDisk:
			status = "already in folder"
		default:
			continue
		}
		if opts.Pending && status != "new" {
			continue
		}
		rows = append(rows, row{Filename: it.SourceFilename, Size: it.Size, Capture: it.Capture, Status: status})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Filename < rows[j].Filename })

	if opts.JSON {
		return json.NewEncoder(out).Encode(map[string]any{"camera": cam.Name, "items": rows})
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "FILENAME\tSIZE (BYTES)\tCAPTURE\tSTATUS")
	for _, r := range rows {
		_, _ = fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", r.Filename, r.Size, r.Capture, r.Status)
	}
	return tw.Flush()
}

// Healthcheck GETs the health endpoint and returns error on non-200.
func Healthcheck(ctx context.Context, url string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health endpoint returned status %d", resp.StatusCode)
	}
	return nil
}
