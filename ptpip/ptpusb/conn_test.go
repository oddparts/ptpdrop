package ptpusb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type ctrlCall struct {
	req  ControlRequest
	data []byte
}

// simUSBDevice speaks raw PIMA USB bulk packets at endpoint level, chunking container bytes
// into maxPacketSize packets and inserting short/ZLP packet phase terminators per PIMA D.7.
type simUSBDevice struct {
	mp          int
	mu          sync.Mutex
	inQ         chan []byte
	intQ        chan []byte
	closed      chan struct{}
	closeOnce   sync.Once
	cmds        []uint16
	ctrls       []ctrlCall
	halts       []uint8
	sawZLP      int
	statusQueue []uint16
	failCancel  bool
	wrongTxOnce bool

	curOut           []byte
	echoTx           uint32
	expectingDataOut bool
	dataOutPayloads  [][]byte
	echoBackData     bool
	files            map[uint32][]byte
	names            map[uint32]string
}

func newSimUSBDevice(mp int) *simUSBDevice {
	return &simUSBDevice{
		mp:     mp,
		inQ:    make(chan []byte, 512),
		intQ:   make(chan []byte, 64),
		closed: make(chan struct{}),
		files:  map[uint32][]byte{},
		names:  map[uint32]string{},
	}
}

func (s *simUSBDevice) enqueuePhasePackets(b []byte) {
	for off := 0; off < len(b); off += s.mp {
		end := min(off+s.mp, len(b))
		pkt := append([]byte(nil), b[off:end]...)
		s.inQ <- pkt
	}
	if len(b)%s.mp == 0 {
		s.inQ <- []byte{} // ZLP terminator
	}
}

func (s *simUSBDevice) enqueueResponse(tx uint32, code uint16, params []uint32, op uint16, data []byte, hasData bool) {
	if hasData {
		db, _ := encodeData(op, tx, data)
		s.enqueuePhasePackets(db)
	}
	body := make([]byte, 4*len(params))
	for i, p := range params {
		binary.LittleEndian.PutUint32(body[i*4:], p)
	}
	rb, _ := encodeContainer(TypeResponse, code, tx, body)
	s.enqueuePhasePackets(rb)
}

func (s *simUSBDevice) handleCommandPhase(raw []byte) {
	l, typ, code, tx, err := decodeHeader(raw[:HeaderLen])
	if err != nil || typ != TypeCommand || int(l) != len(raw) {
		return
	}
	params, _ := (&Container{Payload: raw[HeaderLen:]}).Params()
	s.mu.Lock()
	s.cmds = append(s.cmds, code)
	s.mu.Unlock()

	if s.wrongTxOnce {
		s.wrongTxOnce = false
		s.enqueueResponse(tx+999, 0x2001, nil, code, nil, false)
		return
	}

	switch code {
	case ptp.OpOpenSession:
		s.enqueueResponse(tx, 0x2001, nil, code, nil, false)
	case ptp.OpCloseSession:
		s.enqueueResponse(tx, 0x2001, nil, code, nil, false)
	case ptp.OpGetDeviceInfo:
		di := &ptp.DeviceInfo{StandardVersion: 100, Model: "SimUSB", Manufacturer: "OddParts", SerialNumber: "USB1", VendorExtensionDesc: ""}
		s.enqueueResponse(tx, 0x2001, nil, code, ptp.MarshalDeviceInfo(di), true)
	case ptp.OpGetStorageIDs:
		s.enqueueResponse(tx, 0x2001, nil, code, ptp.MarshalStorageIDs([]uint32{0x10001}), true)
	case ptp.OpGetObjectHandles:
		var hs []uint32
		for h := range s.files {
			hs = append(hs, h)
		}
		s.enqueueResponse(tx, 0x2001, nil, code, ptp.MarshalStorageIDs(hs), true)
	case ptp.OpGetObjectInfo:
		h := params[0]
		si := &ptp.ObjectInfo{
			StorageID: 0x10001, Format: 0x3801, Size: uint64(len(s.files[h])), Filename: s.names[h],
			CaptureDateRaw: "20261229T120000", ModificationDateRaw: "20261229T120000",
		}
		s.enqueueResponse(tx, 0x2001, nil, code, ptp.MarshalObjectInfo(si), true)
	case ptp.OpGetPartialObject:
		h, off, sz := params[0], params[1], params[2]
		fb := s.files[h]
		end := min(int(off+sz), len(fb))
		start := min(int(off), len(fb))
		s.enqueueResponse(tx, 0x2001, nil, code, fb[start:end], true)
	case ptp.OpGetObject:
		s.enqueueResponse(tx, 0x2001, nil, code, s.files[params[0]], true)
	case 0x9001: // custom data-out echo op: signal expecting Data Block by enqueueing nothing yet
		_ = params
		// Store pending echo state; handleDataPhase will respond.
		s.echoTx = tx
		s.expectingDataOut = true
	default:
		s.enqueueResponse(tx, 0x2005, nil, code, nil, false)
	}
}

