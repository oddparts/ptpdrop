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
	Code          uint16
	TransactionID uint32
	Params        []uint32
}

// Option configures a connection.
type Option func(*config)

type config struct {
	guid         GUID
	hasGUID      bool
	name         string
	dialTimeout  time.Duration
	ioTimeout    time.Duration
	initialProbe bool
	dialer       func(ctx context.Context, network, addr string) (net.Conn, error)
	logger       *slog.Logger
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

// WithInitialProbe enables or disables the initial ProbeRequest/ProbeResponse round-trip
// on the event socket after InitEventAck (default true). Canon bodies expect this probe
// before normal PTP traffic, whereas some other PTP/IP responders do not implement probe;
// pass WithInitialProbe(false) for those devices.
func WithInitialProbe(enabled bool) Option {
	return func(c *config) {
		c.initialProbe = enabled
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
	lastTxID  atomic.Uint32

	cmdMu      sync.Mutex
	cmdWriteMu sync.Mutex
	evWriteMu  sync.Mutex
	probeMu    sync.Mutex

	probeStateMu sync.Mutex
	probeCh      chan struct{}

	events   chan Event
	evChanMu sync.Mutex
	evClosed bool
	evDone   chan struct{}
	closed   chan struct{}
	closedFl atomic.Bool
	closeOne sync.Once
	dropped  atomic.Uint64
}

// interruptOnCancel interrupts blocking socket IO when ctx is canceled and returns a cleanup
// function that waits for any started callback so deadlines can be safely reset afterwards.
func interruptOnCancel(ctx context.Context, nc net.Conn) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = nc.SetDeadline(time.Now())
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

// Dial opens command and event channels to addr ("host:port") and performs CIPA initialization.
func Dial(ctx context.Context, addr string, opts ...Option) (*Conn, error) {
	cfg := config{
		name:         "oddparts.dev/ptpdrop/ptpip",
		dialTimeout:  10 * time.Second,
		ioTimeout:    20 * time.Second,
		initialProbe: true,
		logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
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
	cmdDeadline := time.Now().Add(cfg.ioTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(cmdDeadline) {
		cmdDeadline = dl
	}
	_ = cmd.SetDeadline(cmdDeadline)
	doneCmdCancel := interruptOnCancel(ctx, cmd)
	defer doneCmdCancel()

	reqBody, err := wire.EncodeInitCommandRequest(guid, cfg.name, wire.ProtocolVersion1_0)
	if err != nil {
		return nil, err
	}
	if err := wire.WritePacket(cmd, wire.PktInitCommandRequest, reqBody); err != nil {
		return nil, fmt.Errorf("writing InitCommandRequest: %w", err)
	}
	pt, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("reading InitCommandAck (context canceled): %w", ctxErr)
		}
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
	evDeadline := time.Now().Add(cfg.ioTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(evDeadline) {
		evDeadline = dl
	}
	_ = ev.SetDeadline(evDeadline)
	doneEvCancel := interruptOnCancel(ctx, ev)
	defer doneEvCancel()
	if err := wire.WritePacket(ev, wire.PktInitEventRequest, wire.EncodeUint32Body(sessionID)); err != nil {
		return nil, fmt.Errorf("writing InitEventRequest: %w", err)
	}
	ept, ebody, err := wire.ReadPacket(ev, wire.MaxPacketSize)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("reading InitEventAck (context canceled): %w", ctxErr)
		}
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
	if cfg.initialProbe {
		if err := wire.WritePacket(ev, wire.PktProbeRequest, nil); err != nil {
			return nil, fmt.Errorf("writing initial probe: %w", err)
		}
		ppt, _, err := wire.ReadPacket(ev, wire.MaxPacketSize)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("reading initial probe response (context canceled): %w", ctxErr)
			}
			return nil, fmt.Errorf("reading initial probe response: %w", err)
		}
		if ppt != wire.PktProbeResponse {
			return nil, &ProtocolError{Msg: fmt.Sprintf("expected ProbeResponse (type 14), got type %d", ppt)}
		}
	}
	defer func() {
		_ = cmd.SetDeadline(time.Time{})
		_ = ev.SetDeadline(time.Time{})
	}()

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
	c.txCounter.Store(0) // First transaction after Dial uses txID 1 (PIMA 9.3.1).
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

// LastTransactionID returns the TransactionID allocated by the most recent Exec or
// ExecStream call (0 before any operation or immediately after OpenSession). Use it to pair asynchronous
// operations such as InitiateOpenCapture with their transaction-dependent completion.
func (c *Conn) LastTransactionID() uint32 {
	return c.lastTxID.Load()
}

func (c *Conn) eventLoop() {
	defer close(c.evDone)
	defer func() {
		c.evChanMu.Lock()
		c.evClosed = true
		close(c.events)
		c.evChanMu.Unlock()
	}()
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
			code, txID, params, err := wire.DecodeEvent(body)
			if err != nil {
				continue
			}
			c.deliverEvent(Event{Code: code, TransactionID: txID, Params: params})
		}
	}
}

