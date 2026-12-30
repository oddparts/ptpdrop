package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/dirmirror"
	"oddparts.dev/ptpdrop/internal/plan"
	"oddparts.dev/ptpdrop/internal/store"
	"oddparts.dev/ptpdrop/internal/transfer"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

const (
	pollInterval     = 4 * time.Second
	ioTimeout        = 15 * time.Second
	pairingSlowRetry = 5 * time.Minute
)

// ErrModeUnsupported signals camera selection list unsupported by model.
var ErrModeUnsupported = errors.New("camera selection list mode unsupported by camera")

type manualReq struct {
	handles []uint32
	allNew  bool
	force   bool
}

type runner struct {
	mgr *Manager
	cam *config.Camera

	mu              sync.Mutex
	model           string
	serial          string
	state           string
	lastError       string
	lastErrorDetail string
	lastSeen        time.Time
	hasLastSeen     bool
	sessionFiles    int64
	sessionBytes    int64
	lifetimeFiles   int64
	lifetimeBytes   int64
	pendingCount    int
	activeFile      *ActiveFileInfo
	lastBatch       string
	paused          bool
	progLastBytes   uint64
	progLastTime    time.Time
	manualReqs      []manualReq

	scanCh chan struct{}
	mirror *dirmirror.Mirror

	// Used only by owning goroutine (never touched by HTTP handler goroutines).
	conn      *ptpip.Conn
	client    *ptp.Client
	storageID uint32
}

func newRunner(m *Manager, cam *config.Camera) *runner {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lf, lb, err := m.st.Totals(ctx, cam.Name)
	if err != nil {
		lf, lb = 0, 0
	}
	return &runner{
		mgr:           m,
		cam:           cam,
		model:         "",
		state:         StateOffline,
		lifetimeFiles: lf,
		lifetimeBytes: lb,
		scanCh:        make(chan struct{}, 1),
	}
}

func (r *runner) kickScan() {
	select {
	case r.scanCh <- struct{}{}:
	default:
	}
	r.mu.Lock()
	mir := r.mirror
	r.mu.Unlock()
	if mir != nil {
		mir.RequestRescan()
	}
}

func (r *runner) setState(st, plainErr, detail string) {
	r.mu.Lock()
	r.state = st
	r.lastError = plainErr
	r.lastErrorDetail = detail
	r.mu.Unlock()

	switch st {
	case StateIdle, StateDownloading, StateEnumerating:
		r.mgr.m.CameraUp.WithLabelValues(r.cam.Name).Set(1)
	default:
		r.mgr.m.CameraUp.WithLabelValues(r.cam.Name).Set(0)
	}
	r.mgr.m.SetState(r.cam.Name, st)
}

func (r *runner) setProgressState(st string) {
	r.mu.Lock()
	r.state = st
	r.mu.Unlock()
	r.mgr.m.SetState(r.cam.Name, st)
}

func (r *runner) isPaused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused
}

func (r *runner) setPaused(p bool) {
	r.mu.Lock()
	r.paused = p
	r.mu.Unlock()
	if p {
		r.setState(StatePaused, "", "")
	}
	r.kickScan()
}

func (r *runner) queueManual(req manualReq) {
	r.mu.Lock()
	r.manualReqs = append(r.manualReqs, req)
	r.mu.Unlock()
	r.kickScan()
}

func (r *runner) popManual() []manualReq {
	r.mu.Lock()
	defer r.mu.Unlock()
	reqs := r.manualReqs
	r.manualReqs = nil
	return reqs
}

func (r *runner) hasManual() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.manualReqs) > 0
}

func (r *runner) getSerialAndModel() (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.model, r.serial
}

