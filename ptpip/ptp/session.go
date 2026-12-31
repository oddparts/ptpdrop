package ptp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
)

// DialFunc supplies a fresh transport and its independent closer for an explicit reconnect.
type DialFunc func(context.Context) (Transporter, io.Closer, error)

// SessionOptions controls session startup, cleanup and optional read-only probes.
type SessionOptions struct {
	SessionID         uint32
	KeepAliveInterval time.Duration
	ProbeTimeout      time.Duration
	CloseTimeout      time.Duration
	Init              func(context.Context, *Client) error
	Logger            *slog.Logger
}

// SessionOption modifies SessionOptions.
type SessionOption func(*SessionOptions)

// WithSessionID selects the requested PTP session ID.
func WithSessionID(id uint32) SessionOption { return func(o *SessionOptions) { o.SessionID = id } }

// WithKeepAlive enables periodic GetStorageIDs probes; zero disables probes.
func WithKeepAlive(d time.Duration) SessionOption {
	return func(o *SessionOptions) { o.KeepAliveInterval = d }
}

// WithSessionInit sets a vendor initialization hook run on every connection.
func WithSessionInit(f func(context.Context, *Client) error) SessionOption {
	return func(o *SessionOptions) { o.Init = f }
}

// WithSessionLogger sets the session logger.
func WithSessionLogger(l *slog.Logger) SessionOption { return func(o *SessionOptions) { o.Logger = l } }

// WithProbeTimeout bounds individual keepalive probes.
func WithProbeTimeout(d time.Duration) SessionOption {
	return func(o *SessionOptions) { o.ProbeTimeout = d }
}

// WithCloseTimeout bounds CloseSession independently of the caller deadline.
func WithCloseTimeout(d time.Duration) SessionOption {
	return func(o *SessionOptions) { o.CloseTimeout = d }
}

// Session holds a snapshot of the currently open connection; re-fetch Client after Reconnect.
type Session struct {
	reconnectMu sync.Mutex
	mu          sync.RWMutex
	cli         *Client
	t           Transporter
	closer      io.Closer
	info        *DeviceInfo
	generation  uint64
	closed      bool
	lastProbe   error
	opts        SessionOptions
	stop        chan struct{}
	stopOnce    sync.Once
	closeOnce   sync.Once
	closeErr    error
}

func openSessionTransport(ctx context.Context, t Transporter, closer io.Closer, o SessionOptions) (*Client, *DeviceInfo, error) {
	if t == nil || closer == nil {
		return nil, nil, errors.New("ptp: session requires transport and closer")
	}
	var cli *Client
	if o.Logger != nil {
		cli = NewClient(t, WithLogger(o.Logger))
	} else {
		cli = NewClient(t)
	}
	if err := cli.OpenSession(ctx, o.SessionID); err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("open session: %w", err)
	}
	cleanup := func(err error) (*Client, *DeviceInfo, error) {
		stop, cancel := context.WithTimeout(context.Background(), o.CloseTimeout)
		defer cancel()
		_ = cli.CloseSession(stop)
		_ = closer.Close()
		return nil, nil, err
	}
	info, err := cli.GetDeviceInfo(ctx)
	if err != nil {
		return cleanup(fmt.Errorf("get device info: %w", err))
	}
	if o.Init != nil {
		if err := o.Init(ctx, cli); err != nil {
			return cleanup(fmt.Errorf("initialize session: %w", err))
		}
	}
	return cli, info, nil
}

// OpenSessionOn opens a PTP session and caches DeviceInfo; startup errors close the transport.
func OpenSessionOn(ctx context.Context, t Transporter, closer io.Closer, options ...SessionOption) (*Session, error) {
	o := SessionOptions{SessionID: 1, ProbeTimeout: 5 * time.Second, CloseTimeout: 5 * time.Second}
	for _, opt := range options {
		opt(&o)
	}
	if o.CloseTimeout <= 0 {
		o.CloseTimeout = 5 * time.Second
	}
	if o.ProbeTimeout <= 0 {
		o.ProbeTimeout = 5 * time.Second
	}
	cli, info, err := openSessionTransport(ctx, t, closer, o)
	if err != nil {
		return nil, err
	}
	s := &Session{cli: cli, t: t, closer: closer, info: info, generation: 1, opts: o, stop: make(chan struct{})}
	if o.KeepAliveInterval > 0 {
		go s.keepAlive()
	}
	return s, nil
}