func (s *simUSBDevice) handleDataPhase(raw []byte) {
	l, typ, code, tx, err := decodeHeader(raw[:HeaderLen])
	if err != nil || typ != TypeData || int(l) != len(raw) {
		return
	}
	s.dataOutPayloads = append(s.dataOutPayloads, append([]byte(nil), raw[HeaderLen:]...))
	s.enqueueResponse(tx, 0x2001, []uint32{uint32(len(raw) - HeaderLen)}, code, raw[HeaderLen:], s.echoBackData)
	s.echoBackData = false
	s.expectingDataOut = false
}

func (s *simUSBDevice) BulkOut(ctx context.Context, p []byte) (int, error) {
	select {
	case <-s.closed:
		return 0, io.ErrClosedPipe
	default:
	}
	s.mu.Lock()
	if len(p) == 0 {
		s.sawZLP++
	} else if len(p) < s.mp {
		s.sawZLP++ // short packet phase end marker
	}
	// Accumulate raw phase bytes in curOut; phase boundary flushes into handler.
	s.curOut = append(s.curOut, p...)
	isEnd := len(p) == 0 || len(p) < s.mp
	cur := append([]byte(nil), s.curOut...)
	if isEnd {
		s.curOut = s.curOut[:0]
	}
	expectingData := s.expectingDataOut
	s.mu.Unlock()

	if isEnd && len(cur) > 0 {
		if expectingData {
			s.handleDataPhase(cur)
		} else {
			s.handleCommandPhase(cur)
		}
	}
	return len(p), nil
}

func (s *simUSBDevice) BulkIn(ctx context.Context, p []byte) (int, error) {
	for {
		select {
		case pkt := <-s.inQ:
			if len(pkt) == 0 {
				return 0, nil // ZLP
			}
			if len(pkt) > len(p) {
				return 0, fmt.Errorf("URB buffer %d truncated USB packet %d", len(p), len(pkt))
			}
			return copy(p, pkt), nil
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-s.closed:
			return 0, io.ErrClosedPipe
		}
	}
}

func (s *simUSBDevice) InterruptIn(ctx context.Context, p []byte) (int, error) {
	select {
	case pkt := <-s.intQ:
		return copy(p, pkt), nil
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-s.closed:
		return 0, io.ErrClosedPipe
	}
}

func (s *simUSBDevice) Control(ctx context.Context, req ControlRequest, data []byte) (int, error) {
	s.mu.Lock()
	s.ctrls = append(s.ctrls, ctrlCall{req: req, data: append([]byte(nil), data...)})
	failCancel := s.failCancel
	s.mu.Unlock()

	if failCancel && req.Request == ReqCancel {
		return 0, errors.New("control pipe broken")
	}
	switch req.Request {
	case ReqCancel:
		return len(data), nil
	case ReqGetDeviceStatus:
		code := uint16(0x2001)
		s.mu.Lock()
		if len(s.statusQueue) > 0 {
			code = s.statusQueue[0]
			s.statusQueue = s.statusQueue[1:]
		}
		s.mu.Unlock()
		binary.LittleEndian.PutUint16(data[0:2], 4)
		binary.LittleEndian.PutUint16(data[2:4], code)
		return 4, nil
	case ReqGetExtendedEventData:
		b := make([]byte, 16)
		binary.LittleEndian.PutUint16(b[0:2], 0x4002)
		binary.LittleEndian.PutUint32(b[2:6], 0)
		binary.LittleEndian.PutUint16(b[6:8], 1)
		binary.LittleEndian.PutUint16(b[8:10], 4)
		binary.LittleEndian.PutUint32(b[10:14], 77)
		return copy(data, b[:14]), nil
	default:
		return len(data), nil
	}
}

func (s *simUSBDevice) ClearHalt(ep uint8) error {
	s.mu.Lock()
	s.halts = append(s.halts, ep)
	s.mu.Unlock()
	return nil
}

func (s *simUSBDevice) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func (s *simUSBDevice) EmitEvent(code uint16, tx uint32, params ...uint32) {
	body := make([]byte, 4*len(params))
	for i, p := range params {
		binary.LittleEndian.PutUint32(body[i*4:], p)
	}
	b, _ := encodeContainer(TypeEvent, code, tx, body)
	s.intQ <- b
}

func (s *simUSBDevice) HandleCommandPhaseShim(raw []byte) {
	s.handleCommandPhase(raw)
}