func (r *runner) connect(ctx context.Context) error {
	r.setState(StateConnecting, "", "")
	ip := r.cam.IP
	if ip == "auto" {
		found, err := canon.Discover(ctx, canon.DiscoverConfig{Timeout: 2 * time.Second})
		if err != nil || len(found) == 0 {
			return fmt.Errorf("no Canon camera discovered via SSDP: %w", err)
		}
		ip = found[0].IP
	}
	addr := net.JoinHostPort(ip, strconv.Itoa(ptpip.DefaultPort))
	conn, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(r.cam.GUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName), ptpip.WithLogger(r.mgr.logger), ptpip.WithIOTimeout(ioTimeout))
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = conn.Close()
		}
	}()

	cli := ptp.NewClient(conn)
	openCtx, cancel := context.WithTimeout(ctx, ioTimeout)
	err = canon.OpenSession(openCtx, cli, canon.SessionOpts{
		SessionID:  1,
		RemoteMode: r.cam.RemoteMode,
		EventMode:  r.cam.EventMode,
	})
	cancel()
	if err != nil {
		return err
	}

	dctx, dcancel := context.WithTimeout(ctx, ioTimeout)
	dev, err := cli.GetDeviceInfo(dctx)
	dcancel()
	if err != nil {
		return fmt.Errorf("GetDeviceInfo: %w", err)
	}
	sids, err := func() ([]uint32, error) {
		sctx, scancel := context.WithTimeout(ctx, ioTimeout)
		defer scancel()
		return cli.GetStorageIDs(sctx)
	}()
	if err != nil {
		return fmt.Errorf("GetStorageIDs: %w", err)
	}
	if len(sids) == 0 {
		return errors.New("camera reports zero storage IDs")
	}
	sid := sids[0]
	for _, s := range sids {
		if s&1 != 0 { // MTP storage presence bit (bit 0 set for populated card).
			sid = s
			break
		}
	}

	r.conn = conn
	r.client = cli
	r.storageID = sid
	r.mu.Lock()
	r.model = dev.Model
	r.serial = dev.SerialNumber
	now := time.Now()
	r.lastSeen = now
	r.hasLastSeen = true
	if r.paused {
		r.state = StatePaused
	} else {
		r.state = StateIdle
	}
	r.lastError = ""
	r.lastErrorDetail = ""
	r.mu.Unlock()
	_ = r.mgr.st.TouchCameraState(context.Background(), store.CameraState{
		CameraName:    r.cam.Name,
		CameraSerial:  dev.SerialNumber,
		Model:         dev.Model,
		LastSeenAt:    now,
		HasLastSeen:   true,
		LastBatchJSON: r.lastBatchJSON(),
	})
	keep = true
	return nil
}

func (r *runner) lastBatchJSON() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastBatch == "" {
		return "{}"
	}
	b, _ := json.Marshal(map[string]string{"message": r.lastBatch})
	return string(b)
}

func (r *runner) closeSession() {
	if r.mgr != nil && r.mgr.notifier != nil {
		r.mgr.notifier.FlushCamera(r.cam.Name)
	}
	if r.client != nil {
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = r.client.CloseSession(cctx)
		cancel()
	}
	if r.conn != nil {
		_ = r.conn.Close()
	}
	r.conn = nil
	r.client = nil
}

func (r *runner) enumerate(ctx context.Context) (map[uint32]ptp.ObjectInfo, error) {
	r.setProgressState(StateEnumerating)
	handles, err := r.client.AllObjectHandles(ctx, r.storageID)
	if err != nil {
		return nil, fmt.Errorf("GetObjectHandles: %w", err)
	}
	handleSet := make(map[uint32]bool, len(handles))
	for _, h := range handles {
		handleSet[h] = true
	}

	cache, cerr := r.mgr.st.LoadObjectCache(ctx, r.serial)
	cacheValid := cerr == nil && len(cache) > 0
	freshFolders := map[uint32]ptp.ObjectInfo{}

	if cacheValid {
		for h, c := range cache {
			if c.IsFolder() && !handleSet[h] {
				cacheValid = false
				break
			}
		}
	}
	if cacheValid {
		for h, c := range cache {
			if !c.IsFolder() || !handleSet[h] {
				continue
			}
			info, err := r.client.GetObjectInfo(ctx, h)
			if err != nil {
				cacheValid = false
				break
			}
			if info.Filename != c.Filename || info.Parent != c.Parent || info.CaptureDateRaw != c.CaptureDateRaw {
				cacheValid = false
				break
			}
			freshFolders[h] = *info
		}
	}

	objects := make(map[uint32]ptp.ObjectInfo, len(handles))
	var toFetch []uint32
	if cacheValid {
		for _, h := range handles {
			if f, ok := freshFolders[h]; ok {
				objects[h] = f
			} else if c, ok := cache[h]; ok && !c.IsFolder() {
				objects[h] = c
			} else {
				toFetch = append(toFetch, h)
			}
		}
	} else {
		toFetch = append(toFetch, handles...)
	}

	fetchOne := func(h uint32) error {
		info, err := r.client.GetObjectInfo(ctx, h)
		if err != nil {
			if ptpip.IsResponseCode(err, ptp.RespInvalidObjectHandle) {
				r.mgr.logger.Debug("object handle disappeared during enumeration", "handle", h)
				return nil
			}
			return err
		}
		objects[h] = *info
		return nil
	}
	for _, h := range toFetch {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := fetchOne(h); err != nil {
			return nil, fmt.Errorf("GetObjectInfo for handle %d: %w", h, err)
		}
	}

	// Walk folder children to catch cameras whose root query lists only top-level folders.
	folderQueue := []uint32{}
	visitedFolder := map[uint32]bool{}
	for h, obj := range objects {
		if obj.IsFolder() {
			folderQueue = append(folderQueue, h)
		}
	}
	for len(folderQueue) > 0 {
		fh := folderQueue[0]
		folderQueue = folderQueue[1:]
		if visitedFolder[fh] {
			continue
		}
		visitedFolder[fh] = true
		children, err := r.client.GetObjectHandles(ctx, r.storageID, 0, fh)
		if err != nil {
			return nil, fmt.Errorf("listing folder handle %d: %w", fh, err)
		}
		for _, ch := range children {
			if _, known := objects[ch]; known {
				continue
			}
			if err := fetchOne(ch); err != nil {
				return nil, err
			}
			if obj, ok := objects[ch]; ok && obj.IsFolder() && !visitedFolder[ch] {
				folderQueue = append(folderQueue, ch)
			}
		}
	}

	if err := r.mgr.st.ReplaceObjectCache(ctx, r.serial, objects); err != nil {
		r.mgr.logger.Debug("saving object_cache failed", "error", err)
	}
	return objects, nil
}

