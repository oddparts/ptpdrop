package ptp_test

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type w3Closer struct {
	mu    sync.Mutex
	calls int
}

func (c *w3Closer) Close() error { c.mu.Lock(); defer c.mu.Unlock(); c.calls++; return nil }

func w3SessionTransport() *w3Transport {
	return &w3Transport{exec: func(_ context.Context, op uint16, _ []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
		if op == ptp.OpGetDeviceInfo {
			_, _ = dst.Write(ptp.MarshalDeviceInfo(&ptp.DeviceInfo{Model: "fake"}))
		}
		return nil, nil
	}}
}

func TestSessionReconnect(t *testing.T) {
	ctx := context.Background()
	closer := &w3Closer{}
	s, err := ptp.OpenSessionOn(ctx, w3SessionTransport(), closer)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = s.Client()
				_ = s.Generation()
				_ = s.DeviceInfo()
			}
		}()
	}
	newCloser := &w3Closer{}
	if err := s.Reconnect(ctx, func(context.Context) (ptp.Transporter, io.Closer, error) { return w3SessionTransport(), newCloser, nil }); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if s.Generation() != 2 || s.Client() == nil {
		t.Fatal("connection not swapped")
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	closer.mu.Lock()
	oldCalls := closer.calls
	closer.mu.Unlock()
	newCloser.mu.Lock()
	newCalls := newCloser.calls
	newCloser.mu.Unlock()
	if oldCalls != 1 || newCalls != 1 {
		t.Fatalf("close calls %d %d", oldCalls, newCalls)
	}
}

func TestSessionKeepAliveOptional(t *testing.T) {
	probed := make(chan struct{}, 1)
	f := &w3Transport{exec: func(_ context.Context, op uint16, _ []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
		if op == ptp.OpGetDeviceInfo {
			_, _ = dst.Write(ptp.MarshalDeviceInfo(&ptp.DeviceInfo{}))
		}
		if op == ptp.OpGetStorageIDs {
			select {
			case probed <- struct{}{}:
			default:
			}
			_, _ = dst.Write(ptp.MarshalStorageIDs(nil))
		}
		return nil, nil
	}}
	s, err := ptp.OpenSessionOn(context.Background(), f, &w3Closer{}, ptp.WithKeepAlive(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-probed:
	case <-time.After(time.Second):
		t.Fatal("keepalive never probed")
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
