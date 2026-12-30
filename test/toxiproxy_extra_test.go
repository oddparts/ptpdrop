package test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	toxiproxy "github.com/Shopify/toxiproxy/v2/client"
	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/internal/transfer"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func startToxExtraToxiproxy(t *testing.T) *toxiproxy.Client {
	t.Helper()
	toxBin, err := exec.LookPath("toxiproxy-server")
	require.NoError(t, err, "toxiproxy-server binary must be on PATH in test image")
	apiPort := freePort(t)
	cmd := exec.Command(toxBin, "-host", "127.0.0.1", "-port", strconv.Itoa(apiPort))
	var tlog bytes.Buffer
	cmd.Stdout = &tlog
	cmd.Stderr = &tlog
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	tc := toxiproxy.NewClient("http://127.0.0.1:" + strconv.Itoa(apiPort))
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := tc.Proxies(); err == nil {
			return tc
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("toxiproxy API never became ready")
	return nil
}

func startToxExtraCameraArgs(t *testing.T, bin, listenAddr, dir string, extra ...string) {
	t.Helper()
	args := append([]string{"--listen", listenAddr, "--dir", dir, "--model", "Canon EOS 6D Mark II", "--serial", "424242"}, extra...)
	cmd := exec.Command(bin, args...)
	var camLog bytes.Buffer
	cmd.Stdout = &camLog
	cmd.Stderr = &camLog
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		if t.Failed() {
			t.Logf("fake-camera output:\n%s", camLog.String())
		}
	})
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", listenAddr, 300*time.Millisecond)
		if err == nil {
			_ = c.Close()
			time.Sleep(200 * time.Millisecond)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("fake-camera never listened on %s", listenAddr)
}

func dialToxExtra(ctx context.Context, listen string) (*ptpip.Conn, *ptp.Client, error) {
	conn, err := ptpip.Dial(ctx, listen, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithIOTimeout(30*time.Second))
	if err != nil {
		return nil, nil, err
	}
	cli := ptp.NewClient(conn)
	octx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err = canon.OpenSession(octx, cli, canon.SessionOpts{})
	cancel()
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, cli, nil
}

func findToxExtraHandle(t *testing.T, ctx context.Context, cli *ptp.Client, name string) (uint32, ptp.ObjectInfo) {
	t.Helper()
	sids, err := cli.GetStorageIDs(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, sids)
	hs, err := cli.AllObjectHandles(ctx, sids[0])
	require.NoError(t, err)
	for _, h := range hs {
		inf, err := cli.GetObjectInfo(ctx, h)
		require.NoError(t, err)
		if inf.Filename == name {
			return h, *inf
		}
	}
	t.Fatalf("handle for %s not found", name)
	return 0, ptp.ObjectInfo{}
}

func TestCrossOracleToxiproxyLatency(t *testing.T) {
	if os.Getenv("PTPDROP_CROSS_ORACLE") != "1" {
		t.Skip("set PTPDROP_CROSS_ORACLE=1 to run cross-implementation oracle tests")
	}
	bin := os.Getenv("PTPDROP_FAKE_CAMERA_BIN")
	require.NotEmpty(t, bin)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	fixDir := t.TempDir()
	raw := make([]byte, 3*1024*1024+12345)
	for i := range raw {
		raw[i] = byte((i*19 + 7) % 251)
	}
	require.NoError(t, os.WriteFile(filepath.Join(fixDir, "IMG_5555.CR2"), raw, 0o644))
	startFakeCameraProc(t, bin, "127.0.0.73:15740", fixDir)

	tc := startToxExtraToxiproxy(t)
	proxyPort := freePort(t)
	listen := "127.0.0.1:" + strconv.Itoa(proxyPort)
	proxy, err := tc.CreateProxy("cam-lat", listen, "127.0.0.73:15740")
	require.NoError(t, err)
	defer func() { _ = proxy.Delete() }()

	// Baseline download and minimum operation RTT without latency toxic.
	c0, cli0, err := dialToxExtra(ctx, listen)
	require.NoError(t, err)
	h0, inf0 := findToxExtraHandle(t, ctx, cli0, "IMG_5555.CR2")
	baseDir := t.TempDir()
	t0 := time.Now()
	res0, err := transfer.DownloadFile(ctx, cli0, transfer.Task{
		Handle: h0, Info: inf0, Dir: baseDir, TargetRel: "IMG_5555.CR2", CameraName: "6d2",
	}, transfer.DefaultChunkSize, nil)
	baseElapsed := time.Since(t0)
	require.NoError(t, err)
	got0, err := os.ReadFile(res0.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(got0, raw))

	baseRTT := time.Hour
	for i := 0; i < 5; i++ {
		rt0 := time.Now()
		_, err := cli0.GetDeviceInfo(ctx)
		require.NoError(t, err)
		d := time.Since(rt0)
		if d < baseRTT {
			baseRTT = d
		}
	}
	_ = c0.Close()

	_, err = proxy.AddToxic("lat", "latency", "downstream", 1.0, toxiproxy.Attributes{
		"latency": int64(150),
		"jitter":  int64(20),
	})
	require.NoError(t, err)
	defer func() { _ = proxy.RemoveToxic("lat") }()

	c1, cli1, err := dialToxExtra(ctx, listen)
	require.NoError(t, err)
	defer func() { _ = c1.Close() }()
	var latRTT time.Duration
	for i := 0; i < 3; i++ {
		rt0 := time.Now()
		_, err := cli1.GetDeviceInfo(ctx)
		require.NoError(t, err)
		d := time.Since(rt0)
		if i == 0 || d < latRTT {
			latRTT = d
		}
	}
	t.Logf("GetDeviceInfo RTT: baseline=%s with-latency=%s; download baseline=%s", baseRTT, latRTT, baseElapsed)
	require.GreaterOrEqual(t, latRTT-baseRTT, 100*time.Millisecond,
		"latency toxic (latency=150ms) did not measurably add delay (base=%s lat=%s)", baseRTT, latRTT)

	h1, inf1 := findToxExtraHandle(t, ctx, cli1, "IMG_5555.CR2")
	latDir := t.TempDir()
	lt0 := time.Now()
	res1, err := transfer.DownloadFile(ctx, cli1, transfer.Task{
		Handle: h1, Info: inf1, Dir: latDir, TargetRel: "IMG_5555.CR2", CameraName: "6d2",
	}, transfer.DefaultChunkSize, nil)
	latElapsed := time.Since(lt0)
	require.NoError(t, err)
	got1, err := os.ReadFile(res1.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(got1, raw), "download through latency toxic must be byte-exact")
	t.Logf("download through latency toxic: %s (baseline %s)", latElapsed, baseElapsed)
}

