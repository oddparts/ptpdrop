package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type retryTestCall struct {
	handle uint32
	offset uint32
	want   uint32
}

type retryTestTransport struct {
	mu           sync.Mutex
	data         []byte
	failOffset   uint32
	failCount    int
	failure      string
	responseCode uint16
	calls        []retryTestCall
	wholeCalls   int
	notify       chan struct{}
}

func (tr *retryTestTransport) Exec(_ context.Context, op uint16, args []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	tr.mu.Lock()
	switch op {
	case ptp.OpGetObject:
		tr.wholeCalls++
		tr.mu.Unlock()
		_, err := dst.Write(tr.data)
		return nil, err
	case ptp.OpGetPartialObject:
		call := retryTestCall{handle: args[0], offset: args[1], want: args[2]}
		tr.calls = append(tr.calls, call)
		fail := call.offset == tr.failOffset && tr.failCount > 0
		if fail {
			tr.failCount--
		}
		tr.mu.Unlock()
		if tr.notify != nil && fail {
			select {
			case tr.notify <- struct{}{}:
			default:
			}
		}
		if fail {
			switch tr.failure {
			case "response":
				return nil, &ptpip.ResponseError{Op: op, Code: tr.responseCode}
			case "short":
				_, err := dst.Write(tr.data[call.offset : call.offset+call.want-5])
				return nil, err
			default:
				_, _ = dst.Write(tr.data[call.offset : call.offset+call.want/2])
				return nil, errors.New("transient link failure")
			}
		}
		_, err := dst.Write(tr.data[call.offset:min(int(call.offset+call.want), len(tr.data))])
		return nil, err
	default:
		tr.mu.Unlock()
		return nil, errors.New("unexpected operation")
	}
}

func (tr *retryTestTransport) snapshot() ([]retryTestCall, int) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]retryTestCall(nil), tr.calls...), tr.wholeCalls
}

func retryTestTask(t *testing.T) (Task, []byte) {
	t.Helper()
	data := make([]byte, 2*int(DefaultChunkSize)+17)
	for i := range data {
		data[i] = byte(i*37 + i/103)
	}
	return Task{Handle: 42, Dir: t.TempDir(), TargetRel: "IMAGE.JPG", Info: ptp.ObjectInfo{
		Filename: "IMAGE.JPG", Size: uint64(len(data)),
		CaptureDateRaw: "20261229T143022", ModificationDateRaw: "20261229T143022",
	}}, data
}

func retryTestPart(t *testing.T, task Task) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(task.Dir, partialDirName, "*.part"))
	require.NoError(t, err)
	require.Len(t, paths, 1)
	return paths[0]
}

func retryTestCompleted(t *testing.T, task Task, data []byte, result *Result) {
	t.Helper()
	got, err := os.ReadFile(result.FinalPath)
	require.NoError(t, err)
	require.Equal(t, data, got)
	sum := sha256.Sum256(data)
	require.Equal(t, hex.EncodeToString(sum[:]), result.SHA256)
	entries, err := os.ReadDir(filepath.Join(task.Dir, partialDirName))
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestChunkRetryRecoversTransientErrors(t *testing.T) {
	task, data := retryTestTask(t)
	tr := &retryTestTransport{data: data, failOffset: DefaultChunkSize, failCount: 2}
	result, err := downloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil, []time.Duration{time.Millisecond, time.Millisecond})
	require.NoError(t, err)
	retryTestCompleted(t, task, data, result)
	calls, _ := tr.snapshot()
	require.Equal(t, []retryTestCall{
		{task.Handle, 0, DefaultChunkSize},
		{task.Handle, DefaultChunkSize, DefaultChunkSize},
		{task.Handle, DefaultChunkSize, DefaultChunkSize},
		{task.Handle, DefaultChunkSize, DefaultChunkSize},
		{task.Handle, 2 * DefaultChunkSize, 17},
	}, calls)
}

func TestChunkRetryRecoversShortReads(t *testing.T) {
	task, data := retryTestTask(t)
	tr := &retryTestTransport{data: data, failOffset: DefaultChunkSize, failCount: 2, failure: "short"}
	result, err := downloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil, []time.Duration{time.Millisecond, time.Millisecond})
	require.NoError(t, err)
	retryTestCompleted(t, task, data, result)
	calls, _ := tr.snapshot()
	require.Len(t, calls, 5)
	require.Equal(t, calls[1], calls[2])
	require.Equal(t, calls[2], calls[3])
}

func TestChunkRetryExhaustsAndKeepsJournalClean(t *testing.T) {
	task, data := retryTestTask(t)
	tr := &retryTestTransport{data: data, failOffset: DefaultChunkSize, failCount: maxChunkAttempts}
	_, err := downloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil, []time.Duration{time.Millisecond, time.Millisecond})
	require.ErrorContains(t, err, "after 3 attempts")
	calls, _ := tr.snapshot()
	require.Len(t, calls, 1+maxChunkAttempts)
	for _, call := range calls[1:] {
		require.Equal(t, retryTestCall{task.Handle, DefaultChunkSize, DefaultChunkSize}, call)
	}
	_, err = os.Stat(filepath.Join(task.Dir, task.TargetRel))
	require.ErrorIs(t, err, os.ErrNotExist)
	part := retryTestPart(t, task)
	info, err := os.Stat(part)
	require.NoError(t, err)
	require.EqualValues(t, DefaultChunkSize, info.Size())
	written, valid := loadVerifiedPart(part, task)
	require.True(t, valid)
	require.EqualValues(t, DefaultChunkSize, written)
	resumed := &retryTestTransport{data: data}
	result, err := downloadFile(t.Context(), ptp.NewClient(resumed), task, 0, nil, []time.Duration{time.Millisecond, time.Millisecond})
	require.NoError(t, err)
	resumeCalls, _ := resumed.snapshot()
	require.Equal(t, retryTestCall{task.Handle, DefaultChunkSize, DefaultChunkSize}, resumeCalls[0])
	retryTestCompleted(t, task, data, result)
}