func buildCandidates(objects map[uint32]ptp.ObjectInfo, handleFilter map[uint32]bool) []plan.Candidate {
	out := make([]plan.Candidate, 0, len(objects))
	for h, obj := range objects {
		if obj.IsFolder() {
			continue
		}
		if handleFilter != nil && !handleFilter[h] {
			continue
		}
		folderName := "root"
		if p, ok := objects[obj.Parent]; ok && p.IsFolder() {
			folderName = p.Filename
		}
		out = append(out, plan.Candidate{Handle: h, Info: obj, FolderName: folderName})
	}
	return out
}

func (r *runner) waitMirrorInitial(ctx context.Context) {
	r.mu.Lock()
	mir := r.mirror
	r.mu.Unlock()
	if mir == nil {
		return
	}
	select {
	case <-mir.DoneInitial():
	case <-ctx.Done():
	case <-time.After(30 * time.Second):
		r.mgr.logger.Warn("timed out waiting for initial dir scan before download", "camera", r.cam.Name)
	}
}

func (r *runner) planAndRunAuto(ctx context.Context) (int, error) {
	if r.cam.Mode == config.ModeManual {
		r.waitMirrorInitial(ctx)
		objects, err := r.enumerate(ctx)
		if err != nil {
			return 0, err
		}
		cands := buildCandidates(objects, nil)
		camCopy := *r.cam
		camCopy.Mode = config.ModeAll
		snap, serr := r.mgr.st.LoadDedupSnapshot(ctx, r.cam.Name)
		if serr != nil {
			return 0, serr
		}
		occupied, _ := r.mgr.st.LoadDirOccupied(ctx, r.cam.Name)
		model, serial := r.getSerialAndModel()
		_, counts := plan.Run(cands, plan.Input{
			Camera: camCopy, Dedup: snap, OccupiedRel: occupied, FallbackTime: time.Now(),
			CameraModel: model, Serial: serial,
		})
		r.mu.Lock()
		r.pendingCount = counts.Download
		r.mu.Unlock()
		r.mgr.notifier.SetPending(r.cam.Name, 0)
		r.setState(StateIdle, "", "")
		return 0, nil
	}
	return r.runPlanned(ctx, nil)
}

