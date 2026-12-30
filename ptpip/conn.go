package ptpip

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"oddparts.dev/ptpdrop/ptpip/internal/wire"
)

// DefaultPort is the IANA/PTP-IP default TCP port (15740).
const DefaultPort = 15740

// UnknownDataLength is CIPA's StartData marker for an unknown total byte count.
const UnknownDataLength uint64 = ^uint64(0)

// Event is an unsolicited PTP event received on the event channel.
type Event struct {
	Code   uint16
	Params []uint32
}

// Option configures a connection.
type Option func(*config)

type config struct {
	guid        GUID
	hasGUID     bool
	name        string
	dialTimeout time.Duration
	ioTimeout   time.Duration
	dialer      func(ctx context.Context, network, addr string) (net.Conn, error)
	logger      *slog.Logger
}

// WithGUID sets the initiator GUID presented during InitCommandRequest.
func WithGUID(g GUID) Option {
	return func(c *config) {
		c.guid = g
		c.hasGUID = true
	}
}

// WithFriendlyName sets the UTF-16 friendly name (at most 39 UTF-16 code units).
func WithFriendlyName(name string) Option {
	return func(c *config) {
		c.name = name
	}
}

// WithDialTimeout sets the maximum duration for each TCP connect during handshake.
func WithDialTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.dialTimeout = d
		}
	}
}

// WithIOTimeout sets the maximum idle time on command-socket reads and writes.
func WithIOTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.ioTimeout = d
		}
	}
}

// WithDialer overrides how TCP connections are dialed (default uses net.Dialer).
func WithDialer(fn func(ctx context.Context, network, addr string) (net.Conn, error)) Option {
	return func(c *config) {
		if fn != nil {
			c.dialer = fn
		}
	}
}

// WithLogger sets a structured logger (default discards library logs).
func WithLogger(l *slog.Logger) Option {
	return func(c *config) {
		if l != nil {
			c.logger = l
		}
	}
}

// Conn is an open PTP/IP connection consisting of command and event TCP channels.
type Conn struct {
	cfg       config
	cmd       net.Conn
	ev        net.Conn
	sessionID uint32
	guid      GUID

	txCounter atomic.Uint32

	cmdMu     sync.Mutex
	evWriteMu sync.Mutex
	probeMu   sync.Mutex

	probeStateMu sync.Mutex
	probeCh      chan struct{}

	events   chan Event
	evDone   chan struct{}
	closed   chan struct{}
	closedFl atomic.Bool
	closeOne sync.Once
	dropped  atomic.Uint64
}