func TestChunkRetryDoesNotRetryNonRetryableResponse(t *testing.T) {
	task, data := retryTestTask(t)
	seed := &retryTestTransport{data: data, failOffset: DefaultChunkSize, failCount: maxChunkAttempts}
	_, err := downloadFile(t.Context(), ptp.NewClient(seed), task, 0, nil, []time.Duration{time.Millisecond, time.Millisecond})
	require.Error(t, err)
	task.PreferWhole = true
	unsupported := &retryTestTransport{
		data: data, failOffset: DefaultChunkSize, failCount: 1, failure: "response", responseCode: ptp.RespOperationNotSupported,
	}
	result, err := downloadFile(t.Context(), ptp.NewClient(unsupported), task, 0, nil, []time.Duration{time.Millisecond, time.Millisecond})
	require.NoError(t, err)
	calls, wholeCalls := unsupported.snapshot()
	require.Equal(t, []retryTestCall{{task.Handle, DefaultChunkSize, DefaultChunkSize}}, calls)
	require.Equal(t, 1, wholeCalls)
	retryTestCompleted(t, task, data, result)

	for _, code := range []uint16{ptp.RespAccessDenied, ptp.RespInvalidObjectHandle, ptp.RespInvalidParameter} {
		t.Run(fmt.Sprintf("%04x", code), func(t *testing.T) {
			freshTask, freshData := retryTestTask(t)
			tr := &retryTestTransport{data: freshData, failCount: 1, failure: "response", responseCode: code}
			_, err := downloadFile(t.Context(), ptp.NewClient(tr), freshTask, 0, nil, []time.Duration{time.Millisecond, time.Millisecond})
			require.True(t, ptpip.IsResponseCode(err, code))
			calls, wholeCalls := tr.snapshot()
			require.Len(t, calls, 1)
			require.Zero(t, wholeCalls)
		})
	}
}

func TestChunkRetryContextCancelDuringBackoff(t *testing.T) {
	task, data := retryTestTask(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := &retryTestTransport{data: data, failOffset: 0, failCount: 1, notify: make(chan struct{}, 1)}
	go func() {
		<-tr.notify
		time.AfterFunc(20*time.Millisecond, cancel)
	}()
	start := time.Now()
	_, err := downloadFile(ctx, ptp.NewClient(tr), task, 0, nil, []time.Duration{30 * time.Second, time.Millisecond})
	require.ErrorIs(t, err, context.Canceled)
	require.GreaterOrEqual(t, time.Since(start), 20*time.Millisecond)
	require.Less(t, time.Since(start), 300*time.Millisecond)
	calls, _ := tr.snapshot()
	require.Len(t, calls, 1)
}

func TestChunkRetryProductionBackoff(t *testing.T) {
	require.Equal(t, maxChunkAttempts-1, len(defaultRetryBackoffs))
	require.Equal(t, []time.Duration{200 * time.Millisecond, time.Second}, defaultRetryBackoffs)
	task, data := retryTestTask(t)
	tr := &retryTestTransport{data: data, failOffset: DefaultChunkSize, failCount: 1}
	start := time.Now()
	result, err := DownloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil)
	require.NoError(t, err)
	require.GreaterOrEqual(t, time.Since(start), 200*time.Millisecond)
	calls, _ := tr.snapshot()
	require.Len(t, calls, 4)
	retryTestCompleted(t, task, data, result)
}

func TestChunkRetryExhaustsShortReads(t *testing.T) {
	task, data := retryTestTask(t)
	tr := &retryTestTransport{data: data, failOffset: DefaultChunkSize, failCount: maxChunkAttempts, failure: "short"}
	_, err := downloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil, []time.Duration{time.Millisecond, time.Millisecond})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorContains(t, err, "after 3 attempts")
	part := retryTestPart(t, task)
	info, err := os.Stat(part)
	require.NoError(t, err)
	require.EqualValues(t, DefaultChunkSize, info.Size())
	written, valid := loadVerifiedPart(part, task)
	require.True(t, valid)
	require.EqualValues(t, DefaultChunkSize, written)
}

func TestChunkRetryResponseErrorIsWrapped(t *testing.T) {
	task, data := retryTestTask(t)
	tr := &retryTestTransport{data: data, failCount: 1, failure: "response", responseCode: ptp.RespOperationNotSupported}
	_, err := downloadFile(t.Context(), ptp.NewClient(tr), task, 0, nil, []time.Duration{time.Millisecond, time.Millisecond})
	require.True(t, ptpip.IsResponseCode(err, ptp.RespOperationNotSupported))
	calls, _ := tr.snapshot()
	require.Len(t, calls, 1)
}
