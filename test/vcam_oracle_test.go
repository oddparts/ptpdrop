package test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/internal/transfer"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// vcam binds TCP 15740 (hex 3D7C) and serves one client connection per process.
const vcamOracleAddr = "127.0.0.1:15740"

// vcamOraclePortListening checks kernel listen sockets without connecting (a probe connect steals accept).
func vcamOraclePortListening() bool {
	wantPort := fmt.Sprintf("%04X", ptpip.DefaultPort)
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 4 {
				continue
			}
			_, port, ok := strings.Cut(fields[1], ":")
			if ok && strings.EqualFold(port, wantPort) && strings.EqualFold(fields[3], "0A") {
				return true
			}
		}
	}
	return false
}

func startVCAMOracle(t *testing.T, model, fsDir string) func() {
	t.Helper()
	require.Eventually(t, func() bool { return !vcamOraclePortListening() }, 10*time.Second, 100*time.Millisecond,
		"port 15740 still bound before starting %s", model)

	logPath := filepath.Join(t.TempDir(), model+"-vcam.log")
	logFile, err := os.Create(logPath)
	require.NoError(t, err)

	cmd := exec.Command("vcam", model, "tcp", "--fs", fsDir)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	require.NoError(t, cmd.Start(), "starting vcam %s", model)

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = cmd.Process.Kill()
		<-done
		_ = logFile.Close()
	}
	t.Cleanup(stop)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			stopped = true
			b, _ := os.ReadFile(logPath)
			_ = logFile.Close()
			t.Fatalf("vcam %s exited early: %v: %s", model, cmd.ProcessState, string(b))
		default:
		}
		if vcamOraclePortListening() {
			return stop
		}
		time.Sleep(100 * time.Millisecond)
	}
	b, _ := os.ReadFile(logPath)
	stop()
	t.Fatalf("vcam %s did not listen on 15740: %s", model, string(b))
	return nil
}

func writeVCAMFixtures(t *testing.T) (string, map[string][]byte) {
	t.Helper()
	dir := t.TempDir()
	files := map[string]int{
		"IMG_1001.JPG": 1_300_123,
		"IMG_1002.CR2": 5_200_456,
		"IMG_1003.JPG": 2_700_789,
		"MVI_1004.MP4": 4_500_001,
	}
	want := make(map[string][]byte, len(files))
	for name, sz := range files {
		data := make([]byte, sz)
		for i := range data {
			data[i] = byte((i*31 + len(name)) % 253)
		}
		want[name] = data
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o644))
	}
	return dir, want
}

func TestCrossOracleVCAMStep0Airnef(t *testing.T) {
	if os.Getenv("PTPDROP_CROSS_ORACLE") != "1" {
		t.Skip("set PTPDROP_CROSS_ORACLE=1 to run cross-implementation oracle tests")
	}
	airnefSrc := os.Getenv("PTPDROP_AIRNEF_DIR")
	if airnefSrc == "" {
		airnefSrc = "/opt/airnef"
	}

	// Stock vcam needs no airnef flag changes once it answers CIPA ProbeRequest; airnef exits 0 even
	// on a probe timeout (airnefcmd.py retry loop), so byte-exact output checks are the real gate.
	for _, model := range []string{"canon_5d3", "canon_g7x3"} {
		t.Run(model, func(t *testing.T) {
			fsDir, originals := writeVCAMFixtures(t)
			outDir := filepath.Join(t.TempDir(), "airnef-out")
			require.NoError(t, os.MkdirAll(outDir, 0o755))
			stop := startVCAMOracle(t, model, fsDir)
			defer stop()

			work := filepath.Join(t.TempDir(), "airnef-work")
			require.NoError(t, os.CopyFS(work, os.DirFS(airnefSrc)))
			_ = os.Remove(filepath.Join(work, "six.py"))

			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()
			args := []string{
				filepath.Join(work, "airnefcmd.py"),
				"--ipaddress", "127.0.0.1",
				"--action", "getfiles",
				"--cameratransferlist", "ignore",
				"--maxclockdeltabeforesync", "disablesync",
				"--camerasleepwhendone", "no",
				"--extlist", "JPG", "CR2", "MP4",
				"--ifexists", "skip",
				"--downloadhistory", "ignore",
				"--suppressdupconnecterrmsgs", "yes",
				"--retrycount", "1",
				"--retrydelaysecs", "1",
				"--outputdir", outDir,
			}
			cmd := exec.CommandContext(ctx, "python3", args...)
			cmd.Env = append(os.Environ(), "PYTHONUNBUFFERED=1")
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "airnefcmd.py failed against %s:\n%s", model, string(out))

			for name, want := range originals {
				got, rerr := os.ReadFile(filepath.Join(outDir, name))
				require.NoError(t, rerr, "airnef missing %s against %s; airnef output:\n%s", name, model, string(out))
				require.True(t, bytes.Equal(got, want), "airnef bytes mismatch for %s on %s", name, model)
			}
			entries, rerr := os.ReadDir(outDir)
			require.NoError(t, rerr)
			require.Len(t, entries, len(originals), "unexpected extra airnef output files")
		})
	}
}

