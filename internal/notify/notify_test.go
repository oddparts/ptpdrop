package notify

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNotifierCompleteFlushSendsTokenAndSafeMessage(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var authHeaders []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	secret := "topsecret-ntfy-token"
	var callbacks atomic.Int32
	n := New(srv.URL, 80*time.Millisecond, secret, slog.New(slog.NewTextHandler(io.Discard, nil)), func(Summary) {
		callbacks.Add(1)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go n.Run(ctx)

	n.SetPending("6d2", 0)
	n.AddFile("6d2", "A.JPG", 1024*1024)
	n.AddFile("6d2", "B.JPG", 1024*1024)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(bodies) == 1
	}, 3*time.Second, 20*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, bodies[0], "safe to turn off")
	require.Contains(t, bodies[0], "2 JPG")
	require.Equal(t, "Bearer "+secret, authHeaders[0])
	require.NotContains(t, bodies[0], secret, "token must never appear in message body")
	require.Equal(t, int32(1), callbacks.Load())
}

func TestNotifierNeverClaimsSafeWhilePendingOrIncomplete(t *testing.T) {
	n := New("", time.Second, "", slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	var got []Summary
	n.onFlush = func(s Summary) { got = append(got, s) }

	n.SetPending("6d2", 3)
	n.AddFile("6d2", "A.CR2", 100)
	n.FlushCamera("6d2")
	require.Len(t, got, 1)
	require.False(t, got[0].Complete)
	require.Contains(t, got[0].Message, "1 file uploaded, 3 still on card")
	require.NotContains(t, got[0].Message, "safe to turn off")
	require.Contains(t, got[0].Message, "1 CR2")

	// Flushing again with no new files emits nothing.
	n.FlushCamera("6d2")
	require.Len(t, got, 1)
}

func TestNotifierQuietWaitHoldsWhileActivePending(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n := New(srv.URL, 60*time.Millisecond, "", slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go n.Run(ctx)

	n.SetPending("6d2", 4)
	n.AddFile("6d2", "A.JPG", 10)
	// Under 4x quiet period with pending files, active download is not spammed to ntfy.
	time.Sleep(220 * time.Millisecond)
	require.Equal(t, int32(0), calls.Load(), "should hold notification while actively downloading pending files")
}

func TestNotifierCoalescesSlowPostsOneAtATime(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var total atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(120 * time.Millisecond)
		inFlight.Add(-1)
		total.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n := New(srv.URL, time.Second, "", slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	for i := 0; i < 25; i++ {
		n.AddFile("g9x", "A.JPG", 10)
		n.FlushCamera("g9x")
	}

	require.Eventually(t, func() bool {
		n.mu.Lock()
		empty := len(n.queued) == 0
		n.mu.Unlock()
		return empty && inFlight.Load() == 0 && total.Load() > 0
	}, 5*time.Second, 25*time.Millisecond)
	require.Equal(t, int32(1), maxInFlight.Load(), "HTTP posts must never overlap in multiple goroutines")
	require.Less(t, total.Load(), int32(25), "rapid flushes must coalesce rather than send every batch")
}

func TestNotifierBurstWaitsUntilCompleteAndFlushesOnce(t *testing.T) {
	var got []Summary
	n := New("", 20*time.Millisecond, "", slog.New(slog.NewTextHandler(io.Discard, nil)), func(s Summary) {
		got = append(got, s)
	})
	n.SetPending("camera", 3)
	n.AddFile("camera", "A.JPG", 100)
	n.AddFile("camera", "B.JPG", 200)
	n.flushReady(time.Now().Add(time.Second), false)
	require.Empty(t, got, "active batch must not split after a quiet gap")
	n.AddFile("camera", "C.JPG", 300)
	n.SetPending("camera", 0)
	n.flushReady(time.Now().Add(time.Second), false)
	require.Len(t, got, 1)
	require.Equal(t, 3, got[0].Files)
	require.Equal(t, int64(600), got[0].Bytes)
	require.True(t, got[0].Complete)
	n.FlushCamera("camera")
	require.Len(t, got, 1)
}

func TestNotifierActiveBatchBoundAndStopFlush(t *testing.T) {
	var got []Summary
	n := New("", time.Second, "", slog.New(slog.NewTextHandler(io.Discard, nil)), func(s Summary) {
		got = append(got, s)
	})
	n.SetPending("camera", 2)
	n.AddFile("camera", "A.JPG", 100)
	n.flushReady(time.Now().Add(9*time.Minute), false)
	require.Empty(t, got)
	n.flushReady(time.Now().Add(10*time.Minute), false)
	require.Len(t, got, 1)
	require.False(t, got[0].Complete)
	n.AddFile("camera", "B.JPG", 200)
	n.FlushCamera("camera")
	n.FlushCamera("camera")
	require.Len(t, got, 2)
	require.False(t, got[1].Complete)

	n.SetPending("camera", 0)
	n.AddFile("camera", "C.JPG", 300)
	n.batch["camera"].firstFile = time.Now().Add(-11 * time.Minute)
	n.flushReady(time.Now(), false)
	require.Len(t, got, 3, "continuous traffic with no quiet gap must still flush by the cap")
	require.True(t, got[2].Complete)
}

func TestNotifierRunShutdownFlushesPendingOnce(t *testing.T) {
	got := make(chan Summary, 2)
	n := New("", time.Second, "", slog.New(slog.NewTextHandler(io.Discard, nil)), func(s Summary) {
		got <- s
	})
	n.SetPending("camera", 1)
	n.AddFile("camera", "A.JPG", 123)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		n.Run(ctx)
		close(done)
	}()
	cancel()
	select {
	case summary := <-got:
		require.Equal(t, 1, summary.Files)
		require.False(t, summary.Complete)
	case <-time.After(4 * time.Second):
		t.Fatal("shutdown did not flush")
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("notifier did not stop")
	}
	n.FlushCamera("camera")
	require.Empty(t, got)
}

func TestNotifierNilCallbackAndEmptyURLSafe(t *testing.T) {
	n := New("  ", 10*time.Millisecond, "tok", nil, nil)
	n.AddFile("6d2", "A.JPG", 42)
	n.FlushCamera("6d2")
}
