package ptp_test

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type w3Transport struct {
	mu   sync.Mutex
	tx   uint32
	exec func(context.Context, uint16, []uint32, []byte, io.Writer) ([]uint32, error)
}

func (f *w3Transport) Exec(ctx context.Context, op uint16, p []uint32, out []byte, dst io.Writer) ([]uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tx++
	return f.exec(ctx, op, p, out, dst)
}
func (f *w3Transport) LastTransactionID() uint32 { f.mu.Lock(); defer f.mu.Unlock(); return f.tx }

func TestEventHubConcurrentClose(t *testing.T) {
	ch := make(chan ptp.Event)
	h := ptp.NewEventHubChan(ch)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				s := h.Subscribe(1)
				s.Close()
				s.Close()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			ch <- ptp.Event{Code: ptp.EventObjectAdded}
		}
		close(ch)
	}()
	wg.Wait()
	h.Close()
	s := h.Subscribe(0)
	select {
	case _, ok := <-s.C:
		if ok {
			t.Fatal("open late channel")
		}
	case <-time.After(time.Second):
		t.Fatal("late subscription blocked")
	}
	if got := ptp.EventCodeName(0xC001); got != "0xC001" {
		t.Fatal(got)
	}
}

func TestEventHubWatchCancellation(t *testing.T) {
	ch := make(chan ptp.Event)
	h := ptp.NewEventHubChan(ch)
	ctx, cancel := context.WithCancel(context.Background())
	watch := h.Watch(ctx, ptp.EventCaptureComplete)
	cancel()
	select {
	case _, ok := <-watch:
		if ok {
			t.Fatal("watch not closed")
		}
	case <-time.After(time.Second):
		t.Fatal("watch leaked")
	}
	h.Close()
}

func TestEventHubDroppedPropagates(t *testing.T) {
	ch := make(chan ptp.Event)
	h := ptp.NewEventHubChan(ch)
	defer h.Close()
	s := h.Subscribe(1)
	defer s.Close()
	for i := 0; i < 100; i++ {
		ch <- ptp.Event{Code: ptp.EventObjectAdded}
	}
	deadline := time.After(time.Second)
	for s.Dropped() == 0 {
		select {
		case <-deadline:
			t.Fatal("no dropped events")
		default:
		}
	}
	for i := 0; i < 16; i++ {
		<-s.C
	}
	ch <- ptp.Event{Code: ptp.EventObjectRemoved}
	select {
	case ev := <-s.C:
		if ev.Dropped == 0 {
			t.Fatal("missed events not visible on next event")
		}
	case <-time.After(time.Second):
		t.Fatal("missing next event")
	}
}
