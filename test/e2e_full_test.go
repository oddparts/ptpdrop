package test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

// fullSyncBuf serializes log reads from test goroutines against process output writes.
type fullSyncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *fullSyncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *fullSyncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type fullDaemonProc struct {
	cmd     *exec.Cmd
	exited  chan struct{}
	logs    *fullSyncBuf
	mu      sync.Mutex
	waitErr error
	reaped  bool
}

func fullTestBin(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("PTPDROP_TEST_BIN")
	if bin == "" {
		t.Skip("set PTPDROP_TEST_BIN to path of built ptpdrop binary to run process-level E2E")
	}
	return bin
}

func startFullSim(t *testing.T, ip, serial, model string) *ptpsim.Simulator {
	t.Helper()
	sim := ptpsim.New(ptpsim.Config{Model: model, Serial: serial})
	_, err := sim.Start(net.JoinHostPort(ip, "15740"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sim.Close() })
	return sim
}

func writeFullConfig(t *testing.T, stateDir string, webPort int, basePath string, cams ...string) string {
	t.Helper()
	var sb strings.Builder
	fmt.Fprintf(&sb, "state_dir = %q\n", stateDir)
	fmt.Fprintf(&sb, "[web]\nlisten = %q\n", "127.0.0.1:"+strconv.Itoa(webPort))
	if basePath != "" {
		fmt.Fprintf(&sb, "base_path = %q\n", basePath)
	}
	for _, c := range cams {
		sb.WriteString("[[cameras]]\n")
		sb.WriteString(c)
		sb.WriteByte('\n')
	}
	cfgPath := filepath.Join(filepath.Dir(stateDir), "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(sb.String()), 0o644))
	return cfgPath
}

func startFullDaemon(t *testing.T, bin, cfgPath string) *fullDaemonProc {
	t.Helper()
	logs := &fullSyncBuf{}
	cmd := exec.Command(bin, "run", "--config", cfgPath, "--log-level", "warn", "--log-format", "text")
	cmd.Stdout = logs
	cmd.Stderr = logs
	require.NoError(t, cmd.Start())
	p := &fullDaemonProc{cmd: cmd, exited: make(chan struct{}), logs: logs}
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		p.waitErr = err
		p.mu.Unlock()
		close(p.exited)
	}()
	t.Cleanup(func() {
		if !p.hasExited() {
			_ = p.cmd.Process.Kill()
			<-p.exited
		}
	})
	return p
}

func (p *fullDaemonProc) hasExited() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reaped {
		return true
	}
	select {
	case <-p.exited:
		p.reaped = true
		return true
	default:
		return false
	}
}

func (p *fullDaemonProc) err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

func (p *fullDaemonProc) stopSIGTERM(t *testing.T) {
	t.Helper()
	if p.hasExited() {
		require.NoError(t, p.err(), "daemon exited early: %s", p.logs.String())
		return
	}
	require.NoError(t, p.cmd.Process.Signal(syscall.SIGTERM))
	select {
	case <-p.exited:
		require.NoError(t, p.err(), "daemon SIGTERM exit should be clean: %s", p.logs.String())
	case <-time.After(15 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.exited
		t.Fatalf("daemon did not exit within 15s of SIGTERM: %s", p.logs.String())
	}
}

func waitFullHealthy(t *testing.T, p *fullDaemonProc, healthURL string) {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if p.hasExited() {
			t.Fatalf("daemon exited before becoming healthy: %v\n%s", p.err(), p.logs.String())
		}
		resp, err := client.Get(healthURL)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("daemon never became healthy at %s: %s", healthURL, p.logs.String())
}

type fullCamStatus struct {
	Name            string `json:"name"`
	State           string `json:"state"`
	LifetimeFiles   int64  `json:"lifetime_files"`
	PendingCount    int    `json:"pending_count"`
	LastError       string `json:"last_error"`
	LastErrorDetail string `json:"last_error_detail"`
}

func getFullStatus(t *testing.T, statusURL string) []fullCamStatus {
	t.Helper()
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(statusURL)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var body struct {
		Cameras []fullCamStatus `json:"cameras"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil
	}
	return body.Cameras
}

func fullCamByName(cams []fullCamStatus, name string) *fullCamStatus {
	for i := range cams {
		if cams[i].Name == name {
			return &cams[i]
		}
	}
	return nil
}

func waitFullEventually(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, what)
}

func openFullDB(t *testing.T, stateDir string) *sql.DB {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(filepath.Join(stateDir, "ptpdrop.db")) + "?_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	return db
}

// countFullTransfers reads lifetime count and filenames straight from the transfers table.
func countFullTransfers(t *testing.T, stateDir, camName string) (int64, []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db := openFullDB(t, stateDir)
	defer func() { _ = db.Close() }()
	var total int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM transfers WHERE camera_name = ?`, camName).Scan(&total))
	rows, err := db.QueryContext(ctx, `SELECT filename FROM transfers WHERE camera_name = ? ORDER BY filename`, camName)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	names := []string{}
	for rows.Next() {
		var fn string
		require.NoError(t, rows.Scan(&fn))
		names = append(names, fn)
	}
	require.NoError(t, rows.Err())
	return total, names
}

