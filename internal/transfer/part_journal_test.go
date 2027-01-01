package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type pjTestTransport struct {
	data            []byte
	failWhole       bool
	failPartialAt   int64
	partialOffsets  []uint32
	partialSizes    []uint32
	wholeCalls      int
	unsupportedPart bool
	onCall          func()
}

func (tr *pjTestTransport) Exec(_ context.Context, op uint16, args []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	if tr.onCall != nil {
		tr.onCall()
		tr.onCall = nil
	}
	switch op {
	case ptp.OpGetObject:
		tr.wholeCalls++
		if tr.failWhole {
			_, _ = dst.Write(tr.data[:5<<20])
			return nil, errors.New("link dropped")
		}
		_, err := dst.Write(tr.data)
		return nil, err
	case ptp.OpGetPartialObject:
		offset, size := args[1], args[2]
		tr.partialOffsets = append(tr.partialOffsets, offset)
		tr.partialSizes = append(tr.partialSizes, size)
		if tr.unsupportedPart {
			return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespOperationNotSupported}
		}
		if int64(offset) == tr.failPartialAt {
			_, _ = dst.Write(tr.data[int(offset) : int(offset)+int(size)/2])
			return nil, errors.New("link dropped")
		}
		end := min(int(offset)+int(size), len(tr.data))
		_, err := dst.Write(tr.data[int(offset):end])
		return nil, err
	default:
		return nil, errors.New("unexpected operation")
	}
}

func pjTestTask(dir string, size int) Task {
	return Task{Handle: 9, Info: ptp.ObjectInfo{
		Filename: "FILE.JPG", Size: uint64(size),
		CaptureDateRaw: "20261229T143022", ModificationDateRaw: "20261229T143022",
	}, Dir: dir, TargetRel: "FILE.JPG"}
}

func pjTestPart(t *testing.T, dir string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, partialDirName, "*.part"))
	require.NoError(t, err)
	require.Len(t, paths, 1)
	return paths[0]
}

func pjTestResult(t *testing.T, result *Result, payload []byte) {
	t.Helper()
	got, err := os.ReadFile(result.FinalPath)
	require.NoError(t, err)
	require.Equal(t, len(payload), len(got))
	sum := sha256.Sum256(payload)
	require.Equal(t, hex.EncodeToString(sum[:]), result.SHA256)
	require.Equal(t, hex.EncodeToString(sum[:]), hex.EncodeToString(pjTestHash(got)))
}

func pjTestHash(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

func TestResumeJournalRejectsCorruptedPartPrefix(t *testing.T) {
	data := bytes.Repeat([]byte("correct data"), 30_000)
	task := pjTestTask(t.TempDir(), len(data))
	tr := &pjTestTransport{data: data, failPartialAt: int64(DefaultChunkSize)}
	_, err := DownloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil)
	require.Error(t, err)
	part := pjTestPart(t, task.Dir)
	written, ok := loadVerifiedPart(part, task)
	require.True(t, ok)
	require.EqualValues(t, DefaultChunkSize, written)
	f, err := os.OpenFile(part, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteAt([]byte("broken"), 0)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	run := &pjTestTransport{data: data, failPartialAt: -1}
	res, err := DownloadFile(t.Context(), ptp.NewClient(run), task, 0, nil)
	require.NoError(t, err)
	require.Equal(t, uint32(0), run.partialOffsets[0])
	pjTestResult(t, res, data)
}

func TestResumeJournalRejectsForeignIdentity(t *testing.T) {
	for _, change := range []string{"handle", "size", "capture"} {
		t.Run(change, func(t *testing.T) {
			data := bytes.Repeat([]byte("new data"), 40_000)
			task := pjTestTask(t.TempDir(), len(data))
			tr := &pjTestTransport{data: data, failPartialAt: int64(DefaultChunkSize)}
			_, err := DownloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil)
			require.Error(t, err)
			switch change {
			case "handle":
				task.Handle++
			case "size":
				data = append(data, 'x')
				task.Info.Size++
			case "capture":
				task.Info.CaptureDateRaw = "20261229T143023"
			}
			run := &pjTestTransport{data: data, failPartialAt: -1}
			res, err := DownloadFile(t.Context(), ptp.NewClient(run), task, 0, nil)
			require.NoError(t, err)
			require.Equal(t, uint32(0), run.partialOffsets[0])
			pjTestResult(t, res, data)
		})
	}
}

