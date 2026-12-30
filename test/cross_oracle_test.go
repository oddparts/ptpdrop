package test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	toxiproxy "github.com/Shopify/toxiproxy/v2/client"
	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/internal/transfer"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func startFakeCameraProc(t *testing.T, bin string, listenAddr, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin, "--listen", listenAddr, "--dir", dir, "--model", "Canon EOS 6D Mark II", "--serial", "424242")
	var out safeBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	require.NoError(t, cmd.Start(), "starting fake-camera: %s", out.String())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	// Wait until camera PTP port accepts TCP connections.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", listenAddr, 300*time.Millisecond)
		if err == nil {
			_ = c.Close()
			// Brief settle so camera frees single session cleanly before real client.
			time.Sleep(150 * time.Millisecond)
			return cmd
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("fake-camera never listened on %s: %s", listenAddr, out.String())
	return nil
}

func TestCrossOracleAirnefClient(t *testing.T) {
	if os.Getenv("PTPDROP_CROSS_ORACLE") != "1" {
		t.Skip("set PTPDROP_CROSS_ORACLE=1 to run cross-implementation oracle tests")
	}
	bin := os.Getenv("PTPDROP_FAKE_CAMERA_BIN")
	airnefSrc := os.Getenv("PTPDROP_AIRNEF_DIR")
	require.NotEmpty(t, bin)
	if airnefSrc == "" {
		airnefSrc = "/opt/airnef"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	_ = ctx

	root := t.TempDir()
	fixtures := filepath.Join(root, "fixtures")
	outDir := filepath.Join(root, "airnef-out")
	require.NoError(t, os.MkdirAll(outDir, 0o755))
	require.NoError(t, os.MkdirAll(fixtures, 0o755))

	files := map[string]int{
		"IMG_1001.JPG": 1_300_123,
		"IMG_1002.CR2": 5_200_456,
		"IMG_1003.JPG": 2_700_789,
		"MVI_1004.MP4": 4_500_001,
	}
	originals := map[string][]byte{}
	for name, sz := range files {
		data := make([]byte, sz)
		for i := range data {
			data[i] = byte((i*17 + len(name)) % 251)
		}
		originals[name] = data
		require.NoError(t, os.WriteFile(filepath.Join(fixtures, name), data, 0o644))
	}

	startFakeCameraProc(t, bin, "127.0.0.1:15740", fixtures)

	// Copy airnef source to writable temp dir so its appdata/ state is isolated per run.
	runAirnef := func(run int) string {
		t.Helper()
		work := filepath.Join(root, fmt.Sprintf("airnef-work-%d", run))
		require.NoError(t, os.MkdirAll(work, 0o755))
		require.NoError(t, os.CopyFS(work, os.DirFS(airnefSrc)))
		_ = os.Remove(filepath.Join(work, "six.py"))

		args := []string{
			filepath.Join(work, "airnefcmd.py"),
			"--ipaddress", "127.0.0.1",
			"--action", "getfiles",
			"--cameratransferlist", "ignore",
			"--maxclockdeltabeforesync", "disablesync",
			"--extlist", "JPG", "CR2", "MP4",
			"--ifexists", "skip",
			"--suppressdupconnecterrmsgs", "yes",
			"--outputdir", outDir,
		}
		cmd := exec.Command("python3", args...)
		cmd.Env = append(os.Environ(), "PYTHONUNBUFFERED=1")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "airnefcmd.py run %d failed:\n%s", run, string(out))
		return string(out)
	}

	out1 := runAirnef(1)
	for name, want := range originals {
		got, err := os.ReadFile(filepath.Join(outDir, name))
		require.NoError(t, err, "airnef missing %s; airnef output:\n%s", name, out1)
		require.True(t, bytes.Equal(got, want), "airnef downloaded bytes mismatch for %s", name)
	}
	_ = out1

	// Second run must not create -new- duplicates (skip history / ifexists skip).
	_ = runAirnef(2)
	entries, err := os.ReadDir(outDir)
	require.NoError(t, err)
	require.Len(t, entries, len(files), "second airnef run created duplicate files in output dir")
}