// occupiedFullRelPaths returns lowercased relative paths currently mirrored in dir_files.
func occupiedFullRelPaths(t *testing.T, stateDir, camName string) map[string]bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db := openFullDB(t, stateDir)
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, `SELECT rel_path FROM dir_files WHERE camera_name = ?`, camName)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	occ := map[string]bool{}
	for rows.Next() {
		var rel string
		require.NoError(t, rows.Scan(&rel))
		occ[strings.ToLower(filepath.ToSlash(rel))] = true
	}
	require.NoError(t, rows.Err())
	return occ
}

// visibleFullRelFiles lists non-hidden regular files under dir as sorted slash relative paths.
func visibleFullRelFiles(t *testing.T, dir string) []string {
	t.Helper()
	out := []string{}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || strings.HasSuffix(strings.ToLower(d.Name()), ".part") {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return rerr
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	}))
	sort.Strings(out)
	return out
}

func postFullJSON(t *testing.T, url string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, b
}

func TestFullE2EPrePopulatedLegacySkippedAndXMPIgnored(t *testing.T) {
	bin := fullTestBin(t)
	sim := startFullSim(t, "127.0.0.61", "601001", "Canon EOS 6D Mark II")
	mt := time.Date(2026, 12, 29, 9, 0, 0, 0, time.Local)
	cardCR2 := bytes.Repeat([]byte{0x11}, 210_000)
	cardJPG := bytes.Repeat([]byte{0x22}, 220_000)
	// Same size as camera card IMG_0002.JPG but distinct bytes to prove legacy file is never overwritten.
	legacyJPG := bytes.Repeat([]byte{0x23}, len(cardJPG))
	legacyCR2 := cardCR2
	newCR2 := bytes.Repeat([]byte{0x33}, 230_000)
	cardXMP := []byte("<xmpmeta>camera-sidecar</xmpmeta>\n")

	sim.AddFile("IMG_0001.CR2", cardCR2, mt)
	sim.AddFile("IMG_0002.JPG", cardJPG, mt.Add(time.Minute))
	sim.AddFile("IMG_0003.CR2", newCR2, mt.Add(2*time.Minute))
	sim.AddFile("IMG_0004.xmp", cardXMP, mt.Add(3*time.Minute))

	rootDir := pickStorageTestRoot(t)
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })
	dir := filepath.Join(rootDir, "dcam")
	stateDir := filepath.Join(rootDir, "state")
	require.NoError(t, os.MkdirAll(dir, 0o775))

	legacyPath1 := filepath.Join(dir, "IMG_0001.CR2")
	legacyPath2 := filepath.Join(dir, "IMG_0002.JPG")
	xmpPath := filepath.Join(dir, "IMG_0001.xmp")
	xmpBytes := []byte("<xmpmeta>local-sidecar</xmpmeta>\n")
	require.NoError(t, os.WriteFile(legacyPath1, legacyCR2, 0o644))
	require.NoError(t, os.WriteFile(legacyPath2, legacyJPG, 0o644))
	require.NoError(t, os.WriteFile(xmpPath, xmpBytes, 0o644))

	webPort := freePort(t)
	cfgPath := writeFullConfig(t, stateDir, webPort, "/ptpdrop", fmt.Sprintf(`
name = "cam1"
ip = "127.0.0.61"
dir = %q
extensions = [".CR2", ".JPG"]
layout = "flat"
mode = "all"
`, dir))

	d := startFullDaemon(t, bin, cfgPath)
	base := fmt.Sprintf("http://127.0.0.1:%d/ptpdrop", webPort)
	waitFullHealthy(t, d, base+"/healthz")

	waitFullEventually(t, 45*time.Second, "new shot IMG_0003.CR2 downloaded and daemon idle", func() bool {
		cs := fullCamByName(getFullStatus(t, base+"/api/status"), "cam1")
		return cs != nil && cs.State == "idle" && cs.LifetimeFiles == 1 && cs.PendingCount == 0
	})
	waitBinFile(t, filepath.Join(dir, "IMG_0003.CR2"), newCR2, 10*time.Second)

	total, names := countFullTransfers(t, stateDir, "cam1")
	require.EqualValues(t, 1, total, "only genuinely new files may be recorded in transfers")
	require.Equal(t, []string{"IMG_0003.CR2"}, names)

	// Exact on-disk set: legacy files and local .xmp untouched, zero renamed duplicates, card .xmp never saved.
	require.Equal(t, []string{"IMG_0001.CR2", "IMG_0001.xmp", "IMG_0002.JPG", "IMG_0003.CR2"}, visibleFullRelFiles(t, dir))
	got1, err := os.ReadFile(legacyPath1)
	require.NoError(t, err)
	require.True(t, bytes.Equal(legacyCR2, got1), "legacy IMG_0001.CR2 bytes changed")
	got2, err := os.ReadFile(legacyPath2)
	require.NoError(t, err)
	require.True(t, bytes.Equal(legacyJPG, got2), "legacy IMG_0002.JPG was overwritten by camera bytes")
	gotXMP, err := os.ReadFile(xmpPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(xmpBytes, gotXMP), "local .xmp sidecar changed")

	d.stopSIGTERM(t)
}