// deliverEvent pushes ev to Events() without blocking, unless eventLoop has already
// closed the channel (for example when the event socket drops mid-operation).
func (c *Conn) deliverEvent(ev Event) {
	c.evChanMu.Lock()
	defer c.evChanMu.Unlock()
	if c.evClosed {
		return
	}
	select {
	case c.events <- ev:
	default:
		c.dropped.Add(1)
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

	txID := c.operationTxID(op)
	setOpDeadlines, wrapWriteErr, done := c.setupOpIO(ctx, op)
	defer done()

	c.cmdWriteMu.Lock()
	writeErr := func() error {
		phase := wire.PhaseNoDataOrIn
		if dataOut != nil {
			phase = wire.PhaseDataOut
		}
		if err := wire.WritePacket(c.cmd, wire.PktOperationRequest, wire.EncodeOpRequest(phase, op, txID, params)); err != nil {
			return wrapWriteErr(fmt.Sprintf("writing operation 0x%04x request", op), err)
		}
		if dataOut != nil {
			if err := wire.WritePacket(c.cmd, wire.PktStartData, wire.EncodeStartData(txID, uint64(len(dataOut)))); err != nil {
				return wrapWriteErr("writing StartData", err)
			}
			// CIPA: zero or more Data packets followed by final payload (or empty payload when total is 0) in EndData.
			const piece = 64 * 1024
			rem := dataOut
			for len(rem) > piece {
				setOpDeadlines()
				if err := wire.WritePacket(c.cmd, wire.PktData, wire.EncodeDataPacket(txID, rem[:piece])); err != nil {
					return wrapWriteErr("writing Data packet", err)
				}
				rem = rem[piece:]
			}
			setOpDeadlines()
			if err := wire.WritePacket(c.cmd, wire.PktEndData, wire.EncodeDataPacket(txID, rem)); err != nil {
				return wrapWriteErr("writing EndData packet", err)
			}
		}
		return nil
	}()
	c.cmdWriteMu.Unlock()
	if writeErr != nil {
		return nil, writeErr
	}

	rparams, err := c.readOpResponse(ctx, op, txID, dst, setOpDeadlines, done)
	if op == 0x1002 && err == nil {
		c.txCounter.Store(0)
		c.lastTxID.Store(0)
	}
	return rparams, err
}

// ExecStream performs one PTP operation whose Data-Out phase is streamed from dataOut in
// 64 KiB chunks: non-final chunks go in Data packets and the final chunk (including an
// empty payload when the stream has 0 bytes) goes in EndData.
//
// When dataOut is nil there is no Data-Out phase and dataOutLen is ignored. Otherwise
// dataOutLen is the expected byte count, or UnknownDataLength when the total size is not
// known in advance (StartData then carries 0xFFFFFFFFFFFFFFFF and EndData terminates
// the stream). For a known dataOutLen, ExecStream fails if the reader yields extra bytes
// beyond dataOutLen or ends before dataOutLen bytes are sent; as with Exec, callers must
// reconnect on any post-transmission error before issuing further operations.
func (c *Conn) ExecStream(ctx context.Context, op uint16, params []uint32, dataOut io.Reader, dataOutLen uint64, dst io.Writer) ([]uint32, error) {
	c.cmdMu.Lock()
	defer c.cmdMu.Unlock()
	if c.closedFl.Load() {
		return nil, errors.New("ptpip: connection is closed")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("operation 0x%04x canceled: %w", op, err)
	}
	if dst == nil {
		dst = io.Discard
	}

	txID := c.operationTxID(op)
	setOpDeadlines, wrapWriteErr, done := c.setupOpIO(ctx, op)
	defer done()

	c.cmdWriteMu.Lock()
	writeErr := func() error {
		phase := wire.PhaseNoDataOrIn
		if dataOut != nil {
			phase = wire.PhaseDataOut
		}
		if err := wire.WritePacket(c.cmd, wire.PktOperationRequest, wire.EncodeOpRequest(phase, op, txID, params)); err != nil {
			return wrapWriteErr(fmt.Sprintf("writing operation 0x%04x request", op), err)
		}
		if dataOut == nil {
			return nil
		}
		if err := wire.WritePacket(c.cmd, wire.PktStartData, wire.EncodeStartData(txID, dataOutLen)); err != nil {
			return wrapWriteErr("writing StartData", err)
		}
		return c.streamDataOut(ctx, op, txID, dataOut, dataOutLen, setOpDeadlines, wrapWriteErr)
	}()
	c.cmdWriteMu.Unlock()
	if writeErr != nil {
		return nil, writeErr
	}

	rparams, err := c.readOpResponse(ctx, op, txID, dst, setOpDeadlines, done)
	if op == 0x1002 && err == nil {
		c.txCounter.Store(0)
		c.lastTxID.Store(0)
	}
	return rparams, err
}

func (c *Conn) operationTxID(op uint16) uint32 {
	if op == 0x1002 { // OpenSession always uses transaction zero (PIMA 9.3.1).
		c.lastTxID.Store(0)
		return 0
	}
	return c.nextTxID()
}

func (c *Conn) nextTxID() uint32 {
	txID := c.txCounter.Add(1)
	if txID == 0 {
		txID = c.txCounter.Add(1)
	}
	c.lastTxID.Store(txID)
	return txID
}

// setupOpIO configures command socket deadlines and context cancellation for one operation.
func (c *Conn) setupOpIO(ctx context.Context, op uint16) (setDeadlines func(), wrapWriteErr func(string, error) error, done func()) {
	setDeadlines = func() {
		d := time.Now().Add(c.cfg.ioTimeout)
		if dl, ok := ctx.Deadline(); ok && dl.Before(d) {
			d = dl
		}
		_ = c.cmd.SetReadDeadline(d)
		_ = c.cmd.SetWriteDeadline(d)
	}
	setDeadlines()

	doneCh := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		defer close(doneCh)
		_ = c.cmd.SetDeadline(time.Now())
	})
	var doneOnce sync.Once
	done = func() {
		// Wait for any started AfterFunc callback before clearing deadlines so it cannot stomp them later.
		doneOnce.Do(func() {
			if !stopCancel() {
				<-doneCh
			}
			_ = c.cmd.SetDeadline(time.Time{})
		})
	}

	// wrapWriteErr reports context cancellation in preference to a deadline-induced socket error
	// so callers reliably observe context.Canceled / context.DeadlineExceeded.
	wrapWriteErr = func(label string, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("operation 0x%04x canceled: %w", op, ctxErr)
		}
		var ne net.Error
		if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) && errors.As(err, &ne) && ne.Timeout() {
			return fmt.Errorf("operation 0x%04x canceled: %w", op, context.DeadlineExceeded)
		}
		return fmt.Errorf("%s: %w", label, err)
	}
	return setDeadlines, wrapWriteErr, done
}

