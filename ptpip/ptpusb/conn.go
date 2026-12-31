package ptpusb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
)

const responseOK uint16 = 0x2001

// Device abstracts USB bulk, interrupt and control transfers to one Still Image interface.
// Control writes data to device when req.RequestType&0x80 == 0, otherwise reads into data
// returning byte count. Implementations must unblock pending reads on Close and honor ctx.
type Device interface {
	BulkOut(ctx context.Context, p []byte) (int, error)
	BulkIn(ctx context.Context, p []byte) (int, error)
	InterruptIn(ctx context.Context, p []byte) (int, error)
	Control(ctx context.Context, req ControlRequest, data []byte) (int, error)
	ClearHalt(endpoint uint8) error
	Close() error
}

// Event is an asynchronous PTP event container received on the USB interrupt pipe.
type Event struct {
	Code          uint16
	TransactionID uint32
	Params        []uint32
}

type options struct {
	maxPacket    int
	maxContainer uint32
	ioTimeout    time.Duration
	interfaceNum uint16
	bulkInEP     uint8
	bulkOutEP    uint8
	logger       *slog.Logger
}

// Option configures a USB PTP transport.
type Option func(*options)

// WithMaxPacketSize sets bulk endpoint wMaxPacketSize (default 512).
func WithMaxPacketSize(n int) Option {
	return func(o *options) {
		if n > 0 {
			o.maxPacket = n
		}
	}
}

// WithMaxContainerSize caps accepted inbound container length (default 64 MiB).
func WithMaxContainerSize(n uint32) Option {
	return func(o *options) {
		if n >= HeaderLen {
			o.maxContainer = n
		}
	}
}

// WithIOTimeout sets per-operation timeout when ctx has no earlier deadline (default 20s).
func WithIOTimeout(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.ioTimeout = d
		}
	}
}

// WithInterfaceNumber sets wIndex interface number for class-specific requests.
func WithInterfaceNumber(n uint16) Option {
	return func(o *options) { o.interfaceNum = n }
}

// WithEndpoints sets bulk IN and OUT endpoint addresses for ClearHalt recovery.
func WithEndpoints(bulkIn, bulkOut uint8) Option {
	return func(o *options) {
		o.bulkInEP = bulkIn
		o.bulkOutEP = bulkOut
	}
}

// WithLogger sets structured logger (default discard).
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		if l != nil {
			o.logger = l
		}
	}
}

// Conn is a PIMA 15740 USB PTP transport; it satisfies ptp.Transporter.
type Conn struct {
	dev Device
	cfg options

	txCounter atomic.Uint32
	lastTxID  atomic.Uint32
	cmdMu     sync.Mutex

	events   chan Event
	stopCh   chan struct{}
	evDone   chan struct{}
	closedFl atomic.Bool
	brokenFl atomic.Bool
	closeOne sync.Once
	dropped  atomic.Uint64
}

// Open wraps an open USB device interface and starts the interrupt event reader.
func Open(dev Device, opts ...Option) (*Conn, error) {
	if dev == nil {
		return nil, errors.New("ptpusb: nil Device")
	}
	o := options{
		maxPacket:    DefaultPacketSize,
		maxContainer: defaultMaxContainer,
		ioTimeout:    20 * time.Second,
		logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, opt := range opts {
		opt(&o)
	}
	c := &Conn{
		dev:    dev,
		cfg:    o,
		events: make(chan Event, 64),
		stopCh: make(chan struct{}),
		evDone: make(chan struct{}),
	}
	go c.eventLoop()
	return c, nil
}

// Events returns the asynchronous event channel (closed on Conn.Close).
func (c *Conn) Events() <-chan Event { return c.events }

// DroppedEvents returns count of events dropped due to full buffer.
func (c *Conn) DroppedEvents() uint64 { return c.dropped.Load() }

// LastTransactionID returns the TransactionID allocated by the most recent Exec call
// (0 before any operation or immediately after OpenSession).
func (c *Conn) LastTransactionID() uint32 { return c.lastTxID.Load() }

func (c *Conn) nextTxID() uint32 {
	for {
		v := c.txCounter.Add(1)
		if v != 0 && v != ^uint32(0) {
			return v
		}
	}
}

func (c *Conn) opContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, c.cfg.ioTimeout)
}