func (r *runner) runPlanned(ctx context.Context, req *manualReq) (int, error) {
	cam := r.cam
	r.waitMirrorInitial(ctx)
	objects, err := r.enumerate(ctx)
	if err != nil {
		return 0, err
	}

	camCfg := *r.cam
	var cands []plan.Candidate
	if camCfg.Mode == config.ModeCameraList {
		tctx, tcancel := context.WithTimeout(ctx, ioTimeout)
		tl, terr := r.client.GetTransferList(tctx)
		tcancel()
		if terr != nil {
			if ptpip.IsResponseCode(terr, ptp.RespOperationNotSupported) {
				r.setState(StateModeUnsupported, "camera does not support its selection list over Wi-Fi", terr.Error())
				return 0, ErrModeUnsupported
			}
			return 0, fmt.Errorf("GetTransferList: %w", terr)
		}
		tlSet := map[uint32]bool{}
		for _, h := range tl {
			tlSet[h] = true
		}
		for _, h := range tl {
			if _, ok := objects[h]; !ok {
				info, gerr := r.client.GetObjectInfo(ctx, h)
				if gerr == nil {
					objects[h] = *info
				}
			}
		}
		cands = buildCandidates(objects, tlSet)
		camCfg.Mode = config.ModeAll
	} else {
		cands = buildCandidates(objects, nil)
	}

	force := false
	if req != nil {
		// Explicit user-triggered batch.
		force = req.force
		camCfg.Mode = config.ModeAll
		if !req.allNew && len(req.handles) > 0 {
			hset := map[uint32]bool{}
			for _, h := range req.handles {
				hset[h] = true
			}
			cands = buildCandidates(objects, hset)
		}
	}

	snap, err := r.mgr.st.LoadDedupSnapshot(ctx, cam.Name)
	if err != nil {
		return 0, fmt.Errorf("loading dedup snapshot: %w", err)
	}
	occupied, err := r.mgr.st.LoadDirOccupied(ctx, cam.Name)
	if err != nil {
		return 0, fmt.Errorf("loading occupied paths: %w", err)
	}
	model, serial := r.getSerialAndModel()
	items, counts := plan.Run(cands, plan.Input{
		Camera:       camCfg,
		Dedup:        snap,
		CameraModel:  model,
		Serial:       serial,
		OccupiedRel:  occupied,
		FallbackTime: time.Now(),
		Force:        force,
	})

	byHandle := map[uint32]plan.Candidate{}
	for _, c := range cands {
		byHandle[c.Handle] = c
	}
	toDl := make([]plan.Item, 0, counts.Download)
	for _, it := range items {
		if it.Action == plan.ActionDownload {
			toDl = append(toDl, it)
		}
	}

	if len(toDl) == 0 {
		r.mu.Lock()
		r.pendingCount = 0
		r.mu.Unlock()
		r.mgr.notifier.SetPending(cam.Name, 0)
		r.setState(StateIdle, "", "")
		return 0, nil
	}

	r.mu.Lock()
	r.pendingCount = len(toDl)
	r.mu.Unlock()
	r.mgr.notifier.SetPending(cam.Name, len(toDl))
	r.setState(StateDownloading, "", "")

	doneCount, err := r.execDownload(ctx, toDl, byHandle)
	r.mu.Lock()
	if err == nil {
		r.pendingCount = 0
	} else {
		r.pendingCount = len(toDl) - doneCount
	}
	r.mu.Unlock()
	r.mgr.notifier.SetPending(cam.Name, r.getPending())
	if err == nil {
		r.setState(StateIdle, "", "")
	}
	return doneCount, err
}

func (r *runner) getPending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pendingCount
}