func TestCrossOracleToxiproxyAmbiguousEndDataDrop(t *testing.T) {
	if os.Getenv("PTPDROP_CROSS_ORACLE") != "1" {
		t.Skip("set PTPDROP_CROSS_ORACLE=1 to run cross-implementation oracle tests")
	}
	bin := os.Getenv("PTPDROP_FAKE_CAMERA_BIN")
	require.NotEmpty(t, bin)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	fixDir := t.TempDir()
	raw := make([]byte, 2*1024*1024+321)
	for i := range raw {
		raw[i] = byte((i*23 + 3) % 249)
	}
	require.NoError(t, os.WriteFile(filepath.Join(fixDir, "IMG_4242.CR2"), raw, 0o644))

	// Dedicated loopback IP so this server never collides with 127.0.0.1:15740 cameras.
	startToxExtraCameraArgs(t, bin, "127.0.0.79:15740", fixDir, "--drop-before-response")

	tc := startToxExtraToxiproxy(t)
	proxyPort := freePort(t)
	listen := "127.0.0.1:" + strconv.Itoa(proxyPort)
	proxy, err := tc.CreateProxy("cam-ambig", listen, "127.0.0.79:15740")
	require.NoError(t, err)
	defer func() { _ = proxy.Delete() }()

	outDir := t.TempDir()
	finalPath := filepath.Join(outDir, "IMG_4242.CR2")

	// First transfer receives all data + EndData then loses link before OperationResponse.
	c1, cli1, err := dialToxExtra(ctx, listen)
	require.NoError(t, err)
	h1, inf1 := findToxExtraHandle(t, ctx, cli1, "IMG_4242.CR2")
	res1, derr := transfer.DownloadFile(ctx, cli1, transfer.Task{
		Handle: h1, Info: inf1, Dir: outDir, TargetRel: "IMG_4242.CR2", CameraName: "6d2",
	}, transfer.DefaultChunkSize, nil)
	_ = c1.Close()
	require.Error(t, derr, "drop before OperationResponse must fail the first DownloadFile")
	require.Nil(t, res1)
	_, statErr := os.Stat(finalPath)
	require.True(t, errors.Is(statErr, fs.ErrNotExist), "final file must not be committed prematurely (stat err=%v)", statErr)
	// First-piece cut has no confirmed OperationResponse, so verified .part progress must stay 0.
	require.Zero(t, partialBytesOnDisk(outDir), "unconfirmed first piece must not advance verified .part bytes")
	t.Logf("first attempt failed ambiguously after data as expected: %v (partial=%d bytes)", derr, partialBytesOnDisk(outDir))

	// Retry via proxy after removing any stale toxics (none added, ensure clean state anyway).
	_ = proxy.RemoveToxic("ambig")
	var res2 *transfer.Result
	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		c2, cli2, derr2 := dialToxExtra(ctx, listen)
		if derr2 != nil {
			lastErr = derr2
			t.Logf("retry %d dial error: %v", attempt+1, derr2)
			time.Sleep(150 * time.Millisecond)
			continue
		}
		h2, inf2 := findToxExtraHandle(t, ctx, cli2, "IMG_4242.CR2")
		res2, lastErr = transfer.DownloadFile(ctx, cli2, transfer.Task{
			Handle: h2, Info: inf2, Dir: outDir, TargetRel: "IMG_4242.CR2", CameraName: "6d2",
		}, transfer.DefaultChunkSize, nil)
		_ = c2.Close()
		if lastErr == nil {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	require.NoError(t, lastErr, "clean retry through proxy failed")
	require.NotNil(t, res2)
	require.False(t, res2.AlreadyExisted)
	got, err := os.ReadFile(res2.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(got, raw), "retry download must be byte-identical")

	finalCount := 0
	require.NoError(t, filepath.WalkDir(outDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			if filepath.Base(p) == ".ptpdrop-partial" {
				return filepath.SkipDir
			}
			return nil
		}
		finalCount++
		return nil
	}))
	require.Equal(t, 1, finalCount, "exactly one committed final file expected, no duplicates")
}