func TestFullE2EXMPSidecarsMoveDeleteNoRedownloadAndNewShots(t *testing.T) {
	bin := fullTestBin(t)

	sim := startFullSim(t, "127.0.0.62", "602002", "Canon EOS R5")
	mt := time.Date(2026, 12, 28, 14, 0, 0, 0, time.Local)
	f1 := bytes.Repeat([]byte{0x41}, 180_111)
	f2 := bytes.Repeat([]byte{0x52}, 190_222)
	f3 := bytes.Repeat([]byte{0x63}, 200_333)
	sim.AddFile("IMG_1001.JPG", f1, mt)
	sim.AddFile("IMG_1002.JPG", f2, mt.Add(time.Minute))

	rootDir := pickStorageTestRoot(t)
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })
	dir := filepath.Join(rootDir, "sidecars")
	stateDir := filepath.Join(rootDir, "state")
	require.NoError(t, os.MkdirAll(dir, 0o775))

	webPort := freePort(t)
	cfgPath := writeFullConfig(t, stateDir, webPort, "", fmt.Sprintf(`
name = "mycam"
ip = "127.0.0.62"
dir = %q
extensions = [".JPG"]
layout = "flat"
`, dir))

	d := startFullDaemon(t, bin, cfgPath)
	base := fmt.Sprintf("http://127.0.0.1:%d", webPort)
	waitFullHealthy(t, d, base+"/healthz")

	waitBinFile(t, filepath.Join(dir, "IMG_1001.JPG"), f1, 30*time.Second)
	waitBinFile(t, filepath.Join(dir, "IMG_1002.JPG"), f2, 30*time.Second)
	waitFullEventually(t, 30*time.Second, "initial two transfers recorded", func() bool {
		cs := fullCamByName(getFullStatus(t, base+"/api/status"), "mycam")
		return cs != nil && cs.State == "idle" && cs.LifetimeFiles == 2
	})

	// External tool writes .xmp sidecars, moves one uploaded JPG out of dir, and deletes another.
	side1 := []byte("<xmp>rating 5</xmp>\n")
	side2 := []byte("<xmp>label red</xmp>\n")
	side1Path := filepath.Join(dir, "IMG_1001.xmp")
	side2Path := filepath.Join(dir, "IMG_1002.xmp")
	require.NoError(t, os.WriteFile(side1Path, side1, 0o644))
	require.NoError(t, os.WriteFile(side2Path, side2, 0o644))

	archiveDir := filepath.Join(rootDir, "archive")
	require.NoError(t, os.MkdirAll(archiveDir, 0o775))
	movedTo := filepath.Join(archiveDir, "IMG_1001.JPG")
	require.NoError(t, os.Rename(filepath.Join(dir, "IMG_1001.JPG"), movedTo))
	require.NoError(t, os.Remove(filepath.Join(dir, "IMG_1002.JPG")))

	// Deterministically wait for dir mirror to reflect removal (dir_files holds only the .xmp sidecars).
	waitFullEventually(t, 15*time.Second, "dir_files mirror to drop moved/deleted JPGs", func() bool {
		occ := occupiedFullRelPaths(t, stateDir, "mycam")
		return !occ["img_1001.jpg"] && !occ["img_1002.jpg"] && occ["img_1001.xmp"] && occ["img_1002.xmp"]
	})

	// Kick multiple immediate planner scans (and allow fsnotify debounce passes) without sleep-guessing.
	for i := 0; i < 2; i++ {
		code, body := postFullJSON(t, base+"/api/cameras/mycam/scan", map[string]any{})
		require.Equal(t, http.StatusAccepted, code, "scan trigger body: %s", string(body))
		// Active invariant check window covering post-scan planner passes (never a positive wait on sleep).
		deadline := time.Now().Add(1500 * time.Millisecond)
		for time.Now().Before(deadline) {
			require.NoFileExists(t, filepath.Join(dir, "IMG_1001.JPG"), "daemon re-downloaded moved photo")
			require.NoFileExists(t, filepath.Join(dir, "IMG_1002.JPG"), "daemon re-downloaded deleted photo")
			time.Sleep(100 * time.Millisecond)
		}
	}

	total, _ := countFullTransfers(t, stateDir, "mycam")
	require.EqualValues(t, 2, total, "transfers ledger must be unchanged by external moves/deletes")
	gotSide1, err := os.ReadFile(side1Path)
	require.NoError(t, err)
	require.True(t, bytes.Equal(side1, gotSide1), ".xmp sidecar 1 modified by daemon")
	gotSide2, err := os.ReadFile(side2Path)
	require.NoError(t, err)
	require.True(t, bytes.Equal(side2, gotSide2), ".xmp sidecar 2 modified by daemon")
	movedBytes, err := os.ReadFile(movedTo)
	require.NoError(t, err)
	require.True(t, bytes.Equal(f1, movedBytes))

	// New shot on camera afterwards must still auto-download.
	sim.AddFile("IMG_1003.JPG", f3, mt.Add(time.Hour))
	code, _ := postFullJSON(t, base+"/api/cameras/mycam/scan", map[string]any{})
	require.Equal(t, http.StatusAccepted, code)
	waitBinFile(t, filepath.Join(dir, "IMG_1003.JPG"), f3, 30*time.Second)
	waitFullEventually(t, 20*time.Second, "third transfer recorded", func() bool {
		cs := fullCamByName(getFullStatus(t, base+"/api/status"), "mycam")
		return cs != nil && cs.State == "idle" && cs.LifetimeFiles == 3
	})

	total, names := countFullTransfers(t, stateDir, "mycam")
	require.EqualValues(t, 3, total)
	require.ElementsMatch(t, []string{"IMG_1001.JPG", "IMG_1002.JPG", "IMG_1003.JPG"}, names)
	require.NoFileExists(t, filepath.Join(dir, "IMG_1001.JPG"))
	require.NoFileExists(t, filepath.Join(dir, "IMG_1002.JPG"))
	gotSide1, err = os.ReadFile(side1Path)
	require.NoError(t, err)
	require.True(t, bytes.Equal(side1, gotSide1))

	d.stopSIGTERM(t)
}