// Dial opens command and event channels to addr ("host:port") and performs CIPA initialization.
func Dial(ctx context.Context, addr string, opts ...Option) (*Conn, error) {
	cfg := config{
		name:        "oddparts.dev/ptpdrop/ptpip",
		dialTimeout: 10 * time.Second,
		ioTimeout:   20 * time.Second,
		logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, o := range opts {
		o(&cfg)
	}
	dialer := cfg.dialer
	if dialer == nil {
		d := &net.Dialer{Timeout: cfg.dialTimeout}
		dialer = d.DialContext
	}
	guid := cfg.guid
	if !cfg.hasGUID {
		if _, err := rand.Read(guid[:]); err != nil {
			return nil, fmt.Errorf("generating GUID: %w", err)
		}
	}

	dialOne := func() (net.Conn, error) {
		dctx := ctx
		cancel := func() {}
		if _, ok := ctx.Deadline(); !ok {
			dctx, cancel = context.WithTimeout(ctx, cfg.dialTimeout)
		}
		defer cancel()
		nc, err := dialer(dctx, "tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("dialing %s: %w", addr, err)
		}
		if tc, ok := nc.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
		}
		return nc, nil
	}

	cmd, err := dialOne()
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = cmd.Close()
		}
	}()
	_ = cmd.SetDeadline(time.Now().Add(cfg.ioTimeout))

	reqBody, err := wire.EncodeInitCommandRequest(guid, cfg.name, wire.ProtocolVersion1_0)
	if err != nil {
		return nil, err
	}
	if err := wire.WritePacket(cmd, wire.PktInitCommandRequest, reqBody); err != nil {
		return nil, fmt.Errorf("writing InitCommandRequest: %w", err)
	}
	pt, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
	if err != nil {
		return nil, fmt.Errorf("reading InitCommandAck: %w", err)
	}
	if pt == wire.PktInitFail {
		reason, derr := wire.DecodeUint32Body(body)
		if derr != nil {
			return nil, &ProtocolError{Msg: derr.Error()}
		}
		return nil, &InitFailError{Reason: reason}
	}
	if pt != wire.PktInitCommandAck {
		return nil, &ProtocolError{Msg: fmt.Sprintf("expected InitCommandAck (type 2), got type %d", pt)}
	}
	sessionID, respGUID, respName, _, err := wire.DecodeInitCommandAck(body)
	if err != nil {
		return nil, &ProtocolError{Msg: err.Error()}
	}
	cfg.logger.Debug("PTP/IP command channel initialized", "session_id", sessionID, "camera_name", respName, "camera_guid", fmt.Sprintf("%x", respGUID[:]))

	ev, err := dialOne()
	if err != nil {
		return nil, err
	}
	keepEv := false
	defer func() {
		if !keepEv {
			_ = ev.Close()
		}
	}()
	_ = ev.SetDeadline(time.Now().Add(cfg.ioTimeout))
	if err := wire.WritePacket(ev, wire.PktInitEventRequest, wire.EncodeUint32Body(sessionID)); err != nil {
		return nil, fmt.Errorf("writing InitEventRequest: %w", err)
	}
	ept, ebody, err := wire.ReadPacket(ev, wire.MaxPacketSize)
	if err != nil {
		return nil, fmt.Errorf("reading InitEventAck: %w", err)
	}
	if ept == wire.PktInitFail {
		reason, derr := wire.DecodeUint32Body(ebody)
		if derr != nil {
			return nil, &ProtocolError{Msg: derr.Error()}
		}
		return nil, &InitFailError{Reason: reason}
	}
	if ept != wire.PktInitEventAck || len(ebody) != 0 {
		return nil, &ProtocolError{Msg: fmt.Sprintf("expected InitEventAck (type 4), got type %d len %d", ept, len(ebody))}
	}

	// Canon sessions require an initial probe round-trip on the event channel before use.
	if err := wire.WritePacket(ev, wire.PktProbeRequest, nil); err != nil {
		return nil, fmt.Errorf("writing initial probe: %w", err)
	}
	ppt, _, err := wire.ReadPacket(ev, wire.MaxPacketSize)
	if err != nil {
		return nil, fmt.Errorf("reading initial probe response: %w", err)
	}
	if ppt != wire.PktProbeResponse {
		return nil, &ProtocolError{Msg: fmt.Sprintf("expected ProbeResponse (type 14), got type %d", ppt)}
	}
	_ = cmd.SetDeadline(time.Time{})
	_ = ev.SetDeadline(time.Time{})

	c := &Conn{
		cfg:       cfg,
		cmd:       cmd,
		ev:        ev,
		sessionID: sessionID,
		guid:      guid,
		events:    make(chan Event, 64),
		evDone:    make(chan struct{}),
		closed:    make(chan struct{}),
	}
	c.txCounter.Store(1)
	keep = true
	keepEv = true
	go c.eventLoop()
	return c, nil
}

// Events returns the channel of received PTP events (closed when connection closes).
func (c *Conn) Events() <-chan Event {
	return c.events
}

// SessionID returns the connection/session number assigned by InitCommandAck.
func (c *Conn) SessionID() uint32 {
	return c.sessionID
}

// GUID returns the initiator GUID this connection presented in InitCommandRequest.
func (c *Conn) GUID() GUID {
	return c.guid
}

// DroppedEvents returns how many incoming events were dropped due to a full event buffer.
func (c *Conn) DroppedEvents() uint64 {
	return c.dropped.Load()
}

func (c *Conn) eventLoop() {
	defer close(c.evDone)
	defer close(c.events)
	for {
		pt, body, err := wire.ReadPacket(c.ev, wire.MaxPacketSize)
		if err != nil {
			return
		}
		switch pt {
		case wire.PktProbeRequest:
			c.evWriteMu.Lock()
			_ = c.ev.SetWriteDeadline(time.Now().Add(5 * time.Second))
			err := wire.WritePacket(c.ev, wire.PktProbeResponse, nil)
			_ = c.ev.SetWriteDeadline(time.Time{})
			c.evWriteMu.Unlock()
			if err != nil {
				return
			}
		case wire.PktProbeResponse:
			c.probeStateMu.Lock()
			if c.probeCh != nil {
				select {
				case c.probeCh <- struct{}{}:
				default:
				}
			}
			c.probeStateMu.Unlock()
		case wire.PktEvent:
			code, _, params, err := wire.DecodeEvent(body)
			if err != nil {
				continue
			}
			select {
			case c.events <- Event{Code: code, Params: params}:
			default:
				c.dropped.Add(1)
			}
		}
	}
}