func (s *Session) keepAlive() {
	ticker := time.NewTicker(s.opts.KeepAliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.mu.RLock()
			cli := s.cli
			s.mu.RUnlock()
			if cli == nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), s.opts.ProbeTimeout)
			_, err := cli.GetStorageIDs(ctx)
			cancel()
			s.mu.Lock()
			s.lastProbe = err
			s.mu.Unlock()
		}
	}
}

// Client returns a snapshot; callers must obtain a fresh pointer after Reconnect.
func (s *Session) Client() *Client { s.mu.RLock(); defer s.mu.RUnlock(); return s.cli }

// Transporter returns the current transport snapshot.
func (s *Session) Transporter() Transporter { s.mu.RLock(); defer s.mu.RUnlock(); return s.t }

// Closer returns the current connection closer snapshot.
func (s *Session) Closer() io.Closer { s.mu.RLock(); defer s.mu.RUnlock(); return s.closer }

// DeviceInfo returns a copy of the cached device information.
func (s *Session) DeviceInfo() *DeviceInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.info == nil {
		return nil
	}
	v := *s.info
	v.OperationsSupported = append([]uint16(nil), v.OperationsSupported...)
	v.EventsSupported = append([]uint16(nil), v.EventsSupported...)
	v.DevicePropertiesSupported = append([]uint16(nil), v.DevicePropertiesSupported...)
	v.CaptureFormatsSupported = append([]uint16(nil), v.CaptureFormatsSupported...)
	v.ImageFormatsSupported = append([]uint16(nil), v.ImageFormatsSupported...)
	return &v
}

// Operations returns a copy of supported operation codes.
func (s *Session) Operations() []uint16 {
	info := s.DeviceInfo()
	if info == nil {
		return nil
	}
	return info.OperationsSupported
}

// SessionID returns the configured session ID.
func (s *Session) SessionID() uint32 { return s.opts.SessionID }

// Generation increments each time a new connection is installed.
func (s *Session) Generation() uint64 { s.mu.RLock(); defer s.mu.RUnlock(); return s.generation }

// LastKeepAliveError returns the latest probe error, if any.
func (s *Session) LastKeepAliveError() error { s.mu.RLock(); defer s.mu.RUnlock(); return s.lastProbe }

// Close closes the PTP session and its transport once, even when CloseSession fails.
func (s *Session) Close(ctx context.Context) error {
	s.closeOnce.Do(func() {
		s.reconnectMu.Lock()
		defer s.reconnectMu.Unlock()
		s.stopOnce.Do(func() { close(s.stop) })
		s.mu.Lock()
		s.closed = true
		cli, closer := s.cli, s.closer
		s.cli = nil
		s.t = nil
		s.closer = nil
		s.info = nil
		s.mu.Unlock()
		if cli != nil {
			bounded, cancel := context.WithTimeout(ctx, s.opts.CloseTimeout)
			s.closeErr = cli.CloseSession(bounded)
			cancel()
		}
		if closer != nil {
			s.closeErr = errors.Join(s.closeErr, closer.Close())
		}
	})
	return s.closeErr
}

// Reconnect explicitly replaces the transport and refreshes DeviceInfo and Init.
func (s *Session) Reconnect(ctx context.Context, dial DialFunc) error {
	if dial == nil {
		return errors.New("ptp: nil reconnect dialer")
	}
	s.reconnectMu.Lock()
	defer s.reconnectMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("ptp: session closed")
	}
	old, oldCloser := s.cli, s.closer
	s.cli, s.t, s.closer, s.info = nil, nil, nil, nil
	s.mu.Unlock()
	if old != nil {
		bounded, cancel := context.WithTimeout(ctx, s.opts.CloseTimeout)
		_ = old.CloseSession(bounded)
		cancel()
	}
	if oldCloser != nil {
		_ = oldCloser.Close()
	}
	t, closer, err := dial(ctx)
	if err != nil {
		return fmt.Errorf("reconnect dial: %w", err)
	}
	cli, info, err := openSessionTransport(ctx, t, closer, s.opts)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		_ = closer.Close()
		return errors.New("ptp: session closed during reconnect")
	}
	s.cli, s.t, s.closer, s.info = cli, t, closer, info
	s.generation++
	return nil
}