func TestCrossOracleToxiproxyFaultMatrix(t *testing.T) {
	if os.Getenv("PTPDROP_CROSS_ORACLE") != "1" {
		t.Skip("set PTPDROP_CROSS_ORACLE=1 to run cross-implementation oracle tests")
	}
	bin := os.Getenv("PTPDROP_FAKE_CAMERA_BIN")
	require.NotEmpty(t, bin)
	toxBin, err := exec.LookPath("toxiproxy-server")
	require.NoError(t, err, "toxiproxy-server binary must be on PATH in test image")

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()

	root := t.TempDir()
	fixtures := filepath.Join(root, "fx")
	require.NoError(t, os.MkdirAll(fixtures, 0o755))
	raw := make([]byte, 4*1024*1024+12345)
	for i := range raw {
		raw[i] = byte((i * 13) % 253)
	}
	filePath := filepath.Join(fixtures, "IMG_7777.CR2")
	require.NoError(t, os.WriteFile(filePath, raw, 0o644))
	startFakeCameraProc(t, bin, "127.0.0.1:15740", fixtures)

	// Start Toxiproxy server API on a free port.
	apiPort := freePort(t)
	toxProc := exec.Command(toxBin, "-host", "127.0.0.1", "-port", strconv.Itoa(apiPort))
	var tlog safeBuffer
	toxProc.Stdout = &tlog
	toxProc.Stderr = &tlog
	require.NoError(t, toxProc.Start())
	t.Cleanup(func() { _ = toxProc.Process.Kill() })

	tc := toxiproxy.NewClient("http://127.0.0.1:" + strconv.Itoa(apiPort))
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := tc.Proxies(); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = tc.ResetState()

	proxyPort := freePort(t)
	listen := "127.0.0.1:" + strconv.Itoa(proxyPort)
	upstream := "127.0.0.1:15740"
	proxy, err := tc.CreateProxy("cam", listen, upstream)
	require.NoError(t, err)
	defer func() { _ = proxy.Delete() }()

	dialProxy := func(c context.Context) (*ptpip.Conn, *ptp.Client, error) {
		conn, err := ptpip.Dial(c, listen, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithIOTimeout(15*time.Second))
		if err != nil {
			return nil, nil, err
		}
		cli := ptp.NewClient(conn)
		octx, oc := context.WithTimeout(c, 15*time.Second)
		err = canon.OpenSession(octx, cli, canon.SessionOpts{})
		oc()
		if err != nil {
			_ = conn.Close()
			return nil, nil, err
		}
		return conn, cli, nil
	}
	findHandle := func(cli *ptp.Client) (uint32, ptp.ObjectInfo) {
		sids, err := cli.GetStorageIDs(ctx)
		require.NoError(t, err)
		hs, err := cli.AllObjectHandles(ctx, sids[0])
		require.NoError(t, err)
		for _, h := range hs {
			inf, err := cli.GetObjectInfo(ctx, h)
			require.NoError(t, err)
			if inf.Filename == "IMG_7777.CR2" {
				return h, *inf
			}
		}
		t.Fatal("target file handle missing")
		return 0, ptp.ObjectInfo{}
	}

	// 1. Bandwidth shaping at 2500 KB/s (~2.5 MB/s camera Wi-Fi speed).
	_, err = proxy.AddToxic("bw", "bandwidth", "downstream", 1.0, toxiproxy.Attributes{"rate": int64(2500)})
	require.NoError(t, err)
	connB, cliB, berr := dialProxy(ctx)
	require.NoError(t, berr)
	h, inf := findHandle(cliB)
	dirB := t.TempDir()
	start := time.Now()
	resB, err := transfer.DownloadFile(ctx, cliB, transfer.Task{
		Handle: h, Info: inf, Dir: dirB, TargetRel: "IMG_7777.CR2", CameraName: "6d2",
	}, transfer.DefaultChunkSize, nil)
	elapsed := time.Since(start)
	_ = connB.Close()
	require.NoError(t, err)
	gotB, err := os.ReadFile(resB.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(gotB, raw))
	require.Greater(t, elapsed, 700*time.Millisecond, "bandwidth toxic rate=2500 KB/s did not slow 4 MiB download (%s)", elapsed)
	_ = proxy.RemoveToxic("bw")

	// 2. limit_data exact-byte cuts across retries: .part resume must be byte-exact and monotonically grow.
	rng := rand.New(rand.NewPCG(42, 99))
	cutDir := t.TempDir()
	const cutChunk = uint32(256 * 1024)
	attempt := 0
	var lastRes *transfer.Result
	var prevPartial int64
	for lastRes == nil {
		attempt++
		require.LessOrEqual(t, attempt, 80, "too many fault retries without completing download")
		_ = proxy.RemoveToxic("cut")

		c, cli, derr := dialProxy(ctx)
		if derr != nil {
			t.Logf("attempt %d dial retry after link close: %v", attempt, derr)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		h, inf = findHandle(cli)
		cut := int64(300_000 + rng.IntN(900_000)) // always >= one 256 KiB chunk so verified progress grows.
		_, aerr := proxy.AddToxic("cut", "limit_data", "downstream", 1.0, toxiproxy.Attributes{"bytes": cut})
		require.NoError(t, aerr)

		res, derr := transfer.DownloadFile(ctx, cli, transfer.Task{
			Handle: h, Info: inf, Dir: cutDir, TargetRel: "IMG_7777.CR2", CameraName: "6d2",
		}, cutChunk, nil)
		_ = c.Close()
		_ = proxy.RemoveToxic("cut")
		if derr != nil {
			pSz := partialBytesOnDisk(cutDir)
			require.GreaterOrEqual(t, pSz, prevPartial, ".part lost verified chunk progress")
			require.Greater(t, pSz, prevPartial, "cut smaller than one chunk despite bounds")
			prevPartial = pSz
			continue
		}
		lastRes = res
	}
	_ = proxy.RemoveToxic("cut")
	gotCut, err := os.ReadFile(lastRes.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(gotCut, raw), "resumed file after %d cuts is not byte-identical", attempt)
	require.Greater(t, attempt, 1, "expected at least one injected drop to interrupt a transfer")
	t.Logf("completed byte-exact download after %d injected mid-transfer cuts", attempt-1)

	// 3. reset_peer toxic mid-transfer then clean recovery.
	dirR := t.TempDir()
	cr, clr, rerr := dialProxy(ctx)
	require.NoError(t, rerr)
	hr, infr := findHandle(clr)
	_, err = proxy.AddToxic("rst", "reset_peer", "downstream", 1.0, toxiproxy.Attributes{"timeout": 300})
	require.NoError(t, err)
	_, err = transfer.DownloadFile(ctx, clr, transfer.Task{
		Handle: hr, Info: infr, Dir: dirR, TargetRel: "IMG_7777.CR2",
	}, transfer.DefaultChunkSize, nil)
	_ = cr.Close()
	require.Error(t, err, "reset_peer should break download")
	_ = proxy.RemoveToxic("rst")

	// Clean retry on fresh session (fresh TCP proxy links have fresh reset_peer counters once removed).
	var resR *transfer.Result
	for k := 0; k < 8; k++ {
		c2, cli2, derr := dialProxy(ctx)
		if derr != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		resR, err = transfer.DownloadFile(ctx, cli2, transfer.Task{
			Handle: hr, Info: infr, Dir: dirR, TargetRel: "IMG_7777.CR2",
		}, transfer.DefaultChunkSize, nil)
		_ = c2.Close()
		if err == nil {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	require.NoError(t, err, "clean retry after removing reset_peer failed")
	require.NotNil(t, resR)
	gotR, _ := os.ReadFile(resR.FinalPath)
	require.True(t, bytes.Equal(gotR, raw))

	// 4. Wireshark tshark dissection on pcap if tcpdump/tshark capture permitted.
	checkTsharkDissection(t, bin)
}

func partialBytesOnDisk(dir string) int64 {
	var total int64
	files, err := os.ReadDir(filepath.Join(dir, ".ptpdrop-partial"))
	if err != nil {
		return 0
	}
	for _, f := range files {
		if info, ierr := f.Info(); ierr == nil {
			total += info.Size()
		}
	}
	return total
}

func checkTsharkDissection(t *testing.T, fakeCamBin string) {
	t.Helper()
	tsharkPath, err := exec.LookPath("tshark")
	require.NoError(t, err)
	tcpdumpPath, err := exec.LookPath("tcpdump")
	require.NoError(t, err)

	fixDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(fixDir, "P.JPG"), bytes.Repeat([]byte{0x5a}, 8192), 0o644))
	camAddr := "127.0.0.77:15740"
	startFakeCameraProc(t, fakeCamBin, camAddr, fixDir)

	pcapFile := filepath.Join(t.TempDir(), "ptpip.pcap")
	capCmd := exec.Command(tcpdumpPath, "-i", "lo", "-s", "0", "-c", "40", "-w", pcapFile, "host", "127.0.0.77", "and", "tcp", "port", "15740")
	stderrPipe, err := capCmd.StderrPipe()
	require.NoError(t, err)
	require.NoError(t, capCmd.Start())

	ready := make(chan struct{}, 1)
	var capMu sync.Mutex
	var capLines []string
	capSnapshot := func() []string {
		capMu.Lock()
		defer capMu.Unlock()
		return append([]string(nil), capLines...)
	}
	go func() {
		sc := bufio.NewScanner(stderrPipe)
		for sc.Scan() {
			line := sc.Text()
			capMu.Lock()
			capLines = append(capLines, line)
			capMu.Unlock()
			if strings.Contains(line, "listening on") {
				select {
				case ready <- struct{}{}:
				default:
				}
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		_ = capCmd.Process.Kill()
		t.Fatalf("tcpdump did not report listening: %v", capSnapshot())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	conn, derr := ptpip.Dial(ctx, camAddr, ptpip.WithGUID(canon.DefaultGUID))
	require.NoError(t, derr, "dial dedicated capture camera: %v", derr)
	cli := ptp.NewClient(conn)
	require.NoError(t, canon.OpenSession(ctx, cli, canon.SessionOpts{}))
	sids, err := cli.GetStorageIDs(ctx)
	require.NoError(t, err)
	hs, err := cli.AllObjectHandles(ctx, sids[0])
	require.NoError(t, err)
	for _, h := range hs {
		inf, gerr := cli.GetObjectInfo(ctx, h)
		if gerr == nil && !inf.IsFolder() {
			var buf bytes.Buffer
			_, _ = cli.GetPartialObject(ctx, h, 0, 4096, &buf)
		}
	}
	_ = cli.CloseSession(ctx)
	_ = conn.Close()
	cancel()

	waitCh := make(chan error, 1)
	go func() { waitCh <- capCmd.Wait() }()
	select {
	case werr := <-waitCh:
		require.NoError(t, werr, "tcpdump exited with error")
	case <-time.After(20 * time.Second):
		_ = capCmd.Process.Kill()
		t.Fatalf("tcpdump did not capture 40 packets within 20s; stderr: %v", capSnapshot())
	}

	mal := exec.Command(tsharkPath, "-r", pcapFile, "-Y", "_ws.malformed", "-T", "fields", "-e", "frame.number")
	var malOut, malErr bytes.Buffer
	mal.Stdout = &malOut
	mal.Stderr = &malErr
	require.NoError(t, mal.Run(), "tshark failed: %s", malErr.String())
	require.Empty(t, strings.TrimSpace(malOut.String()), "Wireshark reported malformed PTP/IP frames: %s", malOut.String())

	okFrames := exec.Command(tsharkPath, "-r", pcapFile, "-Y", "ptpip", "-T", "fields", "-e", "frame.number")
	var okOut, okErr bytes.Buffer
	okFrames.Stdout = &okOut
	okFrames.Stderr = &okErr
	require.NoError(t, okFrames.Run(), "tshark ptpip dissection failed: %s", okErr.String())
	okText := strings.TrimSpace(okOut.String())
	lines := 0
	if okText != "" {
		lines = len(strings.Split(okText, "\n"))
	}
	require.GreaterOrEqual(t, lines, 8, "expected many PTP/IP frames dissected by Wireshark, got %d (tcpdump stderr: %v)", lines, capSnapshot())
	t.Logf("Wireshark dissected %d PTP/IP frames with zero malformed packets", lines)
}
