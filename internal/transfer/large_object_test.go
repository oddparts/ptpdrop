package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type fakeObjectTransport struct {
	payload []byte
	writeN  int
	execErr error
	calls   []uint16
}

func (f *fakeObjectTransport) Exec(_ context.Context, op uint16, _ []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	f.calls = append(f.calls, op)
	limit := len(f.payload)
	if f.writeN > 0 && f.writeN < limit {
		limit = f.writeN
	}
	if limit > 0 {
		_, _ = dst.Write(f.payload[:limit])
	}
	if f.execErr != nil {
		return nil, f.execErr
	}
	return nil, nil
}

func TestDefaultWholeObjectThresholdIsMaxUint32(t *testing.T) {
	require.Equal(t, uint64(math.MaxUint32), wholeObjectThreshold)
}

func TestLargeObjectStreamsWholeObjectWithoutGetPartialObject(t *testing.T) {
	old := wholeObjectThreshold
	wholeObjectThreshold = 4096
	defer func() { wholeObjectThreshold = old }()

	payload := bytes.Repeat([]byte{0x7c}, 20*1024)
	tr := &fakeObjectTransport{payload: payload}
	cli := ptp.NewClient(tr)
	dir := t.TempDir()

	res, err := DownloadFile(t.Context(), cli, Task{
		Handle: 12, Info: ptp.ObjectInfo{Size: uint64(len(payload)), Filename: "BIG.MP4"},
		Dir: dir, TargetRel: "BIG.MP4",
	}, DefaultChunkSize, nil)
	require.NoError(t, err)
	require.Equal(t, []uint16{ptp.OpGetObject}, tr.calls, "must use whole-object GetObject, never wrapping PartialObject offsets")

	got, err := os.ReadFile(res.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(payload, got))
}

func TestLargeObjectStreamFailureAndShortWriteNeverCommit(t *testing.T) {
	old := wholeObjectThreshold
	wholeObjectThreshold = 4096
	defer func() { wholeObjectThreshold = old }()

	payload := bytes.Repeat([]byte{0x55}, 16*1024)

	// Mid-stream failure preserves a verified prefix but never commits a final file.
	dir1 := t.TempDir()
	tr1 := &fakeObjectTransport{payload: payload, writeN: 6000, execErr: errors.New("link dropped")}
	_, err := DownloadFile(t.Context(), ptp.NewClient(tr1), Task{
		Handle: 1, Info: ptp.ObjectInfo{Size: uint64(len(payload)), Filename: "V.MP4"}, Dir: dir1, TargetRel: "V.MP4",
	}, DefaultChunkSize, nil)
	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(dir1, "V.MP4"))
	require.True(t, os.IsNotExist(statErr))
	entries, rerr := os.ReadDir(filepath.Join(dir1, partialDirName))
	require.NoError(t, rerr)
	require.Len(t, entries, 2)
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".part" {
			continue
		}
		fi, ferr := e.Info()
		require.NoError(t, ferr)
		require.EqualValues(t, 6000, fi.Size(), "failed stream preserves the journaled prefix")
	}

	// Clean transport that writes wrong byte count must also refuse to commit.
	dir2 := t.TempDir()
	tr2 := &fakeObjectTransport{payload: payload, writeN: 8000}
	_, err = DownloadFile(t.Context(), ptp.NewClient(tr2), Task{
		Handle: 1, Info: ptp.ObjectInfo{Size: uint64(len(payload)), Filename: "V.MP4"}, Dir: dir2, TargetRel: "V.MP4",
	}, DefaultChunkSize, nil)
	require.Error(t, err)
	_, statErr = os.Stat(filepath.Join(dir2, "V.MP4"))
	require.True(t, os.IsNotExist(statErr))
}