func TestResumeJournalRejectsBarePartWithoutJournal(t *testing.T) {
	data := bytes.Repeat([]byte("data"), 40_000)
	task := pjTestTask(t.TempDir(), len(data))
	tr := &pjTestTransport{data: data, failPartialAt: int64(DefaultChunkSize)}
	_, err := DownloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil)
	require.Error(t, err)
	part := pjTestPart(t, task.Dir)
	require.NoError(t, os.Remove(journalPath(part)))
	run := &pjTestTransport{data: data, failPartialAt: -1}
	res, err := DownloadFile(t.Context(), ptp.NewClient(run), task, 0, nil)
	require.NoError(t, err)
	require.Equal(t, uint32(0), run.partialOffsets[0])
	pjTestResult(t, res, data)
}

func TestWholeDefaultCrashResumesFromVerifiedOffset(t *testing.T) {
	data := bytes.Repeat([]byte("streamed data"), 450_000)
	task := pjTestTask(t.TempDir(), len(data))
	task.PreferWhole = true
	tr := &pjTestTransport{data: data, failWhole: true, failPartialAt: -1}
	_, err := DownloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil)
	require.Error(t, err)
	part := pjTestPart(t, task.Dir)
	_, err = os.Stat(filepath.Join(task.Dir, task.TargetRel))
	require.ErrorIs(t, err, os.ErrNotExist)
	written, ok := loadVerifiedPart(part, task)
	require.True(t, ok)
	require.Greater(t, written, int64(0))
	run := &pjTestTransport{data: data, failPartialAt: -1}
	res, err := DownloadFile(t.Context(), ptp.NewClient(run), task, 0, nil)
	require.NoError(t, err)
	require.EqualValues(t, written, run.partialOffsets[0])
	require.Zero(t, run.wholeCalls)
	pjTestResult(t, res, data)
	_, err = os.Stat(journalPath(part))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(journalPath(part) + ".tmp")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestPartialChunkResumeMatchesJournal(t *testing.T) {
	data := bytes.Repeat([]byte("chunk"), 100_000)
	task := pjTestTask(t.TempDir(), len(data))
	tr := &pjTestTransport{data: data, failPartialAt: int64(DefaultChunkSize)}
	_, err := DownloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil)
	require.Error(t, err)
	part := pjTestPart(t, task.Dir)
	written, ok := loadVerifiedPart(part, task)
	require.True(t, ok)
	require.EqualValues(t, DefaultChunkSize, written)
	run := &pjTestTransport{data: data, failPartialAt: -1}
	res, err := DownloadFile(t.Context(), ptp.NewClient(run), task, 0, nil)
	require.NoError(t, err)
	require.EqualValues(t, written, run.partialOffsets[0])
	pjTestResult(t, res, data)
	entries, err := os.ReadDir(filepath.Join(task.Dir, partialDirName))
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestAlreadyExistedChecksMtimeNotJustSize(t *testing.T) {
	data := bytes.Repeat([]byte("new"), 100)
	task := pjTestTask(t.TempDir(), len(data))
	original := bytes.Repeat([]byte("old"), 100)
	path := filepath.Join(task.Dir, task.TargetRel)
	require.NoError(t, os.WriteFile(path, original, 0o644))
	otherTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local)
	require.NoError(t, os.Chtimes(path, otherTime, otherTime))
	candidate := filepath.Join(task.Dir, "FILE-20261229T143022.JPG")
	candidateBytes := bytes.Repeat([]byte("alt"), 100)
	require.NoError(t, os.WriteFile(candidate, candidateBytes, 0o600))
	require.NoError(t, os.Chtimes(candidate, otherTime, otherTime))
	tr := &pjTestTransport{data: data, failPartialAt: -1}
	res, err := DownloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil)
	require.NoError(t, err)
	require.False(t, res.AlreadyExisted)
	require.Equal(t, filepath.Join(task.Dir, "FILE-20261229T143022-2.JPG"), res.FinalPath)
	kept, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, kept)
	kept, err = os.ReadFile(candidate)
	require.NoError(t, err)
	require.Equal(t, candidateBytes, kept)
	pjTestResult(t, res, data)

	tr2 := &pjTestTransport{data: data, failPartialAt: -1}
	res2, err := DownloadFile(t.Context(), ptp.NewClient(tr2), task, 0, nil)
	require.NoError(t, err)
	require.True(t, res2.AlreadyExisted)
	require.Equal(t, res.FinalPath, res2.FinalPath)
	require.Empty(t, tr2.partialOffsets)

	matching := pjTestTask(t.TempDir(), len(data))
	matchingPath := filepath.Join(matching.Dir, matching.TargetRel)
	require.NoError(t, os.WriteFile(matchingPath, data, 0o600))
	capTime, err := matching.Info.CaptureTime(time.Local)
	require.NoError(t, err)
	require.NoError(t, os.Chtimes(matchingPath, capTime, capTime))
	matchTransport := &pjTestTransport{data: data, failPartialAt: -1}
	matched, err := DownloadFile(t.Context(), ptp.NewClient(matchTransport), matching, 0, nil)
	require.NoError(t, err)
	require.True(t, matched.AlreadyExisted)
	require.Equal(t, matchingPath, matched.FinalPath)
	require.Empty(t, matchTransport.partialOffsets)
}

func TestResolveExistingFinalSkipsDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	finalPath := filepath.Join(dir, "FILE.JPG")
	require.NoError(t, os.Symlink("missing-file", finalPath))
	capTime := time.Date(2026, 12, 29, 14, 30, 22, 0, time.Local)
	candidate := filepath.Join(dir, "FILE-20261229T143022.JPG")
	require.NoError(t, os.Symlink("another-missing-file", candidate))
	got, already := resolveExistingFinal(finalPath, 300, capTime)
	require.False(t, already)
	require.Equal(t, filepath.Join(dir, "FILE-20261229T143022-2.JPG"), got)
}

func TestPostDownloadCollisionPreservesConcurrentFile(t *testing.T) {
	data := bytes.Repeat([]byte("new"), 100)
	task := pjTestTask(t.TempDir(), len(data))
	path := filepath.Join(task.Dir, task.TargetRel)
	tr := &pjTestTransport{data: data, failPartialAt: -1}
	tr.onCall = func() {
		err := os.WriteFile(path, bytes.Repeat([]byte("old"), 100), 0o644)
		require.NoError(t, err)
	}
	res, err := DownloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil)
	require.NoError(t, err)
	require.NotEqual(t, path, res.FinalPath)
	kept, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, bytes.Repeat([]byte("old"), 100), kept)
	pjTestResult(t, res, data)
}

func TestDownloadFileClampsExplicitChunkSize(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input uint32
		want  uint32
	}{
		{name: "minimum", input: 1, want: 16 << 10},
		{name: "maximum", input: 8 << 20, want: 4 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Repeat([]byte("x"), 5<<20)
			task := pjTestTask(t.TempDir(), len(data))
			tr := &pjTestTransport{data: data, failPartialAt: -1}
			res, err := DownloadFile(t.Context(), ptp.NewClient(tr), task, tc.input, nil)
			require.NoError(t, err)
			require.Equal(t, tc.want, tr.partialSizes[0])
			pjTestResult(t, res, data)
		})
	}
}

func TestWholeResumeFallsBackWhenPartialUnsupported(t *testing.T) {
	data := bytes.Repeat([]byte("streamed data"), 450_000)
	task := pjTestTask(t.TempDir(), len(data))
	task.PreferWhole = true
	_, err := DownloadFile(t.Context(), ptp.NewClient(&pjTestTransport{data: data, failWhole: true}), task, 0, nil)
	require.Error(t, err)
	run := &pjTestTransport{data: data, unsupportedPart: true}
	res, err := DownloadFile(t.Context(), ptp.NewClient(run), task, 0, nil)
	require.NoError(t, err)
	require.NotEmpty(t, run.partialOffsets)
	require.Equal(t, 1, run.wholeCalls)
	pjTestResult(t, res, data)
}