func (r *runner) execDownload(ctx context.Context, toDl []plan.Item, byHandle map[uint32]plan.Candidate) (int, error) {
	cam := r.cam
	doneCount := 0
	for i, it := range toDl {
		remaining := len(toDl) - i
		cand := byHandle[it.Handle]

		r.mu.Lock()
		r.pendingCount = remaining
		r.activeFile = &ActiveFileInfo{
			Name:       cand.Info.Filename,
			DoneBytes:  0,
			TotalBytes: cand.Info.Size,
		}
		r.progLastBytes = 0
		r.progLastTime = time.Now()
		r.mu.Unlock()
		r.mgr.m.ActiveDone.WithLabelValues(cam.Name).Set(0)
		r.mgr.m.ActiveTotal.WithLabelValues(cam.Name).Set(float64(cand.Info.Size))
		r.mgr.notifier.SetPending(cam.Name, remaining)

		task := transfer.Task{
			Handle:     it.Handle,
			Info:       cand.Info,
			Dir:        cam.Dir,
			TargetRel:  it.TargetRel,
			CameraName: cam.Name,
			Serial:     r.getSerial(),
		}
		res, err := transfer.DownloadFile(ctx, r.client, task, transfer.DefaultChunkSize, func(done, total uint64) {
			now := time.Now()
			r.mu.Lock()
			if r.activeFile != nil {
				dt := now.Sub(r.progLastTime).Seconds()
				if dt > 0.05 {
					r.activeFile.SpeedBPS = float64(done-r.progLastBytes) / dt
					r.progLastBytes = done
					r.progLastTime = now
				}
				r.activeFile.DoneBytes = done
			}
			r.mu.Unlock()
			r.mgr.m.ActiveDone.WithLabelValues(cam.Name).Set(float64(done))
		})
		if err != nil {
			r.mgr.m.FailedTotal.WithLabelValues(cam.Name).Inc()
			r.mu.Lock()
			r.activeFile = nil
			r.mu.Unlock()
			plain := plainTransferError(err)
			r.setState(StateDownloading, plain, err.Error())
			r.mgr.logger.Warn("file transfer failed", "camera", cam.Name, "file", cand.Info.Filename, "error", err)
			return doneCount, err
		}

		rec := store.TransferRecord{
			DirRoot:      cam.Dir,
			CameraSerial: r.getSerial(),
			CameraName:   cam.Name,
			Filename:     cand.Info.Filename,
			ByteSize:     res.Size,
			CaptureUnix:  res.CaptureTime.Unix(),
			SHA256:       res.SHA256,
			LocalPath:    res.FinalPath,
			UploadedAt:   time.Now(),
		}
		if err := r.mgr.st.RecordTransfer(ctx, rec); err != nil {
			r.mgr.logger.Warn("recording transfer in SQLite failed", "error", err)
		}
		r.mu.Lock()
		r.lifetimeFiles++
		if !res.AlreadyExisted {
			r.sessionFiles++
			r.sessionBytes += int64(res.Size)
			r.lifetimeBytes += int64(res.Size)
		}
		r.lastSeen = time.Now()
		r.hasLastSeen = true
		r.activeFile = nil
		r.mu.Unlock()

		if !res.AlreadyExisted {
			doneCount++
			r.mgr.m.FilesTotal.WithLabelValues(cam.Name).Inc()
			r.mgr.m.BytesTotal.WithLabelValues(cam.Name).Add(float64(res.Size))
			r.mgr.m.LastFileTime.WithLabelValues(cam.Name).Set(float64(time.Now().Unix()))
			r.mgr.notifier.AddFile(cam.Name, res.FinalPath, int64(res.Size))
		}
		_ = r.mgr.st.TouchCameraState(context.Background(), store.CameraState{
			CameraName:    cam.Name,
			CameraSerial:  r.getSerial(),
			Model:         r.getModel(),
			LastSeenAt:    time.Now(),
			HasLastSeen:   true,
			LastBatchJSON: r.lastBatchJSON(),
		})
	}
	r.mu.Lock()
	r.activeFile = nil
	r.mu.Unlock()
	r.mgr.m.ActiveDone.WithLabelValues(cam.Name).Set(0)
	r.mgr.m.ActiveTotal.WithLabelValues(cam.Name).Set(0)
	return doneCount, nil
}

func (r *runner) getSerial() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.serial
}

func (r *runner) getModel() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.model
}

func plainTransferError(err error) string {
	if ptpip.IsResponseCode(err, ptp.RespStoreNotAvailable) {
		return "card unavailable on camera — cover open or battery low"
	}
	return "transfer interrupted — will resume automatically when camera reconnects"
}

func (r *runner) status(ctx context.Context) CameraStatusJSON {
	cam := r.cam
	r.mu.Lock()
	c := CameraStatusJSON{
		Name:             cam.Name,
		Model:            r.model,
		Serial:           r.serial,
		IP:               r.cam.IP,
		Mode:             r.cam.Mode,
		ModeDescription:  ModeDescription(r.cam.Mode),
		State:            r.state,
		StateLabel:       StateLabel(r.state),
		LastSeen:         formatTimePtr(r.lastSeen, r.hasLastSeen),
		SessionFiles:     r.sessionFiles,
		SessionBytes:     r.sessionBytes,
		LifetimeFiles:    r.lifetimeFiles,
		LifetimeBytes:    r.lifetimeBytes,
		PendingCount:     r.pendingCount,
		LastError:        r.lastError,
		LastErrorDetail:  r.lastErrorDetail,
		LastBatch:        r.lastBatch,
		Layout:           r.cam.Layout,
		DirTemplate:      r.cam.Templates.DirRaw,
		FilenameTemplate: r.cam.Templates.NameRaw,
	}
	if cam.Mode == config.ModeManual && c.State == StateIdle {
		c.StateLabel = "manual mode (select files to download)"
	}
	if r.activeFile != nil {
		af := *r.activeFile
		c.ActiveFile = &af
	}
	r.mu.Unlock()

	if recent, err := r.mgr.st.RecentTransfers(ctx, cam.Name, 20); err == nil {
		for _, t := range recent {
			c.Recent = append(c.Recent, RecentItem{
				Filename:   t.Filename,
				Size:       t.ByteSize,
				UploadedAt: t.UploadedAt.Local().Format("2006-01-02 15:04:05"),
			})
		}
	}
	return c
}
