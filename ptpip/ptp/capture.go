package ptp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
)

// CaptureOptions configures one standard PIMA capture; Hub avoids competing event readers.
type CaptureOptions struct {
	StorageID        uint32
	Format           uint32
	Source           EventSource
	Hub              *EventHub
	Timeout          time.Duration
	ObjectAddedGrace time.Duration
}

// CaptureResult reports handles observed during a completed capture.
type CaptureResult struct {
	Handles       []uint32
	TransactionID uint32
	Elapsed       time.Duration
}

// InitiateCaptureWithResult preserves response parameters and the transport transaction ID.
func (c *Client) InitiateCaptureWithResult(ctx context.Context, storageID, format uint32) ([]uint32, uint32, error) {
	params, err := c.t.Exec(ctx, OpInitiateCapture, []uint32{storageID, format}, nil, io.Discard)
	var tx uint32
	if tracker, ok := c.t.(TransactionTracker); ok {
		tx = tracker.LastTransactionID()
	}
	return params, tx, err
}

// CaptureOnce consumes Source exclusively unless Hub is supplied; events are vendor-neutral.
func CaptureOnce(ctx context.Context, c *Client, opts CaptureOptions) (*CaptureResult, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Second
	}
	if opts.ObjectAddedGrace <= 0 {
		opts.ObjectAddedGrace = 150 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	start := time.Now()
	var ch <-chan Event
	var sub *Subscription
	if opts.Hub != nil {
		sub = opts.Hub.Subscribe(32)
		defer sub.Close()
		ch = sub.C
	} else if opts.Source != nil {
		ch = opts.Source.Events()
	}
	params, tx, err := c.InitiateCaptureWithResult(ctx, opts.StorageID, opts.Format)
	if err != nil {
		return nil, fmt.Errorf("initiate capture: %w", err)
	}
	result := &CaptureResult{TransactionID: tx}
	seen := make(map[uint32]bool)
	add := func(h uint32) {
		if h != 0 && h != ^uint32(0) && !seen[h] {
			seen[h] = true
			result.Handles = append(result.Handles, h)
		}
	}
	if len(params) > 0 {
		add(params[0])
	}
	if ch == nil {
		result.Elapsed = time.Since(start)
		return result, nil
	}
	completed := false
	var settle <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("capture completion: %w", ctx.Err())
		case <-settle:
			result.Elapsed = time.Since(start)
			return result, nil
		case ev, ok := <-ch:
			if !ok {
				return nil, errors.New("ptp: capture event source closed")
			}
			if ev.Code == EventObjectAdded && len(ev.Params) > 0 {
				add(ev.Params[0])
			}
			if !completed && ev.Code == EventCaptureComplete && tx != 0 && (ev.TransactionID == tx || (len(ev.Params) > 0 && ev.Params[0] == tx)) {
				completed = true
				settle = time.After(opts.ObjectAddedGrace)
			}
		}
	}
}

// OpenCaptureSession tracks handles from an open-ended standard capture.
type OpenCaptureSession struct {
	c       *Client
	tx      uint32
	sub     *Subscription
	stop    chan struct{}
	mu      sync.Mutex
	handles []uint32
	seen    map[uint32]bool
	settle  time.Duration
	once    sync.Once
	err     error
}

// OpenCaptureOption configures the post-termination event settling period.
type OpenCaptureOption func(*OpenCaptureSession)

// WithOpenCaptureSettleTime sets the bounded trailing-event collection window.
func WithOpenCaptureSettleTime(d time.Duration) OpenCaptureOption {
	return func(s *OpenCaptureSession) {
		if d >= 0 {
			s.settle = d
		}
	}
}

// OpenCapture starts an open-ended capture and subscribes before initiating it.
func (c *Client) OpenCapture(ctx context.Context, storageID, format uint32, hub *EventHub, options ...OpenCaptureOption) (*OpenCaptureSession, error) {
	if hub == nil {
		return nil, errors.New("ptp: open capture requires an EventHub")
	}
	sub := hub.Subscribe(32)
	tx, err := c.InitiateOpenCapture(ctx, storageID, format)
	if err != nil {
		sub.Close()
		return nil, err
	}
	s := &OpenCaptureSession{c: c, tx: tx, sub: sub, stop: make(chan struct{}), seen: make(map[uint32]bool), settle: 250 * time.Millisecond}
	for _, opt := range options {
		opt(s)
	}
	go s.collect()
	return s, nil
}

func (s *OpenCaptureSession) collect() {
	defer close(s.stop)
	for ev := range s.sub.C {
		if ev.Code != EventObjectAdded || len(ev.Params) == 0 {
			continue
		}
		h := ev.Params[0]
		s.mu.Lock()
		if h != 0 && h != ^uint32(0) && !s.seen[h] {
			s.seen[h] = true
			s.handles = append(s.handles, h)
		}
		s.mu.Unlock()
	}
}

// TransactionID is the initiating operation's wire transaction ID.
func (s *OpenCaptureSession) TransactionID() uint32 { return s.tx }

// Handles returns a snapshot of observed ObjectAdded handles.
func (s *OpenCaptureSession) Handles() []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]uint32(nil), s.handles...)
}

// Terminate stops capture once, allowing trailing object events before unsubscribing.
func (s *OpenCaptureSession) Terminate(ctx context.Context) ([]uint32, error) {
	s.once.Do(func() {
		s.err = s.c.TerminateOpenCapture(ctx, s.tx)
		if ptpip.IsResponseCode(s.err, RespCaptureAlreadyTerminated) {
			s.err = nil
		}
		if s.err == nil {
			timer := time.NewTimer(s.settle)
			select {
			case <-timer.C:
			case <-ctx.Done():
				s.err = ctx.Err()
				timer.Stop()
			}
		}
		s.sub.Close()
		<-s.stop
	})
	return s.Handles(), s.err
}

// Close terminates capture with a bounded background context.
func (s *OpenCaptureSession) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := s.Terminate(ctx)
	return err
}