// Probe sends a ProbeRequest on the event channel and waits for ProbeResponse.
func (c *Conn) Probe(ctx context.Context) error {
	if c.closedFl.Load() {
		return errors.New("ptpip: connection is closed")
	}
	c.probeMu.Lock()
	defer c.probeMu.Unlock()
	pctx := ctx
	cancel := func() {}
	if _, ok := ctx.Deadline(); !ok {
		pctx, cancel = context.WithTimeout(ctx, 10*time.Second)
	}
	defer cancel()

	ch := make(chan struct{}, 1)
	c.probeStateMu.Lock()
	c.probeCh = ch
	c.probeStateMu.Unlock()
	defer func() {
		c.probeStateMu.Lock()
		c.probeCh = nil
		c.probeStateMu.Unlock()
	}()

	c.evWriteMu.Lock()
	_ = c.ev.SetWriteDeadline(time.Now().Add(c.cfg.ioTimeout))
	err := wire.WritePacket(c.ev, wire.PktProbeRequest, nil)
	_ = c.ev.SetWriteDeadline(time.Time{})
	c.evWriteMu.Unlock()
	if err != nil {
		return fmt.Errorf("writing probe request: %w", err)
	}

	select {
	case <-ch:
		return nil
	case <-pctx.Done():
		return fmt.Errorf("waiting for probe response: %w", pctx.Err())
	case <-c.evDone:
		return errors.New("ptpip: event channel closed while probing")
	}
}