func (c *Conn) eventLoop() {
	defer close(c.evDone)
	defer close(c.events)

	buf := make([]byte, max(c.cfg.maxPacket, 256))
	var pend []byte
	for !c.closedFl.Load() {
		n, err := c.dev.InterruptIn(context.Background(), buf)
		if err != nil || n <= 0 {
			if c.closedFl.Load() {
				return
			}
			select {
			case <-c.stopCh:
				return
			case <-time.After(5 * time.Millisecond):
				continue
			}
		}
		pend = append(pend, buf[:n]...)
		for len(pend) >= HeaderLen {
			declLen := binary.LittleEndian.Uint32(pend[0:4])
			typ := binary.LittleEndian.Uint16(pend[4:6])
			if declLen < HeaderLen || declLen > c.cfg.maxContainer {
				pend = pend[1:]
				continue
			}
			if uint32(len(pend)) < declLen {
				break
			}
			if typ == TypeEvent {
				code := binary.LittleEndian.Uint16(pend[6:8])
				tx := binary.LittleEndian.Uint32(pend[8:12])
				body := pend[HeaderLen:declLen]
				if len(body)%4 == 0 && len(body)/4 <= MaxParams {
					ps := make([]uint32, len(body)/4)
					for i := range ps {
						ps[i] = binary.LittleEndian.Uint32(body[i*4:])
					}
					select {
					case c.events <- Event{Code: code, TransactionID: tx, Params: ps}:
					default:
						c.dropped.Add(1)
					}
				}
			}
			pend = append([]byte(nil), pend[declLen:]...)
		}
	}
}

// writePhase writes bytes in maxPacketSize USB bulk packets, appending a ZLP packet when length
// is an exact multiple of maxPacketSize as required by PIMA Section D.7.
func (c *Conn) writePhase(ctx context.Context, b []byte) error {
	mp := c.cfg.maxPacket
	for off := 0; off < len(b); {
		end := min(off+mp, len(b))
		chunk := b[off:end]
		written := 0
		for written < len(chunk) {
			n, err := c.dev.BulkOut(ctx, chunk[written:])
			if err != nil {
				return err
			}
			if n <= 0 {
				return io.ErrShortWrite
			}
			written += n
		}
		off = end
	}
	if len(b)%mp == 0 {
		if _, err := c.dev.BulkOut(ctx, []byte{}); err != nil {
			return fmt.Errorf("ptpusb: writing ZLP terminator: %w", err)
		}
	}
	return nil
}

// bulkStream reads exact container byte counts from USB bulk packets. Every USB read requests
// max(maxPacket, 1024) bytes so a full packet holding header+payload is never truncated by the URB.
type bulkStream struct {
	c   *Conn
	buf []byte
	pos int
}

