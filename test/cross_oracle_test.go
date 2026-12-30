package test

import (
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
	var out bytes.Buffer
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
	var tlog bytes.Buffer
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

	dialProxy := func(c context.Context) (*ptpip.Conn, *ptp.Client) {
		conn, err := ptpip.Dial(c, listen, ptpip.WithGUID(canon.DefaultGUID))
		require.NoError(t, err)
		cli := ptp.NewClient(conn)
		require.NoError(t, canon.OpenSession(c, cli, canon.SessionOpts{}))
		return conn, cli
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

	// 1. Bandwidth shaping at 2500 KB/s (~2.5 MB/s camera Wi-Fi speed): verify byte-exact and non-instant speed.
	_, err = proxy.AddToxic("bw", "bandwidth", "downstream", 1.0, toxiproxy.Attributes{"rate": int64(2500)})
	require.NoError(t, err)
	connB, cliB := dialProxy(ctx)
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

	// 2. limit_data exact-byte cuts (reset_peer too) across retries: .part resume must be byte-exact.
	rng := rand.New(rand.NewPCG(42, 99))
	cutDir := t.TempDir()
	attempt := 0
	var lastRes *transfer.Result
	for lastRes == nil {
		attempt++
		require.LessOrEqual(t, attempt, 25, "too many fault retries without completing download")
		cut := int64(200_000 + rng.IntN(len(raw)-600_000))
		_ = proxy.RemoveToxic("cut")
		_, err := proxy.AddToxic("cut", "limit_data", "downstream", 1.0, toxiproxy.Attributes{"bytes": cut})
		require.NoError(t, err)

		c, cli := dialProxy(ctx)
		h, inf = findHandle(cli)
		res, derr := transfer.DownloadFile(ctx, cli, transfer.Task{
			Handle: h, Info: inf, Dir: cutDir, TargetRel: "IMG_7777.CR2", CameraName: "6d2",
		}, transfer.DefaultChunkSize, nil)
		_ = c.Close()
		if derr != nil {
			t.Logf("attempt %d: cut at %d bytes produced expected error (%v); partial preserved", attempt, cut, derr)
			continue
		}
		lastRes = res
	}
	_ = proxy.RemoveToxic("cut")
	gotCut, err := os.ReadFile(lastRes.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(gotCut, raw), "resumed file after %d cuts is not byte-identical", attempt)
	require.Greater(t, attempt, 1, "expected at least one injected drop to actually interrupt a transfer")

	// 3. reset_peer toxic mid-transfer then clean recovery.
	_, err = proxy.AddToxic("rst", "reset_peer", "downstream", 1.0, toxiproxy.Attributes{"timeout": 0})
	require.NoError(t, err)
	dirR := t.TempDir()
	c, cli := dialProxy(ctx)
	h, inf = findHandle(cli)
	_, err = transfer.DownloadFile(ctx, cli, transfer.Task{
		Handle: h, Info: inf, Dir: dirR, TargetRel: "IMG_7777.CR2",
	}, transfer.DefaultChunkSize, nil)
	_ = c.Close()
	require.Error(t, err, "reset_peer should break download")
	_ = proxy.RemoveToxic("rst")

	c2, cli2 := dialProxy(ctx)
	defer func() { _ = c2.Close() }()
	resR, err := transfer.DownloadFile(ctx, cli2, transfer.Task{
		Handle: h, Info: inf, Dir: dirR, TargetRel: "IMG_7777.CR2",
	}, transfer.DefaultChunkSize, nil)
	require.NoError(t, err)
	gotR, _ := os.ReadFile(resR.FinalPath)
	require.True(t, bytes.Equal(gotR, raw))

	// 4. Wireshark tshark dissection on pcap if tcpdump/tshark capture permitted.
	checkTsharkDissection(t, proxyPort)
}

func checkTsharkDissection(t *testing.T, port int) {
	t.Helper()
	tsharkPath, err := exec.LookPath("tshark")
	if err != nil {
		t.Log("tshark not installed; skipping pcap dissection check")
		return
	}
	tcpdumpPath, err := exec.LookPath("tcpdump")
	if err != nil {
		t.Log("tcpdump not installed; skipping pcap dissection check")
		return
	}
	pcapFile := filepath.Join(t.TempDir(), "ptpip.pcap")
	capCmd := exec.Command(tcpdumpPath, "-i", "lo", "-s", "160", "-U", "-w", pcapFile, "tcp", "port", strconv.Itoa(port))
	if err := capCmd.Start(); err != nil {
		t.Logf("tcpdump start failed: %v; skipping", err)
		return
	}
	time.Sleep(400 * time.Millisecond)

	// Generate client traffic through proxy during capture.
	conn, err := ptpip.Dial(context.Background(), "127.0.0.1:"+strconv.Itoa(port), ptpip.WithGUID(canon.DefaultGUID))
	if err == nil {
		cli := ptp.NewClient(conn)
		cctx, cc := context.WithTimeout(context.Background(), 10*time.Second)
		_ = canon.OpenSession(cctx, cli, canon.SessionOpts{})
		sids, _ := cli.GetStorageIDs(cctx)
		if len(sids) > 0 {
			_, _ = cli.AllObjectHandles(cctx, sids[0])
		}
		cc()
		_ = conn.Close()
	}
	time.Sleep(400 * time.Millisecond)
	_ = capCmd.Process.Kill()
	_ = capCmd.Wait()

	if fi, err := os.Stat(pcapFile); err != nil || fi.Size() == 0 {
		t.Logf("no pcap captured (likely missing capture caps in rootless container); skipping")
		return
	}
	mal := exec.Command(tsharkPath, "-r", pcapFile, "-Y", "_ws.malformed")
	mout, err := mal.CombinedOutput()
	require.NoError(t, err, "tshark failed: %s", string(mout))
	require.Empty(t, strings.TrimSpace(string(mout)), "Wireshark reported malformed PTP/IP frames:\n%s", string(mout))

	okFrames := exec.Command(tsharkPath, "-r", pcapFile, "-Y", "ptpip")
	fo, err := okFrames.CombinedOutput()
	require.NoError(t, err)
	require.NotEmpty(t, strings.TrimSpace(string(fo)), "expected Wireshark to dissect PTP/IP frames")
	t.Logf("Wireshark dissected %d lines of PTP/IP frames with zero malformed packets", len(strings.Split(strings.TrimSpace(string(fo)), "\n")))
}