func (c *Conn) streamDataOut(ctx context.Context, op uint16, txID uint32, dataOut io.Reader, dataOutLen uint64, setOpDeadlines func(), wrapWriteErr func(string, error) error) error {
	const chunkSize = 64 * 1024
	bufA := make([]byte, chunkSize)
	bufB := make([]byte, chunkSize)
	cur, next := bufA, bufB
	curN, curErr := readStreamChunk(dataOut, cur)
	if curErr != nil && !errors.Is(curErr, io.EOF) {
		return wrapWriteErr("reading dataOut stream", curErr)
	}
	var sent uint64
	for {
		nextN, nextErr := readStreamChunk(dataOut, next)
		if nextErr != nil && !errors.Is(nextErr, io.EOF) {
			return wrapWriteErr("reading dataOut stream", nextErr)
		}
		last := nextN == 0 && errors.Is(nextErr, io.EOF)
		chunk := cur[:curN]
		if dataOutLen != UnknownDataLength && sent+uint64(len(chunk)) > dataOutLen {
			return fmt.Errorf("operation 0x%04x data-out exceeds declared length %d after %d bytes", op, dataOutLen, sent)
		}
		setOpDeadlines()
		if last {
			if dataOutLen != UnknownDataLength && sent+uint64(len(chunk)) != dataOutLen {
				return fmt.Errorf("operation 0x%04x data-out underrun: stream ended after %d of %d bytes", op, sent+uint64(len(chunk)), dataOutLen)
			}
			if err := wire.WritePacket(c.cmd, wire.PktEndData, wire.EncodeDataPacket(txID, chunk)); err != nil {
				return wrapWriteErr("writing EndData packet", err)
			}
			return nil
		}
		if len(chunk) > 0 {
			if err := wire.WritePacket(c.cmd, wire.PktData, wire.EncodeDataPacket(txID, chunk)); err != nil {
				return wrapWriteErr("writing Data packet", err)
			}
		}
		sent += uint64(len(chunk))
		cur, next = next, cur
		curN = nextN
		if err := ctx.Err(); err != nil {
			return wrapWriteErr("streaming dataOut", err)
		}
	}
}

func readStreamChunk(r io.Reader, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if err != nil {
			if errors.Is(err, io.EOF) {
				return n, io.EOF
			}
			return n, err
		}
	}
	return n, nil
}

