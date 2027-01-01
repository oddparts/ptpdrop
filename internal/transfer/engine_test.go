package transfer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func TestDownloadResumeAndCollision(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	raw := make([]byte, 3*1024*1024+777)
	for i := range raw {
		raw[i] = byte((i * 7) & 0xff)
	}
	mt := time.Date(2026, 12, 29, 14, 30, 22, 0, time.Local)
	sim := ptpsim.New(ptpsim.Config{Model: "Canon EOS 6D Mark II"})
	addr, err := sim.Start("127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = sim.Close() }()
	sim.AddFile("IMG_1000.CR2", raw, mt)

	connect := func() (*ptpip.Conn, *ptp.Client) {
		conn, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID))
		require.NoError(t, err)
		cli := ptp.NewClient(conn)
		require.NoError(t, canon.OpenSession(ctx, cli, canon.SessionOpts{}))
		return conn, cli
	}
	getInfo := func(cli *ptp.Client) (uint32, ptp.ObjectInfo) {
		sids, err := cli.GetStorageIDs(ctx)
		require.NoError(t, err)
		hs, err := cli.AllObjectHandles(ctx, sids[0])
		require.NoError(t, err)
		for _, h := range hs {
			inf, err := cli.GetObjectInfo(ctx, h)
			require.NoError(t, err)
			if !inf.IsFolder() && inf.Filename == "IMG_1000.CR2" {
				return h, *inf
			}
		}
		t.Fatal("file handle not found")
		return 0, ptp.ObjectInfo{}
	}

	// Fail inside the second chunk: only the first complete chunk is journaled.
	sim.DropPartialAtOffset(DefaultChunkSize, 400000)
	c1, cli1 := connect()
	h, inf := getInfo(cli1)
	dir := t.TempDir()
	_, err = DownloadFile(ctx, cli1, Task{
		Handle: h, Info: inf, Dir: dir, TargetRel: "IMG_1000.CR2", CameraName: "6d2",
	}, DefaultChunkSize, nil)
	require.Error(t, err)
	_ = c1.Close()

	partialDir := filepath.Join(dir, partialDirName)
	pfiles, err := os.ReadDir(partialDir)
	require.NoError(t, err)
	require.Len(t, pfiles, 2)
	var partName string
	for _, entry := range pfiles {
		if filepath.Ext(entry.Name()) == ".part" {
			partName = entry.Name()
		}
	}
	require.NotEmpty(t, partName)
	pfi, err := os.Stat(filepath.Join(partialDir, partName))
	require.NoError(t, err)
	require.EqualValues(t, DefaultChunkSize, pfi.Size(), "partial file must hold only complete verified chunks")

	// Resume on fresh session completes exact bytes with capture mtime.
	c2, cli2 := connect()
	defer func() { _ = c2.Close() }()
	res, err := DownloadFile(ctx, cli2, Task{
		Handle: h, Info: inf, Dir: dir, TargetRel: "IMG_1000.CR2", CameraName: "6d2",
	}, DefaultChunkSize, nil)
	require.NoError(t, err)
	require.False(t, res.AlreadyExisted)
	got, err := os.ReadFile(res.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(got, raw))
	fi, err := os.Stat(res.FinalPath)
	require.NoError(t, err)
	require.WithinDuration(t, mt, fi.ModTime(), 2*time.Second)

	// Empty partial dir after successful rename (no orphan .part).
	leftover, _ := os.ReadDir(partialDir)
	require.Empty(t, leftover)

	// Third call sees identical-size final file and skips network pull.
	resAgain, err := DownloadFile(ctx, cli2, Task{
		Handle: h, Info: inf, Dir: dir, TargetRel: "IMG_1000.CR2", CameraName: "6d2",
	}, DefaultChunkSize, nil)
	require.NoError(t, err)
	require.True(t, resAgain.AlreadyExisted)

	// Collision with pre-existing different-size file writes suffixed file without overwriting.
	colDir := t.TempDir()
	preExisting := []byte("KEEP-ME-DO-NOT-OVERWRITE")
	require.NoError(t, os.WriteFile(filepath.Join(colDir, "IMG_1000.CR2"), preExisting, 0o644))
	resCol, err := DownloadFile(ctx, cli2, Task{
		Handle: h, Info: inf, Dir: colDir, TargetRel: "IMG_1000.CR2", CameraName: "6d2",
	}, DefaultChunkSize, nil)
	require.NoError(t, err)
	require.NotEqual(t, filepath.Join(colDir, "IMG_1000.CR2"), resCol.FinalPath)
	kept, err := os.ReadFile(filepath.Join(colDir, "IMG_1000.CR2"))
	require.NoError(t, err)
	require.True(t, bytes.Equal(kept, preExisting))
}

func TestCheckMountGuards(t *testing.T) {
	require.Error(t, CheckMount("/nonexistent-path-xyz", ""))
	require.Error(t, CheckMount("/", "/"), "same device as reference root must be rejected")
}