func TestUSBOverPTPClientFullSessionAndEvents(t *testing.T) {
	dev := newSimUSBDevice(32)
	f1 := bytes.Repeat([]byte{0x31}, 5000)
	f2 := bytes.Repeat([]byte{0x72}, 2048)
	dev.files[10] = f1
	dev.names[10] = "IMG_0010.JPG"
	dev.files[11] = f2
	dev.names[11] = "IMG_0011.CR2"

	conn, err := Open(dev, WithMaxPacketSize(32), WithInterfaceNumber(2), WithEndpoints(0x81, 0x02), WithIOTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cli := ptp.NewClient(conn)
	if err := canon.OpenSession(ctx, cli, canon.SessionOpts{SessionID: 1}); err != nil {
		t.Fatalf("OpenSession over USB: %v", err)
	}
	sids, err := cli.GetStorageIDs(ctx)
	if err != nil || len(sids) != 1 || sids[0] != 0x10001 {
		t.Fatalf("GetStorageIDs = %v, %v", sids, err)
	}
	di, err := cli.GetDeviceInfo(ctx)
	if err != nil || di.Model != "SimUSB" {
		t.Fatalf("GetDeviceInfo = %+v, %v", di, err)
	}
	hs, err := cli.AllObjectHandles(ctx, sids[0])
	if err != nil || len(hs) != 2 {
		t.Fatalf("AllObjectHandles = %v, %v", hs, err)
	}
	inf, err := cli.GetObjectInfo(ctx, 10)
	if err != nil || inf.Filename != "IMG_0010.JPG" {
		t.Fatalf("GetObjectInfo = %+v, %v", inf, err)
	}

	// Partial read sized so Data Block length (12 + 20 = 32) is exact maxPacketSize -> ZLP on IN.
	var part bytes.Buffer
	n, err := cli.GetPartialObject(ctx, 10, 100, 20, &part)
	if err != nil || n != 20 || !bytes.Equal(part.Bytes(), f1[100:120]) {
		t.Fatalf("GetPartialObject = %d %v", n, err)
	}

	var full bytes.Buffer
	if _, err := cli.GetObject(ctx, 10, &full); err != nil || !bytes.Equal(full.Bytes(), f1) {
		t.Fatalf("GetObject mismatch (n=%d, err=%v)", full.Len(), err)
	}
	var full2 bytes.Buffer
	if _, err := cli.GetObject(ctx, 11, &full2); err != nil || !bytes.Equal(full2.Bytes(), f2) {
		t.Fatalf("GetObject 2 mismatch: %v", err)
	}
	if err := cli.CloseSession(ctx); err != nil {
		t.Fatalf("CloseSession: %v", err)
	}

	// Event container on interrupt pipe with odd multiple sizes.
	dev.EmitEvent(0x4002, 0xFFFFFFFF, 10, 0x10001)
	select {
	case ev := <-conn.Events():
		if ev.Code != 0x4002 || ev.TransactionID != 0xFFFFFFFF || len(ev.Params) != 2 || ev.Params[1] != 0x10001 {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for USB interrupt event")
	}
	dev.mu.Lock()
	sawZ := dev.sawZLP
	dev.mu.Unlock()
	if sawZ == 0 {
		t.Fatal("expected ZLP or short packet phase terminators on bulk OUT")
	}
}

func TestUSBResponseErrorTypeMatchesPTPAndPTPIP(t *testing.T) {
	dev := newSimUSBDevice(64)
	conn, err := Open(dev, WithMaxPacketSize(64), WithIOTimeout(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	// 5 params -> command length 32, exact multiple of mp=32 in subtest below; unknown op returns 0x2005.
	_, err = conn.Exec(context.Background(), 0x9999, []uint32{1, 2, 3, 4, 5}, nil, io.Discard)
	if !ptpip.IsResponseCode(err, 0x2005) {
		t.Fatalf("expected ResponseError code 0x2005 for manager/ptp error classification, got %T %v", err, err)
	}
}

func TestUSBDataOutAndClassRequests(t *testing.T) {
	dev := newSimUSBDevice(32)
	dev.echoBackData = true
	conn, err := Open(dev, WithMaxPacketSize(32), WithInterfaceNumber(3), WithEndpoints(0x81, 0x02), WithIOTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	ctx := context.Background()
	payload := bytes.Repeat([]byte{0xcd}, 70)
	var echo bytes.Buffer
	rp, err := conn.Exec(ctx, 0x9001, []uint32{9}, payload, &echo)
	if err != nil {
		t.Fatalf("DataOut Exec: %v", err)
	}
	if !bytes.Equal(echo.Bytes(), payload) || len(rp) != 1 || rp[0] != uint32(len(payload)) {
		t.Fatalf("DataOut echo mismatch: echo=%d rp=%v", echo.Len(), rp)
	}

	dev.statusQueue = []uint16{0x2019, 0x2019, 0x2001}
	if err := conn.CancelTransaction(ctx, 77); err != nil {
		t.Fatalf("CancelTransaction: %v", err)
	}
	dev.mu.Lock()
	var cancelSeen, statusPolls int
	var cancelCall ctrlCall
	for _, cc := range dev.ctrls {
		if cc.req.Request == ReqCancel {
			cancelSeen++
			cancelCall = cc
		}
		if cc.req.Request == ReqGetDeviceStatus {
			statusPolls++
		}
	}
	dev.mu.Unlock()
	if cancelSeen != 1 || statusPolls != 3 {
		t.Fatalf("cancelSeen=%d statusPolls=%d", cancelSeen, statusPolls)
	}
	if cancelCall.req.RequestType != 0x21 || cancelCall.req.Value != 0 || cancelCall.req.Index != 3 || cancelCall.req.Length != 6 {
		t.Fatalf("unexpected cancel setup: %+v", cancelCall.req)
	}
	if len(cancelCall.data) != 6 || binary.LittleEndian.Uint16(cancelCall.data[0:2]) != CancelCode || binary.LittleEndian.Uint32(cancelCall.data[2:6]) != 77 {
		t.Fatalf("unexpected cancel payload: %x", cancelCall.data)
	}

	ecode, _, eps, err := conn.GetExtendedEventData(ctx, 64)
	if err != nil || ecode != 0x4002 || len(eps) != 1 || eps[0] != 77 {
		t.Fatalf("GetExtendedEventData: %x %v %v", ecode, eps, err)
	}

	if err := conn.DeviceReset(ctx); err != nil {
		t.Fatal(err)
	}
	dev.mu.Lock()
	halts := append([]uint8(nil), dev.halts...)
	dev.mu.Unlock()
	if len(halts) != 2 {
		t.Fatalf("expected 2 ClearHalt calls after DeviceReset, got %v", halts)
	}
}

func TestUSBProtocolErrorRecoveryAndBrokenFallback(t *testing.T) {
	// Cooperative simulator: cancel recovery succeeds -> transport usable again.
	dev := newSimUSBDevice(64)
	dev.wrongTxOnce = true
	conn, err := Open(dev, WithMaxPacketSize(64), WithIOTimeout(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Exec(context.Background(), ptp.OpGetStorageIDs, nil, nil, io.Discard); err == nil {
		t.Fatal("expected txID mismatch error")
	}
	var got bytes.Buffer
	rp, err := conn.Exec(context.Background(), ptp.OpGetStorageIDs, nil, nil, &got)
	if err != nil || len(rp) != 0 || got.Len() == 0 {
		t.Fatalf("expected recovery after cancel, got rp=%v err=%v", rp, err)
	}

	// Broken cancel control: transport must mark broken and fail fast without sending more commands.
	dev2 := newSimUSBDevice(64)
	dev2.wrongTxOnce = true
	dev2.failCancel = true
	conn2, _ := Open(dev2, WithMaxPacketSize(64), WithIOTimeout(3*time.Second))
	defer func() { _ = conn2.Close() }()
	_, _ = conn2.Exec(context.Background(), ptp.OpGetStorageIDs, nil, nil, io.Discard)
	dev2.mu.Lock()
	nBefore := len(dev2.cmds)
	dev2.mu.Unlock()
	if _, err := conn2.Exec(context.Background(), ptp.OpGetStorageIDs, nil, nil, io.Discard); err == nil {
		t.Fatal("expected broken-transport fast error")
	}
	dev2.mu.Lock()
	nAfter := len(dev2.cmds)
	dev2.mu.Unlock()
	if nAfter != nBefore {
		t.Fatalf("broken transport sent %d new commands", nAfter-nBefore)
	}
}

func TestUSBParameterLimitAndContainerCap(t *testing.T) {
	dev := newSimUSBDevice(64)
	for i := uint32(0); i < 30; i++ {
		dev.files[100+i] = []byte{1, 2, 3}
		dev.names[100+i] = "A.JPG"
	}
	conn, _ := Open(dev, WithMaxPacketSize(64), WithMaxContainerSize(64), WithIOTimeout(3*time.Second))
	defer func() { _ = conn.Close() }()

	if _, err := conn.Exec(context.Background(), 0x1007, []uint32{1, 2, 3, 4, 5, 6}, nil, io.Discard); err == nil {
		t.Fatal("expected >5 params error before write")
	}
	if _, err := conn.Exec(context.Background(), ptp.OpGetObjectHandles, []uint32{0x10001, 0, 0}, nil, io.Discard); err == nil {
		t.Fatal("expected declared container length exceeding cap to fail")
	}
}