// Exec performs one PTP operation transaction on the command/data channel.
// On any error after command transmission, callers should discard the session and reconnect
// because unread data packets could otherwise desynchronize subsequent responses.
func (c *Conn) Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	c.cmdMu.Lock()
	defer c.cmdMu.Unlock()
	if c.closedFl.Load() {
		return nil, errors.New("ptpip: connection is closed")
	}
	// Do not emit a new transaction for an already-canceled caller context (see CIPA DC-X005 2.3.12).
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("operation 0x%04x canceled: %w", op, err)
	}
	if dst == nil {
		dst = io.Discard
	}

	txID := c.txCounter.Add(1)
	if txID == 0 {
		txID = c.txCounter.Add(1)
	}

	setOpDeadlines := func() {
		d := time.Now().Add(c.cfg.ioTimeout)
		if dl, ok := ctx.Deadline(); ok && dl.Before(d) {
			d = dl
		}
		_ = c.cmd.SetReadDeadline(d)
		_ = c.cmd.SetWriteDeadline(d)
	}
	setOpDeadlines()
	defer func() {
		_ = c.cmd.SetDeadline(time.Time{})
	}()

	stopCancel := context.AfterFunc(ctx, func() {
		_ = c.cmd.SetDeadline(time.Now())
	})
	defer stopCancel()

	// wrapWriteErr reports context cancellation in preference to a deadline-induced socket error
	// so callers reliably observe context.Canceled / context.DeadlineExceeded.
	wrapWriteErr := func(label string, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("operation 0x%04x canceled: %w", op, ctxErr)
		}
		var ne net.Error
		if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) && errors.As(err, &ne) && ne.Timeout() {
			return fmt.Errorf("operation 0x%04x canceled: %w", op, context.DeadlineExceeded)
		}
		return fmt.Errorf("%s: %w", label, err)
	}

	phase := wire.PhaseNoDataOrIn
	if dataOut != nil {
		phase = wire.PhaseDataOut
	}
	if err := wire.WritePacket(c.cmd, wire.PktOperationRequest, wire.EncodeOpRequest(phase, op, txID, params)); err != nil {
		return nil, wrapWriteErr(fmt.Sprintf("writing operation 0x%04x request", op), err)
	}

	if dataOut != nil {
		if err := wire.WritePacket(c.cmd, wire.PktStartData, wire.EncodeStartData(txID, uint64(len(dataOut)))); err != nil {
			return nil, wrapWriteErr("writing StartData", err)
		}
		// CIPA: zero or more Data packets followed by final payload (or empty payload when total is 0) in EndData.
		const piece = 64 * 1024
		rem := dataOut
		for len(rem) > piece {
			setOpDeadlines()
			if err := wire.WritePacket(c.cmd, wire.PktData, wire.EncodeDataPacket(txID, rem[:piece])); err != nil {
				return nil, wrapWriteErr("writing Data packet", err)
			}
			rem = rem[piece:]
		}
		setOpDeadlines()
		if err := wire.WritePacket(c.cmd, wire.PktEndData, wire.EncodeDataPacket(txID, rem)); err != nil {
			return nil, wrapWriteErr("writing EndData packet", err)
		}
	}

	var expected uint64
	gotStart := false
	var received uint64
	for {
		setOpDeadlines()
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("operation 0x%04x canceled: %w", op, err)
		}
		pt, body, err := wire.ReadPacket(c.cmd, wire.MaxPacketSize)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("operation 0x%04x canceled: %w", op, ctxErr)
			}
			// Socket read deadline is set to ctx.Deadline() when earlier than ioTimeout, so the
			// kernel deadline can trip a few microseconds before ctx.Err() is published.
			var ne net.Error
			if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) && errors.As(err, &ne) && ne.Timeout() {
				return nil, fmt.Errorf("operation 0x%04x canceled: %w", op, context.DeadlineExceeded)
			}
			return nil, fmt.Errorf("reading operation 0x%04x response: %w", op, err)
		}
		switch pt {
		case wire.PktStartData:
			stx, total, derr := wire.DecodeStartData(body)
			if derr != nil || stx != txID {
				return nil, &ProtocolError{Msg: fmt.Sprintf("bad StartData txID or body: %v", derr)}
			}
			expected = total
			gotStart = true
		case wire.PktData, wire.PktEndData:
			dtx, payload, derr := wire.DecodeDataPacket(body)
			if derr != nil || dtx != txID {
				return nil, &ProtocolError{Msg: fmt.Sprintf("data packet txID mismatch (got %d, want %d)", dtx, txID)}
			}
			if gotStart && expected != UnknownDataLength && received+uint64(len(payload)) > expected {
				return nil, &ProtocolError{Msg: fmt.Sprintf("data exceeds StartData length: received %d + %d > %d", received, len(payload), expected)}
			}
			n, werr := dst.Write(payload)
			received += uint64(n)
			if werr != nil {
				return nil, fmt.Errorf("writing received data to writer: %w", werr)
			}
			if n != len(payload) {
				return nil, io.ErrShortWrite
			}
		case wire.PktOperationResponse:
			code, rtx, rparams, derr := wire.DecodeOpResponse(body)
			if derr != nil || rtx != txID {
				return nil, &ProtocolError{Msg: fmt.Sprintf("bad OperationResponse txID (got %d, want %d)", rtx, txID)}
			}
			if code != 0x2001 {
				return nil, &ResponseError{Op: op, Code: code, Params: rparams}
			}
			if gotStart && expected != UnknownDataLength && received < expected {
				return nil, &ProtocolError{Msg: fmt.Sprintf("data underrun: received %d of %d bytes", received, expected)}
			}
			return rparams, nil
		case wire.PktEvent:
			code, _, evParams, derr := wire.DecodeEvent(body)
			if derr == nil {
				select {
				case c.events <- Event{Code: code, Params: evParams}:
				default:
					c.dropped.Add(1)
				}
			}
		default:
			return nil, &ProtocolError{Msg: fmt.Sprintf("unexpected packet type %d during operation response", pt)}
		}
	}
}

// ExecBytes runs Exec collecting all inbound data bytes into a returned slice.
func (c *Conn) ExecBytes(ctx context.Context, op uint16, params []uint32, dataOut []byte) ([]byte, []uint32, error) {
	var buf bytes.Buffer
	rparams, err := c.Exec(ctx, op, params, dataOut, &buf)
	return buf.Bytes(), rparams, err
}

// Close closes both sockets and stops the event reader. It is safe to call multiple times.
func (c *Conn) Close() error {
	c.closeOne.Do(func() {
		c.closedFl.Store(true)
		close(c.closed)
		_ = c.cmd.Close()
		_ = c.ev.Close()
		select {
		case <-c.evDone:
		case <-time.After(2 * time.Second):
		}
	})
	return nil
}