func TestCrossOracleVCAMClient(t *testing.T) {
	if os.Getenv("PTPDROP_CROSS_ORACLE") != "1" {
		t.Skip("set PTPDROP_CROSS_ORACLE=1 to run cross-implementation oracle tests")
	}

	for _, model := range []string{"canon_5d3", "canon_g7x3"} {
		t.Run(model+"/ptp_client_download", func(t *testing.T) {
			fsDir, originals := writeVCAMFixtures(t)
			outDir := t.TempDir()
			stop := startVCAMOracle(t, model, fsDir)
			defer stop()

			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			conn, err := ptpip.Dial(ctx, vcamOracleAddr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithIOTimeout(15*time.Second))
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()

			cli := ptp.NewClient(conn)
			require.NoError(t, canon.OpenSession(ctx, cli, canon.SessionOpts{}))
			// Keepalive probe after handshake must also round-trip on the event channel.
			require.NoError(t, conn.Probe(ctx))

			sids, err := cli.GetStorageIDs(ctx)
			require.NoError(t, err)
			require.NotEmpty(t, sids)
			hs, err := cli.AllObjectHandles(ctx, sids[0])
			require.NoError(t, err)
			infos := make(map[string]ptp.ObjectInfo, len(originals))
			mapHandle := make(map[string]uint32, len(originals))
			for _, h := range hs {
				inf, ierr := cli.GetObjectInfo(ctx, h)
				require.NoError(t, ierr)
				if !inf.IsFolder() {
					infos[inf.Filename] = *inf
					mapHandle[inf.Filename] = h
				}
			}

			for name, want := range originals {
				inf, ok := infos[name]
				require.True(t, ok, "handle missing on %s for %s", model, name)
				res, derr := transfer.DownloadFile(ctx, cli, transfer.Task{
					Handle:    mapHandle[name],
					Info:      inf,
					Dir:       outDir,
					TargetRel: name,
				}, transfer.DefaultChunkSize, nil)
				require.NoError(t, derr, "DownloadFile %s from %s", name, model)
				got, rerr := os.ReadFile(res.FinalPath)
				require.NoError(t, rerr)
				require.True(t, bytes.Equal(got, want), "ptp client bytes mismatch for %s on %s", name, model)
			}
		})

		t.Run(model+"/pull_binary", func(t *testing.T) {
			bin := os.Getenv("PTPDROP_TEST_BIN")
			require.NotEmpty(t, bin, "PTPDROP_TEST_BIN must be set for pull binary oracle")

			fsDir, originals := writeVCAMFixtures(t)
			// pull checks destination mount device differs from /, so use pickStorageTestRoot.
			rootDir := pickStorageTestRoot(t)
			t.Cleanup(func() { _ = os.RemoveAll(rootDir) })
			dir := filepath.Join(rootDir, "photos")
			require.NoError(t, os.MkdirAll(dir, 0o775))
			stop := startVCAMOracle(t, model, fsDir)
			defer stop()

			cfgPath := filepath.Join(rootDir, "config.toml")
			camName := "vcam" + model
			toml := fmt.Sprintf(`
state_dir = %q
[web]
listen = %q
[[cameras]]
name = %q
ip = "127.0.0.1"
dir = %q
extensions = [".CR2", ".JPG", ".MP4"]
layout = "flat"
`, filepath.Join(rootDir, "state"), fmt.Sprintf("127.0.0.1:%d", freePort(t)), camName, dir)
			require.NoError(t, os.WriteFile(cfgPath, []byte(toml), 0o644))

			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "pull", "--config", cfgPath, "--camera", camName, "--timeout", "90s")
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "ptpdrop pull failed against %s:\n%s", model, string(out))

			for name, want := range originals {
				got, rerr := os.ReadFile(filepath.Join(dir, name))
				require.NoError(t, rerr, "pull missing %s on %s; pull output:\n%s", name, model, string(out))
				require.True(t, bytes.Equal(got, want), "pull bytes mismatch for %s on %s", name, model)
			}
		})
	}
}