func TestFullE2ESIGKILLMidDownloadAndResume(t *testing.T) {
	bin := fullTestBin(t)

	const fileSize = 12*1024*1024 + 12345
	const blockOffset uint32 = 3 * (128 << 10) // After three complete 128 KiB chunks have been journaled.
	raw := make([]byte, fileSize)
	for i := range raw {
		raw[i] = byte((i*31 + (i >> 8)) % 251)
	}
	wantSum := sha256.Sum256(raw)

	sim := ptpsim.New(ptpsim.Config{Model: "Canon EOS 5D Mark IV", Serial: "603003"})
	bigHandle := sim.AddFile("BIG_0001.CR2", raw, time.Date(2026, 12, 27, 16, 30, 0, 0, time.Local))

	var (
		blockedOnce  atomic.Bool
		secondRun    atomic.Bool
		resumeOffset atomic.Int64
		releaseOnce  sync.Once
	)
	resumeOffset.Store(-1)
	blockArrived := make(chan struct{})
	releaseBlock := make(chan struct{})
	release := func() { releaseOnce.Do(func() { close(releaseBlock) }) }
	defer release()

	// Block the simulator's answer to the fourth chunk request until we SIGKILL the daemon.
	// Earlier chunks have been written and journaled on the client,
	// and the daemon cannot complete or advance while its GetPartialObject reply is held here.
	sim.OnOp = func(op uint16, params []uint32) (uint16, bool) {
		if op != ptp.OpGetPartialObject || len(params) < 2 || params[0] != bigHandle {
			return 0, false
		}
		if secondRun.Load() {
			resumeOffset.CompareAndSwap(-1, int64(params[1]))
			return 0, false
		}
		if params[1] == blockOffset && blockedOnce.CompareAndSwap(false, true) {
			close(blockArrived)
			<-releaseBlock
		}
		return 0, false
	}
	_, err := sim.Start("127.0.0.63:15740")
	require.NoError(t, err)
	t.Cleanup(func() { release(); _ = sim.Close() })

	rootDir := pickStorageTestRoot(t)
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })
	dir := filepath.Join(rootDir, "dsigkill")
	stateDir := filepath.Join(rootDir, "state")
	require.NoError(t, os.MkdirAll(dir, 0o775))

	webPort := freePort(t)
	// Chunked .part resume is opt-in via chunked_download; default streams GetObject.
	cfgPath := writeFullConfig(t, stateDir, webPort, "", fmt.Sprintf(`
name = "bigcam"
ip = "127.0.0.63"
dir = %q
extensions = [".CR2"]
layout = "flat"
chunked_download = true
`, dir))

	d1 := startFullDaemon(t, bin, cfgPath)
	select {
	case <-blockArrived:
	case <-d1.exited:
		t.Fatalf("daemon 1 exited before mid-download block: %v\n%s", d1.err(), d1.logs.String())
	case <-time.After(45 * time.Second):
		t.Fatalf("timed out waiting for mid-download GetPartialObject at %d: %s", blockOffset, d1.logs.String())
	}

	partialDir := filepath.Join(dir, ".ptpdrop-partial")
	var partPath string
	waitFullEventually(t, 5*time.Second, ".part file and verified-prefix journal", func() bool {
		entries, rerr := os.ReadDir(partialDir)
		if rerr != nil {
			return false
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".part") {
				partPath = filepath.Join(partialDir, entry.Name())
				fi, serr := entry.Info()
				if serr != nil || fi.Size() <= 0 || fi.Size() >= int64(fileSize) {
					return false
				}
				_, serr = os.Stat(partPath + ".journal.json")
				return serr == nil
			}
		}
		return false
	})

	require.NoError(t, syscall.Kill(d1.cmd.Process.Pid, syscall.SIGKILL))
	select {
	case <-d1.exited:
	case <-time.After(15 * time.Second):
		t.Fatal("daemon 1 did not exit after SIGKILL")
	}
	require.Error(t, d1.err(), "SIGKILLed process must report non-nil wait error")
	release() // Unblock simulator handler now that client is dead.

	require.NoFileExists(t, filepath.Join(dir, "BIG_0001.CR2"))
	pfi, err := os.Stat(partPath)
	require.NoError(t, err)
	require.Positive(t, pfi.Size(), ".part must retain some downloaded bytes after SIGKILL")
	require.Less(t, pfi.Size(), int64(fileSize), "interrupted transfer must not have a complete .part")
	journalData, err := os.ReadFile(partPath + ".journal.json")
	require.NoError(t, err)
	var journal struct {
		Written int64 `json:"written"`
	}
	require.NoError(t, json.Unmarshal(journalData, &journal))
	require.Positive(t, journal.Written, "checkpoint must cover a nonzero prefix")
	require.LessOrEqual(t, journal.Written, pfi.Size(), "journal cannot cover an unwritten tail")
	killedTotal, _ := countFullTransfers(t, stateDir, "bigcam")
	require.EqualValues(t, 0, killedTotal, "interrupted file must not be recorded as uploaded before restart")

	// Restart daemon against same config/state/.part and verify resume from non-zero offset.
	secondRun.Store(true)
	d2 := startFullDaemon(t, bin, cfgPath)
	finalPath := filepath.Join(dir, "BIG_0001.CR2")
	waitFullEventually(t, 60*time.Second, "resumed final file size", func() bool {
		fi, serr := os.Stat(finalPath)
		return serr == nil && fi.Size() == int64(fileSize)
	})

	f, err := os.Open(finalPath)
	require.NoError(t, err)
	h := sha256.New()
	_, err = io.Copy(h, f)
	require.NoError(t, err)
	_ = f.Close()
	require.Equal(t, hex.EncodeToString(wantSum[:]), hex.EncodeToString(h.Sum(nil)), "resumed file SHA-256 mismatch")

	require.Equal(t, journal.Written, resumeOffset.Load(), "restart must resume from journaled prefix, not byte 0")

	entries, rerr := os.ReadDir(partialDir)
	if rerr == nil {
		require.Empty(t, entries, ".ptpdrop-partial must be empty after successful resume")
	} else {
		require.True(t, errors.Is(rerr, os.ErrNotExist))
	}
	require.Equal(t, []string{"BIG_0001.CR2"}, visibleFullRelFiles(t, dir), "no duplicate final files after resume")

	resTotal, names := countFullTransfers(t, stateDir, "bigcam")
	require.EqualValues(t, 1, resTotal)
	require.Equal(t, []string{"BIG_0001.CR2"}, names)

	d2.stopSIGTERM(t)
}