func (s *bulkStream) fill(ctx context.Context) error {
	tmp := make([]byte, max(s.c.cfg.maxPacket, 1024))
	for {
		n, err := s.c.dev.BulkIn(ctx, tmp)
		if err != nil {
			return err
		}
		if n > 0 {
			s.buf = append(s.buf, tmp[:n]...)
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

func (s *bulkStream) readBytes(ctx context.Context, n uint32, dst io.Writer) (uint64, error) {
	need := int(n)
	var written uint64
	for need > 0 {
		if s.pos >= len(s.buf) {
			s.buf = s.buf[:0]
			s.pos = 0
			if err := s.fill(ctx); err != nil {
				return written, err
			}
		}
		avail := len(s.buf) - s.pos
		take := min(avail, need)
		if dst != nil {
			m, err := dst.Write(s.buf[s.pos : s.pos+take])
			written += uint64(m)
			s.pos += m
			need -= m
			if err != nil {
				return written, err
			}
			if m != take {
				return written, io.ErrShortWrite
			}
		} else {
			s.pos += take
			need -= take
			written += uint64(take)
		}
	}
	return written, nil
}

func (s *bulkStream) remainingBuffered() int { return len(s.buf) - s.pos }

// Exec runs one PIMA 15740 USB operation over the bulk pipe (satisfies ptp.Transporter).
func (c *Conn) Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	if len(params) > MaxParams {
		return nil, fmt.Errorf("ptpusb: %d parameters exceeds %d", len(params), MaxParams)
	}
	c.cmdMu.Lock()
	defer c.cmdMu.Unlock()

	if c.closedFl.Load() {
		return nil, errors.New("ptpusb: transport is closed")
	}
	if c.brokenFl.Load() {
		return nil, errors.New("ptpusb: transport in unrecoverable state after earlier error; reopen device")
	}
	if dst == nil {
		dst = io.Discard
	}

	opctx, cancel := c.opContext(ctx)
	defer cancel()
	var txID uint32
	if op != 0x1002 { // OpenSession uses transaction zero (PIMA 9.3.1).
		txID = c.nextTxID()
	}
	c.lastTxID.Store(txID)

	cmdBlk, _ := encodeCommand(op, txID, params)
	if err := c.writePhase(opctx, cmdBlk); err != nil {
		return nil, c.failOp(txID, ctx, fmt.Errorf("ptpusb: writing command block: %w", err))
	}
	if dataOut != nil {
		dataBlk, _ := encodeData(op, txID, dataOut)
		if err := c.writePhase(opctx, dataBlk); err != nil {
			return nil, c.failOp(txID, ctx, fmt.Errorf("ptpusb: writing data out block: %w", err))
		}
	}

	stream := &bulkStream{c: c}
	gotData := false
	for {
		hdr := make([]byte, HeaderLen)
		if err := c.readExactInto(opctx, stream, hdr); err != nil {
			return nil, c.failOp(txID, ctx, fmt.Errorf("ptpusb: reading response/data header: %w", err))
		}
		declLen, typ, code, rtx, err := decodeHeader(hdr)
		if err != nil || declLen > c.cfg.maxContainer {
			if err == nil {
				err = fmt.Errorf("declared container length %d exceeds cap %d", declLen, c.cfg.maxContainer)
			}
			return nil, c.failOp(txID, ctx, &ptpip.ProtocolError{Msg: err.Error()})
		}
		bodyLen := declLen - HeaderLen
		switch typ {
		case TypeData:
			if code != op || rtx != txID || gotData {
				return nil, c.failOp(txID, ctx, &ptpip.ProtocolError{Msg: fmt.Sprintf("unexpected Data block code=0x%x tx=%d (want op=0x%x tx=%d)", code, rtx, op, txID)})
			}
			gotData = true
			if _, err := stream.readBytes(opctx, bodyLen, dst); err != nil {
				return nil, c.failOp(txID, ctx, fmt.Errorf("ptpusb: streaming data payload: %w", err))
			}
		case TypeResponse:
			if rtx != txID {
				return nil, c.failOp(txID, ctx, &ptpip.ProtocolError{Msg: fmt.Sprintf("Response transaction ID %d != %d", rtx, txID)})
			}
			if bodyLen%4 != 0 || bodyLen/4 > MaxParams {
				return nil, c.failOp(txID, ctx, &ptpip.ProtocolError{Msg: fmt.Sprintf("invalid Response payload length %d", bodyLen)})
			}
			body := make([]byte, bodyLen)
			if err := c.readExactInto(opctx, stream, body); err != nil {
				return nil, c.failOp(txID, ctx, fmt.Errorf("ptpusb: reading response params: %w", err))
			}
			if stream.remainingBuffered() != 0 {
				return nil, c.failOp(txID, ctx, &ptpip.ProtocolError{Msg: fmt.Sprintf("%d trailing bytes after Response block", stream.remainingBuffered())})
			}
			rparams := make([]uint32, bodyLen/4)
			for i := range rparams {
				rparams[i] = binary.LittleEndian.Uint32(body[i*4:])
			}
			if code != responseOK {
				return nil, &ptpip.ResponseError{Op: op, Code: code, Params: rparams}
			}
			if op == 0x1002 {
				c.txCounter.Store(0)
				c.lastTxID.Store(0)
			}
			return rparams, nil
		default:
			return nil, c.failOp(txID, ctx, &ptpip.ProtocolError{Msg: fmt.Sprintf("unexpected container type %d on USB bulk IN stream", typ)})
		}
	}
}

func (c *Conn) readExactInto(ctx context.Context, s *bulkStream, dst []byte) error {
	w := &sliceWriter{buf: dst}
	_, err := s.readBytes(ctx, uint32(len(dst)), w)
	return err
}

type sliceWriter struct {
	buf []byte
	off int
}

func (w *sliceWriter) Write(p []byte) (int, error) {
	n := copy(w.buf[w.off:], p)
	w.off += n
	return n, nil
}

// ExecBytes runs Exec and collects inbound data into a byte slice.
func (c *Conn) ExecBytes(ctx context.Context, op uint16, params []uint32, dataOut []byte) ([]byte, []uint32, error) {
	var buf bytes.Buffer
	rparams, err := c.Exec(ctx, op, params, dataOut, &buf)
	return buf.Bytes(), rparams, err
}

// failOp performs PIMA best-effort cancellation and GetDeviceStatus recovery after a failed
// transaction so the next command starts from a clean Idle state when possible.
func (c *Conn) failOp(txID uint32, origCtx context.Context, cause error) error {
	c.brokenFl.Store(true)
	if c.closedFl.Load() {
		return cause
	}
	rc, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer rcancel()
	// Attempt Cancel Request and poll status; clear internal pipe leftovers on success.
	err := c.CancelTransaction(rc, txID)
	if err == nil {
		c.brokenFl.Store(false)
	}
	if origCtx.Err() != nil {
		return fmt.Errorf("%w: %w", origCtx.Err(), cause)
	}
	return cause
}

// CancelTransaction sends PIMA class-specific Cancel Request (0x64, payload 0x4001 + txID)
// and polls Get Device Status (0x67) until device returns OK (0x2001) per Section D.9.
func (c *Conn) CancelTransaction(ctx context.Context, txID uint32) error {
	payload := encodeCancelData(txID)
	req := ControlRequest{
		RequestType: 0x21, Request: ReqCancel, Value: 0,
		Index: c.cfg.interfaceNum, Length: uint16(len(payload)),
	}
	if _, err := c.dev.Control(ctx, req, payload); err != nil {
		return fmt.Errorf("ptpusb: CancelRequest control failed: %w", err)
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		code, _, err := c.GetDeviceStatus(ctx)
		if err == nil && code == responseOK {
			return nil
		}
		select {
		case <-ctx.Done():
			if err != nil {
				return fmt.Errorf("ptpusb: cancel status poll timed out: %w (last err %w)", ctx.Err(), err)
			}
			return fmt.Errorf("ptpusb: cancel status poll did not reach OK: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// DeviceReset issues PIMA Device Reset Request (0x66) and clears bulk endpoint halts.
// Per PIMA Section D.5.2.3 this closes active PTP sessions on the device.
func (c *Conn) DeviceReset(ctx context.Context) error {
	req := ControlRequest{
		RequestType: 0x21, Request: ReqDeviceReset, Value: 0,
		Index: c.cfg.interfaceNum, Length: 0,
	}
	if _, err := c.dev.Control(ctx, req, nil); err != nil {
		return fmt.Errorf("ptpusb: DeviceReset failed: %w", err)
	}
	if c.cfg.bulkInEP != 0 {
		_ = c.dev.ClearHalt(c.cfg.bulkInEP)
	}
	if c.cfg.bulkOutEP != 0 {
		_ = c.dev.ClearHalt(c.cfg.bulkOutEP)
	}
	return nil
}

// GetDeviceStatus issues PIMA Get Device Status Request (0x67) returning response code and params.
func (c *Conn) GetDeviceStatus(ctx context.Context) (uint16, []uint32, error) {
	buf := make([]byte, 64)
	req := ControlRequest{
		RequestType: 0xA1, Request: ReqGetDeviceStatus, Value: 0,
		Index: c.cfg.interfaceNum, Length: uint16(len(buf)),
	}
	n, err := c.dev.Control(ctx, req, buf)
	if err != nil {
		return 0, nil, fmt.Errorf("ptpusb: GetDeviceStatus failed: %w", err)
	}
	return parseDeviceStatus(buf[:n])
}

// GetExtendedEventData issues PIMA Get Extended Event Data (0x65).
func (c *Conn) GetExtendedEventData(ctx context.Context, maxLen uint16) (uint16, uint32, []uint32, error) {
	if maxLen == 0 {
		maxLen = 256
	}
	buf := make([]byte, maxLen)
	req := ControlRequest{
		RequestType: 0xA1, Request: ReqGetExtendedEventData, Value: 0,
		Index: c.cfg.interfaceNum, Length: maxLen,
	}
	n, err := c.dev.Control(ctx, req, buf)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("ptpusb: GetExtendedEventData failed: %w", err)
	}
	return parseExtendedEventData(buf[:n])
}

// Close shuts the USB device handle and stops the interrupt reader. Safe to call repeatedly.
func (c *Conn) Close() error {
	c.closeOne.Do(func() {
		c.closedFl.Store(true)
		close(c.stopCh)
		_ = c.dev.Close()
		select {
		case <-c.evDone:
		case <-time.After(2 * time.Second):
		}
	})
	return nil
}