func (c *Conn) readOpResponse(ctx context.Context, op uint16, txID uint32, dst io.Writer, setOpDeadlines func(), done func()) ([]uint32, error) {
	var expected uint64
	gotStart := false
	var received uint64
	for {
		setOpDeadlines()
		if err := ctx.Err(); err != nil {
			done()
			return c.cancelAndDrainOp(op, txID, err)
		}
		pt, body, err := wire.ReadPacket(c.cmd, wire.MaxPacketSize)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				done()
				return c.cancelAndDrainOp(op, txID, ctxErr)
			}
			// Socket read deadline can trip microseconds before ctx.Err() is published.
			var ne net.Error
			if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) && errors.As(err, &ne) && ne.Timeout() {
				done()
				return c.cancelAndDrainOp(op, txID, context.DeadlineExceeded)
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
			code, evTxID, evParams, derr := wire.DecodeEvent(body)
			if derr == nil {
				c.deliverEvent(Event{Code: code, TransactionID: evTxID, Params: evParams})
			}
		default:
			return nil, &ProtocolError{Msg: fmt.Sprintf("unexpected packet type %d during operation response", pt)}
		}
	}
}

// cancelAndDrainOp resyncs the command socket after mid-operation ctx cancel via CIPA Cancel
// and draining through the matching OperationResponse; on drain failure it closes the connection.
func (c *Conn) cancelAndDrainOp(op uint16, txID uint32, cause error) ([]uint32, error) {
	const drainTimeout = 250 * time.Millisecond
	deadline := time.Now().Add(drainTimeout)
	c.cmdWriteMu.Lock()
	_ = c.cmd.SetWriteDeadline(deadline)
	writeErr := wire.WritePacket(c.cmd, wire.PktCancel, wire.EncodeUint32Body(txID))
	c.cmdWriteMu.Unlock()
	if writeErr != nil {
		_ = c.Close()
		return nil, fmt.Errorf("operation 0x%04x canceled (connection closed): %w", op, cause)
	}
	_ = c.cmd.SetReadDeadline(deadline)
	for {
		pt, body, err := wire.ReadPacket(c.cmd, wire.MaxPacketSize)
		if err != nil {
			_ = c.Close()
			return nil, fmt.Errorf("operation 0x%04x canceled (connection closed): %w", op, cause)
		}
		if pt == wire.PktOperationResponse {
			_, rtx, _, derr := wire.DecodeOpResponse(body)
			if derr == nil && rtx == txID {
				_ = c.cmd.SetDeadline(time.Time{})
				return nil, fmt.Errorf("operation 0x%04x canceled: %w", op, cause)
			}
		}
	}
}

// ExecBytes runs Exec collecting all inbound data bytes into a returned slice.
func (c *Conn) ExecBytes(ctx context.Context, op uint16, params []uint32, dataOut []byte) ([]byte, []uint32, error) {
	var buf bytes.Buffer
	rparams, err := c.Exec(ctx, op, params, dataOut, &buf)
	return buf.Bytes(), rparams, err
}

// CancelTransaction sends a CIPA Cancel packet (type 11, 12-byte packet carrying txID) on
// BOTH the Data/Command and Event TCP connections per CIPA DC-X005 §2.3.12 and §2.7.1.
// It does not acquire cmdMu, so it can be called from another goroutine while an Exec or
// ExecStream call is blocked; outbound socket writes are serialized with cmdWriteMu and
// evWriteMu. Callers pass the transaction ID of the in-flight operation (see LastTransactionID).
//
// For a cancelled synchronous operation the responder answers with OperationResponse
// Transaction_Cancelled (0x201F), surfaced by Exec as *ResponseError. For an asynchronous
// operation (§2.7.3, e.g. InitiateOpenCapture) completion is instead reported by a PTP event
// on Events().
func (c *Conn) CancelTransaction(ctx context.Context, txID uint32) error {
	if c.closedFl.Load() {
		return errors.New("ptpip: connection is closed")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ptpip: cancel transaction %d: %w", txID, err)
	}
	d := time.Now().Add(c.cfg.ioTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(d) {
		d = dl
	}
	body := wire.EncodeUint32Body(txID)

	c.cmdWriteMu.Lock()
	_ = c.cmd.SetWriteDeadline(d)
	cmdErr := wire.WritePacket(c.cmd, wire.PktCancel, body)
	_ = c.cmd.SetWriteDeadline(time.Time{})
	c.cmdWriteMu.Unlock()

	c.evWriteMu.Lock()
	_ = c.ev.SetWriteDeadline(d)
	evErr := wire.WritePacket(c.ev, wire.PktCancel, body)
	_ = c.ev.SetWriteDeadline(time.Time{})
	c.evWriteMu.Unlock()

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ptpip: cancel transaction %d: %w", txID, err)
	}
	if cmdErr != nil || evErr != nil {
		return fmt.Errorf("ptpip: writing cancel for transaction %d: %w", txID, errors.Join(cmdErr, evErr))
	}
	return nil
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