type fullPreviewItem struct {
	SourceFilename string `json:"source_filename"`
	TargetRel      string `json:"target_rel"`
	TargetFull     string `json:"target_full"`
	Action         string `json:"action"`
}

type fullPreviewParsed struct {
	Camera string            `json:"camera"`
	Source string            `json:"source"`
	Items  []fullPreviewItem `json:"items"`
}

func downloadTargetsBySource(items []fullPreviewItem) map[string]string {
	m := map[string]string{}
	for _, it := range items {
		if it.Action == "download" {
			m[it.SourceFilename] = it.TargetRel
		}
	}
	return m
}

func runFullCLIPreviewJSON(t *testing.T, ctx context.Context, bin, cfgPath, cam string) ([]fullPreviewParsed, string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, bin, "preview", "--json", "--config", cfgPath, "--camera", cam)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Keep stderr separate: goose migration status lines are logged to stderr.
	if err := cmd.Run(); err != nil {
		return nil, "stdout: " + stdout.String() + " stderr: " + stderr.String()
	}
	var parsed struct {
		Cameras []fullPreviewParsed `json:"cameras"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		return nil, "stdout: " + stdout.String() + " stderr: " + stderr.String()
	}
	return parsed.Cameras, stdout.String()
}

func sortedTargetRels(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, rel := range m {
		out = append(out, rel)
	}
	sort.Strings(out)
	return out
}

func TestFullE2EPreviewTargetsMatchWrittenPaths(t *testing.T) {
	bin := fullTestBin(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	simA := startFullSim(t, "127.0.0.64", "604004", "Canon EOS 6D Mark II")
	simB := startFullSim(t, "127.0.0.65", "605005", "Canon PowerShot G9 X")
	mt := time.Date(2026, 12, 3, 8, 15, 0, 0, time.Local)

	fA1 := bytes.Repeat([]byte{0x71}, 120_001)
	fA2 := bytes.Repeat([]byte{0x72}, 130_002)
	fAFilter := bytes.Repeat([]byte{0x73}, 140_003)
	simA.AddFile("IMG_3001.JPG", fA1, mt)
	simA.AddFile("IMG_3002.CR2", fA2, mt.Add(24*time.Hour))
	simA.AddFile("VID_3003.MP4", fAFilter, mt.Add(48*time.Hour))

	fB1 := bytes.Repeat([]byte{0x81}, 150_001)
	fB2 := bytes.Repeat([]byte{0x82}, 160_002)
	simB.AddFile("IMG_4001.CR2", fB1, mt)
	simB.AddFile("IMG_4002.CR2", fB2, mt.Add(time.Hour))

	rootDir := pickStorageTestRoot(t)
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })
	dirA := filepath.Join(rootDir, "da")
	dirB := filepath.Join(rootDir, "db")
	stateDir := filepath.Join(rootDir, "state")
	require.NoError(t, os.MkdirAll(dirA, 0o775))
	require.NoError(t, os.MkdirAll(dirB, 0o775))

	// Manual mode lets daemon populate object_cache and answer previews before any worker download.
	dirTpl := "{{ .Camera }}/{{ .Year }}/{{ .Month }}"
	nameTpl := "{{ .DateCompact }}-{{ .Basename }}{{ .ExtLower }}"
	webPort := freePort(t)
	cfgPath := writeFullConfig(t, stateDir, webPort, "/ptpdrop", fmt.Sprintf(`
name = "camcache"
ip = "127.0.0.64"
dir = %q
extensions = [".JPG", ".CR2"]
layout = "month"
mode = "manual"
`, dirA), fmt.Sprintf(`
name = "camcustom"
ip = "127.0.0.65"
dir = %q
extensions = [".CR2"]
layout = "custom"
dir_template = %q
filename_template = %q
mode = "manual"
`, dirB, dirTpl, nameTpl))

	d := startFullDaemon(t, bin, cfgPath)
	base := fmt.Sprintf("http://127.0.0.1:%d/ptpdrop", webPort)
	waitFullHealthy(t, d, base+"/healthz")

	// 1. Cached CLI `preview --json` target paths match files worker writes.
	var cliParsed []fullPreviewParsed
	var lastRaw, lastStatus string
	deadline := time.Now().Add(30 * time.Second)
	ready := false
	for time.Now().Before(deadline) && !ready {
		cliParsed, lastRaw = runFullCLIPreviewJSON(t, ctx, bin, cfgPath, "camcache")
		ready = len(cliParsed) == 1 && cliParsed[0].Source == "card cache" && len(cliParsed[0].Items) == 3
		if !ready {
			lastStatus = fmt.Sprintf("%v", getFullStatus(t, base+"/api/status"))
			time.Sleep(150 * time.Millisecond)
		}
	}
	if !ready {
		t.Fatalf("cached preview not ready; preview=%s; status=%s; daemon logs=%s", lastRaw, lastStatus, d.logs.String())
	}
	require.Equal(t, "card cache", cliParsed[0].Source)
	cliWantA := downloadTargetsBySource(cliParsed[0].Items)
	require.Len(t, cliWantA, 2, "MP4 must be filtered out and 2 photos planned")
	for src, rel := range cliWantA {
		require.NotEmpty(t, rel, "download item %s must carry non-empty target_rel", src)
		require.True(t, filepath.IsLocal(filepath.FromSlash(rel)), "target_rel must be local: %s", rel)
	}

	// Default POST /api/preview over base_path agrees with CLI cached preview.
	code, pvBody := postFullJSON(t, base+"/api/preview", map[string]any{"camera": "camcache"})
	require.Equal(t, http.StatusOK, code, "api preview body: %s", string(pvBody))
	var httpA struct {
		OK    bool              `json:"ok"`
		Items []fullPreviewItem `json:"items"`
	}
	require.NoError(t, json.Unmarshal(pvBody, &httpA))
	require.True(t, httpA.OK, "api preview returned ok=false: %s", string(pvBody))
	httpWantA := downloadTargetsBySource(httpA.Items)
	require.Equal(t, cliWantA, httpWantA, "CLI cached preview and POST /api/preview must plan identical targets")

	code, dlBody := postFullJSON(t, base+"/api/cameras/camcache/download", map[string]any{"all_new": true})
	require.Equal(t, http.StatusAccepted, code, "download body: %s", string(dlBody))

	for src, rel := range cliWantA {
		var want []byte
		switch src {
		case "IMG_3001.JPG":
			want = fA1
		case "IMG_3002.CR2":
			want = fA2
		default:
			t.Fatalf("unexpected source filename %s", src)
		}
		wantPath := filepath.Join(dirA, filepath.FromSlash(rel))
		waitBinFile(t, wantPath, want, 20*time.Second)
	}
	wantRelA := sortedTargetRels(cliWantA)
	waitFullEventually(t, 20*time.Second, "worker transfers recorded for camcache", func() bool {
		total, _ := countFullTransfers(t, stateDir, "camcache")
		return total == int64(len(wantRelA))
	})
	require.Equal(t, wantRelA, visibleFullRelFiles(t, dirA), "camcache on-disk relative paths must equal preview target_rel")

	// 2. Custom dir_template / filename_template override in POST /api/preview matches worker output.
	code, pvBodyB := postFullJSON(t, base+"/api/preview", map[string]any{
		"camera":            "camcustom",
		"layout":            "custom",
		"dir_template":      dirTpl,
		"filename_template": nameTpl,
	})
	require.Equal(t, http.StatusOK, code, "custom preview body: %s", string(pvBodyB))
	var httpB struct {
		OK    bool              `json:"ok"`
		Items []fullPreviewItem `json:"items"`
	}
	require.NoError(t, json.Unmarshal(pvBodyB, &httpB))
	require.True(t, httpB.OK, "custom api preview returned ok=false: %s", string(pvBodyB))
	wantB := downloadTargetsBySource(httpB.Items)
	require.Len(t, wantB, 2)
	for src, rel := range wantB {
		require.True(t, strings.HasPrefix(rel, "camcustom/"), "custom dir_template must prefix camera dir for %s: %s", src, rel)
	}

	cliB, rawB := runFullCLIPreviewJSON(t, ctx, bin, cfgPath, "camcustom")
	require.Len(t, cliB, 1, "CLI preview parse failed: %s", rawB)
	require.Equal(t, wantB, downloadTargetsBySource(cliB[0].Items), "config custom templates and API override must render identically")

	code, dlBodyB := postFullJSON(t, base+"/api/cameras/camcustom/download", map[string]any{"all_new": true})
	require.Equal(t, http.StatusAccepted, code, "download body: %s", string(dlBodyB))

	waitBinFile(t, filepath.Join(dirB, filepath.FromSlash(wantB["IMG_4001.CR2"])), fB1, 20*time.Second)
	waitBinFile(t, filepath.Join(dirB, filepath.FromSlash(wantB["IMG_4002.CR2"])), fB2, 20*time.Second)
	wantRelB := sortedTargetRels(wantB)
	waitFullEventually(t, 20*time.Second, "worker transfers recorded for camcustom", func() bool {
		total, _ := countFullTransfers(t, stateDir, "camcustom")
		return total == int64(len(wantRelB))
	})
	require.Equal(t, wantRelB, visibleFullRelFiles(t, dirB), "camcustom on-disk relative paths must equal custom API preview target_rel")

	// Verify target_full reported by CLI for camcustom matches dir + target_rel.
	for _, it := range cliB[0].Items {
		if it.Action == "download" {
			require.Equal(t, filepath.Join(dirB, filepath.FromSlash(it.TargetRel)), filepath.FromSlash(it.TargetFull))
		}
	}

	d.stopSIGTERM(t)
}
