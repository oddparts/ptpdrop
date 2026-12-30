package ptpip_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"

	ptpip "oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/internal/wire"
)

// rig owns a single-listener mock PTP/IP TCP server goroutine and tracks accepted sockets so
// teardown always closes every fd and joins the goroutine without leaks.
type rig struct {
	t    *testing.T
	ln   net.Listener
	addr string

	mu    sync.Mutex
	conns []net.Conn
	err   error

	done    chan struct{}
	finOnce sync.Once
}

func newRig(t *testing.T, fn func(r *rig) error) *rig {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	r := &rig{t: t, ln: ln, addr: ln.Addr().String(), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		defer func() {
			if v := recover(); v != nil {
				r.setErr(fmt.Errorf("mock server panic: %v", v))
			}
		}()
		if err := fn(r); err != nil {
			r.setErr(err)
		}
	}()
	t.Cleanup(func() { r.finishUp() })
	return r
}

func (r *rig) setErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err == nil {
		r.err = err
	}
}

func (r *rig) track(c net.Conn) net.Conn {
	r.mu.Lock()
	r.conns = append(r.conns, c)
	r.mu.Unlock()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	return c
}

func (r *rig) Accept() (net.Conn, error) {
	if tl, ok := r.ln.(*net.TCPListener); ok {
		_ = tl.SetDeadline(time.Now().Add(5 * time.Second))
	}
	c, err := r.ln.Accept()
	if err != nil {
		return nil, err
	}
	return r.track(c), nil
}

func (r *rig) closeAll() {
	_ = r.ln.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		_ = c.Close()
	}
}

func (r *rig) finishUp() {
	r.finOnce.Do(func() {
		// Give a gracefully terminating handler a brief window to finish its checks before
		// force-closing sockets to unblock any lingering Accept/Read.
		select {
		case <-r.done:
		case <-time.After(750 * time.Millisecond):
			r.closeAll()
		}
		select {
		case <-r.done:
		case <-time.After(3 * time.Second):
			r.closeAll()
			r.t.Errorf("mock server goroutine did not exit")
			return
		}
		r.closeAll()
		r.mu.Lock()
		err := r.err
		r.mu.Unlock()
		if err != nil {
			r.t.Errorf("mock server error: %v", err)
		}
	})
}

func isPeerClosedErr(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.ECONNRESET)
}

// readUntilPeerCloses blocks until the peer closes its end of c; returns an error on timeout.
func readUntilPeerCloses(c net.Conn) error {
	var buf [512]byte
	for {
		_, err := c.Read(buf[:])
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return errors.New("timed out waiting for initiator to close socket")
			}
			if isPeerClosedErr(err) {
				return nil
			}
			return fmt.Errorf("unexpected read error waiting for close: %w", err)
		}
	}
}

func serverHandshake(r *rig, sessionID uint32) (cmd, ev net.Conn, err error) {
	cmd, err = r.Accept()
	if err != nil {
		return nil, nil, err
	}
	pt, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
	if err != nil {
		return nil, nil, fmt.Errorf("read InitCommandRequest: %w", err)
	}
	if pt != wire.PktInitCommandRequest {
		return nil, nil, fmt.Errorf("expected InitCommandRequest (1), got %d", pt)
	}
	if _, _, _, err := wire.DecodeInitCommandRequest(body); err != nil {
		return nil, nil, err
	}
	ack, err := wire.EncodeInitCommandAck(sessionID, [16]byte{0xAA, 0xBB, 0xCC}, "SpecCam", wire.ProtocolVersion1_0)
	if err != nil {
		return nil, nil, err
	}
	if err := wire.WritePacket(cmd, wire.PktInitCommandAck, ack); err != nil {
		return nil, nil, err
	}

	ev, err = r.Accept()
	if err != nil {
		return nil, nil, err
	}
	ept, ebody, err := wire.ReadPacket(ev, wire.MaxPacketSize)
	if err != nil {
		return nil, nil, fmt.Errorf("read InitEventRequest: %w", err)
	}
	sid, derr := wire.DecodeUint32Body(ebody)
	if ept != wire.PktInitEventRequest || derr != nil || sid != sessionID {
		return nil, nil, fmt.Errorf("bad InitEventRequest: type=%d sid=%d err=%w", ept, sid, derr)
	}
	if err := wire.WritePacket(ev, wire.PktInitEventAck, nil); err != nil {
		return nil, nil, err
	}
	ppt, pbody, err := wire.ReadPacket(ev, wire.MaxPacketSize)
	if err != nil {
		return nil, nil, fmt.Errorf("read initial ProbeRequest: %w", err)
	}
	if ppt != wire.PktProbeRequest || len(pbody) != 0 {
		return nil, nil, fmt.Errorf("expected initial ProbeRequest (13), got type=%d len=%d", ppt, len(pbody))
	}
	if err := wire.WritePacket(ev, wire.PktProbeResponse, nil); err != nil {
		return nil, nil, err
	}
	return cmd, ev, nil
}

func dialMock(t *testing.T, addr string, opts ...ptpip.Option) *ptpip.Conn {
	t.Helper()
	base := []ptpip.Option{
		ptpip.WithGUID(ptpip.GUIDFromPairs(0x1122334455667788, 0x99AABBCCDDEEFF00)),
		ptpip.WithIOTimeout(3 * time.Second),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := ptpip.Dial(ctx, addr, append(base, opts...)...)
	if err != nil {
		t.Fatalf("Dial(%s): %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func assertGoroutinesSettle(t *testing.T, base int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if n := runtime.NumGoroutine(); n <= base+1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutines did not settle: base=%d now=%d", base, runtime.NumGoroutine())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// TestInitFailOnInitEventSocket verifies CIPA DC-X005 Clauses 2.2.3.1 and 2.3.5: InitFail (packet
// type 5) on either TCP connection fails establishment, Reason codes 1 and 2 map to IsRejected
// and IsBusy, and the initiator MUST close its Command/Data TCP connection as well as Event TCP.
func TestInitFailOnInitEventSocket(t *testing.T) {
	for _, reason := range []uint32{1, 2, 3} {
		t.Run(fmt.Sprintf("reason_%d", reason), func(t *testing.T) {
			baseGo := runtime.NumGoroutine()
			r := newRig(t, func(r *rig) error {
				cmd, err := r.Accept()
				if err != nil {
					return err
				}
				pt, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
				if err != nil || pt != wire.PktInitCommandRequest {
					return fmt.Errorf("cmd handshake read: pt=%d err=%w", pt, err)
				}
				ack, _ := wire.EncodeInitCommandAck(19, [16]byte{1}, "SpecCam", wire.ProtocolVersion1_0)
				if err := wire.WritePacket(cmd, wire.PktInitCommandAck, ack); err != nil {
					return err
				}
				ev, err := r.Accept()
				if err != nil {
					return err
				}
				ept, ebody, err := wire.ReadPacket(ev, wire.MaxPacketSize)
				if err != nil || ept != wire.PktInitEventRequest {
					return fmt.Errorf("event handshake read: pt=%d err=%w", ept, err)
				}
				if sid, _ := wire.DecodeUint32Body(ebody); sid != 19 {
					return fmt.Errorf("InitEventRequest session = %d, want 19", sid)
				}
				// CIPA Figure 11: Length(4) PacketType(5) Reason(4).
				if err := wire.WritePacket(ev, wire.PktInitFail, wire.EncodeUint32Body(reason)); err != nil {
					return err
				}
				if err := readUntilPeerCloses(ev); err != nil {
					return fmt.Errorf("event socket close: %w", err)
				}
				return readUntilPeerCloses(cmd)
			})

			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			conn, err := ptpip.Dial(ctx, r.addr, ptpip.WithIOTimeout(2*time.Second))
			if err == nil || conn != nil {
				if conn != nil {
					_ = conn.Close()
				}
				t.Fatalf("expected Dial failure for reason %d, got conn=%v err=%v", reason, conn, err)
			}
			var ife *ptpip.InitFailError
			if !errors.As(err, &ife) {
				t.Fatalf("Dial error type = %T (%v), want *ptpip.InitFailError", err, err)
			}
			if ife.Reason != reason {
				t.Errorf("InitFailError.Reason = %d, want %d", ife.Reason, reason)
			}
			if ife.IsRejected() != (reason == 1) || ife.IsBusy() != (reason == 2) {
				t.Errorf("reason %d: IsRejected=%v IsBusy=%v", reason, ife.IsRejected(), ife.IsBusy())
			}
			r.finishUp()
			assertGoroutinesSettle(t, baseGo)
		})
	}
}

func TestInitFailOnInitCommandSocket(t *testing.T) {
	for _, reason := range []uint32{1, 2} {
		baseGo := runtime.NumGoroutine()
		r := newRig(t, func(r *rig) error {
			cmd, err := r.Accept()
			if err != nil {
				return err
			}
			if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil {
				return err
			}
			if err := wire.WritePacket(cmd, wire.PktInitFail, wire.EncodeUint32Body(reason)); err != nil {
				return err
			}
			return readUntilPeerCloses(cmd)
		})
		_, err := ptpip.Dial(context.Background(), r.addr, ptpip.WithIOTimeout(2*time.Second))
		var ife *ptpip.InitFailError
		if !errors.As(err, &ife) || ife.Reason != reason || ife.IsBusy() != (reason == 2) || ife.IsRejected() != (reason == 1) {
			t.Fatalf("reason %d Dial err = %v", reason, err)
		}
		r.finishUp()
		assertGoroutinesSettle(t, baseGo)
	}
}

func TestDialInitEventAckFailureCleansUpCommandSocket(t *testing.T) {
	cases := []struct {
		name string
		// reply runs on event socket after InitEventRequest and returns bytes/packets to write.
		send func(ev net.Conn) error
	}{
		{
			name: "WrongPacketTypeOnInitEventAck",
			send: func(ev net.Conn) error {
				return wire.WritePacket(ev, wire.PktProbeResponse, nil)
			},
		},
		{
			name: "InitEventAckWithNonEmptyBody",
			send: func(ev net.Conn) error {
				return wire.WritePacket(ev, wire.PktInitEventAck, wire.EncodeUint32Body(7))
			},
		},
		{
			name: "InitFailWithMalformedBodyOnEventSocket",
			send: func(ev net.Conn) error {
				return wire.WritePacket(ev, wire.PktInitFail, []byte{1, 2})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Repeat to prove no command-socket fd leak accumulates over failed Dials.
			baseGo := runtime.NumGoroutine()
			for i := 0; i < 5; i++ {
				r := newRig(t, func(r *rig) error {
					cmd, err := r.Accept()
					if err != nil {
						return err
					}
					if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil {
						return err
					}
					ack, _ := wire.EncodeInitCommandAck(4, [16]byte{2}, "SpecCam", wire.ProtocolVersion1_0)
					if err := wire.WritePacket(cmd, wire.PktInitCommandAck, ack); err != nil {
						return err
					}
					ev, err := r.Accept()
					if err != nil {
						return err
					}
					if _, _, err := wire.ReadPacket(ev, wire.MaxPacketSize); err != nil {
						return err
					}
					if err := tc.send(ev); err != nil {
						return err
					}
					if err := readUntilPeerCloses(ev); err != nil {
						return fmt.Errorf("ev close: %w", err)
					}
					return readUntilPeerCloses(cmd)
				})
				conn, err := ptpip.Dial(context.Background(), r.addr, ptpip.WithIOTimeout(2*time.Second))
				if err == nil || conn != nil {
					t.Fatalf("expected Dial failure, got conn=%v err=%v", conn, err)
				}
				if tc.name != "InitFailWithMalformedBodyOnEventSocket" {
					var pe *ptpip.ProtocolError
					if !errors.As(err, &pe) {
						t.Fatalf("error = %T (%v), want *ptpip.ProtocolError", err, err)
					}
				}
				r.finishUp()
			}
			assertGoroutinesSettle(t, baseGo)
		})
	}
}

// TestUnknownDataLengthWithEndDataPayload exercises CIPA DC-X005 Clause 2.3.9 TotalDataLength =
// 0xFFFFFFFFFFFFFFFF (unknown size) and Clause 2.3.11 ("End Data Packet can also carry useful data").
func TestUnknownDataLengthWithEndDataPayload(t *testing.T) {
	if ptpip.UnknownDataLength != 0xFFFFFFFFFFFFFFFF {
		t.Fatalf("UnknownDataLength = %#x, want 0xFFFFFFFFFFFFFFFF", ptpip.UnknownDataLength)
	}
	wantPayload1 := []byte("alpha-|beta-|gamma-|-OMEGA-END")
	wantPayload2 := []byte("0123456789-second-transaction")
	r := newRig(t, func(r *rig) error {
		cmd, _, err := serverHandshake(r, 7)
		if err != nil {
			return err
		}
		// Transaction 1: unknown StartData length, multiple Data packets, non-empty EndData.
		pt, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
		if err != nil || pt != wire.PktOperationRequest {
			return fmt.Errorf("op1 request: pt=%d err=%w", pt, err)
		}
		phase, op, txID, params, err := wire.DecodeOpRequest(body)
		if err != nil || op != 0x1009 || phase != wire.PhaseNoDataOrIn || !reflect.DeepEqual(params, []uint32{0x77}) {
			return fmt.Errorf("op1 decode: phase=%d op=%#x params=%v err=%w", phase, op, params, err)
		}
		if err := wire.WritePacket(cmd, wire.PktStartData, wire.EncodeStartData(txID, ptpip.UnknownDataLength)); err != nil {
			return err
		}
		for _, chunk := range [][]byte{[]byte("alpha-|"), []byte("beta-|"), []byte("gamma-")} {
			if err := wire.WritePacket(cmd, wire.PktData, wire.EncodeDataPacket(txID, chunk)); err != nil {
				return err
			}
		}
		if err := wire.WritePacket(cmd, wire.PktEndData, wire.EncodeDataPacket(txID, []byte("|-OMEGA-END"))); err != nil {
			return err
		}
		if err := wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, []uint32{101, 202})); err != nil {
			return err
		}

		// Transaction 2: known length with EndData carrying final payload bytes.
		pt, body, err = wire.ReadPacket(cmd, wire.MaxPacketSize)
		if err != nil || pt != wire.PktOperationRequest {
			return fmt.Errorf("op2 request: pt=%d err=%w", pt, err)
		}
		_, _, txID2, _, err := wire.DecodeOpRequest(body)
		if err != nil {
			return err
		}
		if err := wire.WritePacket(cmd, wire.PktStartData, wire.EncodeStartData(txID2, uint64(len(wantPayload2)))); err != nil {
			return err
		}
		if err := wire.WritePacket(cmd, wire.PktData, wire.EncodeDataPacket(txID2, wantPayload2[:10])); err != nil {
			return err
		}
		if err := wire.WritePacket(cmd, wire.PktEndData, wire.EncodeDataPacket(txID2, wantPayload2[10:])); err != nil {
			return err
		}
		return wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID2, []uint32{303}))
	})

	conn := dialMock(t, r.addr)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	var buf bytes.Buffer
	rparams, err := conn.Exec(ctx, 0x1009, []uint32{0x77}, nil, &buf)
	if err != nil {
		t.Fatalf("Exec unknown-length: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), wantPayload1) {
		t.Fatalf("payload1 mismatch: got %q want %q", buf.Bytes(), wantPayload1)
	}
	if !reflect.DeepEqual(rparams, []uint32{101, 202}) {
		t.Fatalf("rparams1 = %v, want [101 202]", rparams)
	}

	buf.Reset()
	rparams, err = conn.Exec(ctx, 0x1009, []uint32{0x78}, nil, &buf)
	if err != nil || !bytes.Equal(buf.Bytes(), wantPayload2) || !reflect.DeepEqual(rparams, []uint32{303}) {
		t.Fatalf("second Exec after unknown-length stream: buf=%q rparams=%v err=%v", buf.Bytes(), rparams, err)
	}
	_ = conn.Close()
	r.finishUp()
}

type shortReadConn struct {
	net.Conn
	mu  sync.Mutex
	idx int
}

func (s *shortReadConn) Read(p []byte) (int, error) {
	s.mu.Lock()
	s.idx++
	n := 1 + (s.idx*5)%7 // cycles 1..7 bytes max per Read
	s.mu.Unlock()
	if len(p) > n {
		p = p[:n]
	}
	return s.Conn.Read(p)
}

func TestShortAndPartialTCPSegmentDelivery(t *testing.T) {
	t.Run("ServerWritesIn1To7ByteChunksWithSleeps", func(t *testing.T) {
		payload := make([]byte, 4096)
		for i := range payload {
			payload[i] = byte((i*37 + 11) & 0xFF)
		}
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 3)
			if err != nil {
				return err
			}
			_, _, txID, _, err := wire.DecodeOpRequest(mustReadOpBody(cmd))
			if err != nil {
				return err
			}
			var stream bytes.Buffer
			mustWritePacket(&stream, wire.PktStartData, wire.EncodeStartData(txID, uint64(len(payload))))
			mustWritePacket(&stream, wire.PktData, wire.EncodeDataPacket(txID, payload[:1700]))
			mustWritePacket(&stream, wire.PktData, wire.EncodeDataPacket(txID, payload[1700:3300]))
			mustWritePacket(&stream, wire.PktEndData, wire.EncodeDataPacket(txID, payload[3300:]))
			mustWritePacket(&stream, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, []uint32{0xDEAD, 0xBEEF}))

			sizes := []int{1, 7, 2, 5, 3, 6, 4}
			raw := stream.Bytes()
			si := 0
			for off := 0; off < len(raw); {
				n := sizes[si%len(sizes)]
				si++
				if off+n > len(raw) {
					n = len(raw) - off
				}
				if _, err := cmd.Write(raw[off : off+n]); err != nil {
					return err
				}
				off += n
				time.Sleep(150 * time.Microsecond)
			}
			return nil
		})
		conn := dialMock(t, r.addr)
		var dst bytes.Buffer
		rparams, err := conn.Exec(context.Background(), 0x1009, []uint32{1}, nil, &dst)
		if err != nil {
			t.Fatalf("Exec under 1-7 byte writes: %v", err)
		}
		if !bytes.Equal(dst.Bytes(), payload) || !reflect.DeepEqual(rparams, []uint32{0xDEAD, 0xBEEF}) {
			t.Fatalf("partial-delivery mismatch: len=%d rparams=%v", dst.Len(), rparams)
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("ClientSideShortReadsAcrossDialAndLargeDataOut", func(t *testing.T) {
		wantOut := make([]byte, 150_000)
		for i := range wantOut {
			wantOut[i] = byte(i % 251)
		}
		r := newRig(t, func(r *rig) error {
			cmd, ev, err := serverHandshake(r, 11)
			if err != nil {
				return err
			}
			pt, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
			if err != nil || pt != wire.PktOperationRequest {
				return fmt.Errorf("expected OperationRequest, got %d (%w)", pt, err)
			}
			phase, _, txID, _, err := wire.DecodeOpRequest(body)
			if err != nil || phase != wire.PhaseDataOut {
				return fmt.Errorf("expected DataOut phase, got %d (%w)", phase, err)
			}
			spt, sbody, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
			if err != nil || spt != wire.PktStartData {
				return fmt.Errorf("expected StartData, got %d", spt)
			}
			stx, total, err := wire.DecodeStartData(sbody)
			if err != nil || stx != txID || total != uint64(len(wantOut)) {
				return fmt.Errorf("StartData total=%d tx=%d err=%w", total, stx, err)
			}
			got := bytes.Buffer{}
			for {
				dpt, dbody, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
				if err != nil {
					return err
				}
				dtx, pl, err := wire.DecodeDataPacket(dbody)
				if err != nil || dtx != txID {
					return fmt.Errorf("data tx mismatch")
				}
				got.Write(pl)
				if dpt == wire.PktEndData {
					break
				}
				if dpt != wire.PktData {
					return fmt.Errorf("unexpected packet %d in DataOut phase", dpt)
				}
			}
			if !bytes.Equal(got.Bytes(), wantOut) {
				return fmt.Errorf("server reconstructed %d bytes, mismatch with %d expected", got.Len(), len(wantOut))
			}
			// Echo back in Data packets plus non-empty EndData.
			if err := wire.WritePacket(cmd, wire.PktStartData, wire.EncodeStartData(txID, uint64(len(wantOut)))); err != nil {
				return err
			}
			if err := wire.WritePacket(cmd, wire.PktData, wire.EncodeDataPacket(txID, wantOut[:100000])); err != nil {
				return err
			}
			if err := wire.WritePacket(cmd, wire.PktEndData, wire.EncodeDataPacket(txID, wantOut[100000:])); err != nil {
				return err
			}
			// Keep ev referenced for server lifetime until close.
			_ = ev
			return wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, []uint32{77}))
		})

		dialer := func(ctx context.Context, network, addr string) (net.Conn, error) {
			nc, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &shortReadConn{Conn: nc}, nil
		}
		conn := dialMock(t, r.addr, ptpip.WithDialer(dialer))
		var dst bytes.Buffer
		rparams, err := conn.Exec(context.Background(), 0x900D, nil, wantOut, &dst)
		if err != nil {
			t.Fatalf("Exec with 1-7 byte client reads: %v", err)
		}
		if !bytes.Equal(dst.Bytes(), wantOut) || !reflect.DeepEqual(rparams, []uint32{77}) {
			t.Fatalf("echo mismatch: got %d bytes rparams=%v", dst.Len(), rparams)
		}
		_ = conn.Close()
		r.finishUp()
	})
}

func mustReadOpBody(c net.Conn) []byte {
	_, body, err := wire.ReadPacket(c, wire.MaxPacketSize)
	if err != nil {
		panic(err)
	}
	return body
}

func mustWritePacket(w io.Writer, pt uint32, body []byte) {
	if err := wire.WritePacket(w, pt, body); err != nil {
		panic(err)
	}
}

// TestWirePartialReadsAndShortWrites verifies wire.ReadPacket (io.ReadFull framing) and
// wire.WritePacket (WriteAll semantics) under 1-7 byte reads and short writes.
func TestWirePartialReadsAndShortWrites(t *testing.T) {
	// Write three back-to-back frames through a writer that accepts only 1..5 bytes per call
	// (wire.WritePacket must use WriteAll semantics and handle short writes without error).
	cw := &chunkWriter{}
	if err := wire.WritePacket(cw, wire.PktStartData, wire.EncodeStartData(99, 1234567)); err != nil {
		t.Fatalf("WritePacket StartData via short writer: %v", err)
	}
	if err := wire.WritePacket(cw, wire.PktEndData, wire.EncodeDataPacket(99, []byte("final chunk"))); err != nil {
		t.Fatalf("WritePacket EndData via short writer: %v", err)
	}
	if err := wire.WritePacket(cw, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, 99, []uint32{7})); err != nil {
		t.Fatalf("WritePacket OpResponse via short writer: %v", err)
	}
	full := cw.buf.Bytes()
	if len(full) != (8+12)+(8+4+11)+(8+6+4) {
		t.Fatalf("framed byte length = %d", len(full))
	}

	reader := &chunkReader{data: full}
	pt1, b1, err := wire.ReadPacket(reader, wire.MaxPacketSize)
	if err != nil || pt1 != wire.PktStartData {
		t.Fatalf("packet 1 read: pt=%d err=%v", pt1, err)
	}
	_, total, err := wire.DecodeStartData(b1)
	if err != nil || total != 1234567 {
		t.Fatalf("StartData total=%d err=%v", total, err)
	}
	pt2, b2, err := wire.ReadPacket(reader, wire.MaxPacketSize)
	if err != nil || pt2 != wire.PktEndData {
		t.Fatalf("packet 2 read: pt=%d err=%v", pt2, err)
	}
	dtx, pl, err := wire.DecodeDataPacket(b2)
	if err != nil || dtx != 99 || string(pl) != "final chunk" {
		t.Fatalf("EndData mismatch: tx=%d pl=%q err=%v", dtx, pl, err)
	}
	pt3, b3, err := wire.ReadPacket(reader, wire.MaxPacketSize)
	if err != nil || pt3 != wire.PktOperationResponse {
		t.Fatalf("packet 3 read: pt=%d err=%v", pt3, err)
	}
	code, rtx, rp, err := wire.DecodeOpResponse(b3)
	if err != nil || code != 0x2001 || rtx != 99 || !reflect.DeepEqual(rp, []uint32{7}) {
		t.Fatalf("OpResponse mismatch: code=%x tx=%d rp=%v err=%v", code, rtx, rp, err)
	}
	// Malformed frame length (< 8-byte header) is rejected cleanly with ErrInvalidPacket.
	badLen := []byte{4, 0, 0, 0, 6, 0, 0, 0}
	if _, _, err := wire.ReadPacket(bytes.NewReader(badLen), wire.MaxPacketSize); !errors.Is(err, wire.ErrInvalidPacket) {
		t.Fatalf("bad length header err = %v, want ErrInvalidPacket", err)
	}
}

type chunkWriter struct {
	buf bytes.Buffer
	n   int
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	c.n++
	maxN := 1 + (c.n % 5)
	if len(p) > maxN {
		p = p[:maxN]
	}
	return c.buf.Write(p)
}

type chunkReader struct {
	data []byte
	n    int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	c.n++
	maxN := 1 + (c.n % 7)
	if len(p) > maxN {
		p = p[:maxN]
	}
	if len(p) > len(c.data) {
		p = p[:len(c.data)]
	}
	n := copy(p, c.data[:len(p)])
	c.data = c.data[n:]
	return n, nil
}

func TestExecProtocolDesyncAndResponseErrors(t *testing.T) {
	op := uint16(0x1009)
	t.Run("WrongTxIDOnOperationResponse", func(t *testing.T) {
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			_, _, txID, _, err := wire.DecodeOpRequest(mustReadOpBody(cmd))
			if err != nil {
				return err
			}
			return wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID+1, nil))
		})
		conn := dialMock(t, r.addr)
		_, err := conn.Exec(context.Background(), op, []uint32{1}, nil, io.Discard)
		var pe *ptpip.ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("wrong txID OperationResponse err = %v (%T), want *ProtocolError", err, err)
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("WrongTxIDOnStartData", func(t *testing.T) {
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			_, _, txID, _, err := wire.DecodeOpRequest(mustReadOpBody(cmd))
			if err != nil {
				return err
			}
			if err := wire.WritePacket(cmd, wire.PktStartData, wire.EncodeStartData(txID+99, 10)); err != nil {
				return err
			}
			return wire.WritePacket(cmd, wire.PktEndData, wire.EncodeDataPacket(txID+99, make([]byte, 10)))
		})
		conn := dialMock(t, r.addr)
		_, err := conn.Exec(context.Background(), op, nil, nil, io.Discard)
		var pe *ptpip.ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("wrong txID StartData err = %v, want *ProtocolError", err)
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("WrongTxIDOnDataPacket", func(t *testing.T) {
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			_, _, txID, _, err := wire.DecodeOpRequest(mustReadOpBody(cmd))
			if err != nil {
				return err
			}
			if err := wire.WritePacket(cmd, wire.PktStartData, wire.EncodeStartData(txID, 4)); err != nil {
				return err
			}
			return wire.WritePacket(cmd, wire.PktData, wire.EncodeDataPacket(txID+1, []byte("abcd")))
		})
		conn := dialMock(t, r.addr)
		_, err := conn.Exec(context.Background(), op, nil, nil, io.Discard)
		var pe *ptpip.ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("wrong txID Data err = %v, want *ProtocolError", err)
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("StartDataLengthUnderrun", func(t *testing.T) {
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			_, _, txID, _, err := wire.DecodeOpRequest(mustReadOpBody(cmd))
			if err != nil {
				return err
			}
			// Declare 100 bytes but deliver only 40 across Data + EndData before OK response.
			if err := wire.WritePacket(cmd, wire.PktStartData, wire.EncodeStartData(txID, 100)); err != nil {
				return err
			}
			if err := wire.WritePacket(cmd, wire.PktData, wire.EncodeDataPacket(txID, make([]byte, 25))); err != nil {
				return err
			}
			if err := wire.WritePacket(cmd, wire.PktEndData, wire.EncodeDataPacket(txID, make([]byte, 15))); err != nil {
				return err
			}
			return wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, nil))
		})
		conn := dialMock(t, r.addr)
		var dst bytes.Buffer
		_, err := conn.Exec(context.Background(), op, nil, nil, &dst)
		var pe *ptpip.ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("underrun err = %v (%T), want *ProtocolError", err, err)
		}
		// Data already received before OK response is streamed, but operation fails.
		if dst.Len() != 40 {
			t.Fatalf("streamed %d bytes before underrun, want 40", dst.Len())
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("DataExceedsStartDataLength", func(t *testing.T) {
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			_, _, txID, _, err := wire.DecodeOpRequest(mustReadOpBody(cmd))
			if err != nil {
				return err
			}
			if err := wire.WritePacket(cmd, wire.PktStartData, wire.EncodeStartData(txID, 10)); err != nil {
				return err
			}
			// Data packet alone overflows declared 10 bytes; also test cumulative overflow across Data+EndData.
			if err := wire.WritePacket(cmd, wire.PktData, wire.EncodeDataPacket(txID, make([]byte, 7))); err != nil {
				return err
			}
			return wire.WritePacket(cmd, wire.PktEndData, wire.EncodeDataPacket(txID, make([]byte, 4)))
		})
		conn := dialMock(t, r.addr)
		var dst bytes.Buffer
		_, err := conn.Exec(context.Background(), op, nil, nil, &dst)
		var pe *ptpip.ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("overrun err = %v (%T), want *ProtocolError", err, err)
		}
		if dst.Len() != 7 {
			t.Fatalf("overflowing packet must not be written to dst: dst.Len()=%d want 7", dst.Len())
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("UnexpectedPacketTypeDuringOperation", func(t *testing.T) {
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil {
				return err
			}
			return wire.WritePacket(cmd, wire.PktCancel, wire.EncodeUint32Body(0))
		})
		conn := dialMock(t, r.addr)
		_, err := conn.Exec(context.Background(), op, nil, nil, io.Discard)
		var pe *ptpip.ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("unexpected packet err = %v, want *ProtocolError", err)
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("NonOKOperationResponseReturnsResponseErrorWithParams", func(t *testing.T) {
		codes := []uint16{0x2009, 0x2019, 0xA010}
		for _, code := range codes {
			wantParams := []uint32{0x11223344, 0xA5A5A5A5}
			r := newRig(t, func(r *rig) error {
				cmd, _, err := serverHandshake(r, 1)
				if err != nil {
					return err
				}
				_, _, txID, _, err := wire.DecodeOpRequest(mustReadOpBody(cmd))
				if err != nil {
					return err
				}
				return wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(code, txID, wantParams))
			})
			conn := dialMock(t, r.addr)
			_, err := conn.Exec(context.Background(), op, nil, nil, io.Discard)
			var re *ptpip.ResponseError
			if !errors.As(err, &re) {
				t.Fatalf("code %#x err = %v (%T), want *ResponseError", code, err, err)
			}
			if re.Code != code || re.Op != op || !reflect.DeepEqual(re.Params, wantParams) {
				t.Errorf("ResponseError fields: %+v", re)
			}
			if !ptpip.IsResponseCode(err, code) || ptpip.IsResponseCode(err, 0x2001) {
				t.Errorf("IsResponseCode mismatch for %#x: err=%v", code, err)
			}
			_ = conn.Close()
			r.finishUp()
		}
	})
}

func TestExecContextCancellationAndIOTimeout(t *testing.T) {
	t.Run("AlreadyCanceledContextFailsPromptlyWrappingContextCanceled", func(t *testing.T) {
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			// Drain whatever client writes until client closes command socket.
			_, _ = io.Copy(io.Discard, cmd)
			return nil
		})
		conn := dialMock(t, r.addr)
		for i := 0; i < 20; i++ {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			start := time.Now()
			_, err := conn.Exec(ctx, 0x1004, nil, nil, io.Discard)
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("canceled Exec took %v", elapsed)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("iteration %d: Exec err = %v, want wrapping context.Canceled", i, err)
			}
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("MidReadContextCancelWrapsContextError", func(t *testing.T) {
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil {
				return err
			}
			// Never respond; block until client socket closes.
			_ = readUntilPeerCloses(cmd)
			return nil
		})
		conn := dialMock(t, r.addr, ptpip.WithIOTimeout(10*time.Second))
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(60 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		_, err := conn.Exec(ctx, 0x1009, []uint32{1}, nil, io.Discard)
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("cancel blocked Exec for %v", elapsed)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-read cancel err = %v, want context.Canceled", err)
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("ContextDeadlineWrapsDeadlineExceeded", func(t *testing.T) {
		r := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil {
				if isPeerClosedErr(err) {
					return nil
				}
				return err
			}
			_ = readUntilPeerCloses(cmd)
			return nil
		})
		conn := dialMock(t, r.addr, ptpip.WithIOTimeout(5*time.Second))
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		_, err := conn.Exec(ctx, 0x1004, nil, nil, io.Discard)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ctx deadline Exec err = %v, want DeadlineExceeded", err)
		}
		_ = conn.Close()
		r.finishUp()
	})

	t.Run("IOTimeoutFiresWithoutContextDeadline", func(t *testing.T) {
		r2 := newRig(t, func(r *rig) error {
			cmd, _, err := serverHandshake(r, 1)
			if err != nil {
				return err
			}
			if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil {
				if isPeerClosedErr(err) {
					return nil
				}
				return err
			}
			_ = readUntilPeerCloses(cmd)
			return nil
		})
		conn2 := dialMock(t, r2.addr, ptpip.WithIOTimeout(150*time.Millisecond))
		start := time.Now()
		_, err := conn2.Exec(context.Background(), 0x1004, nil, nil, io.Discard)
		if err == nil || time.Since(start) > 2*time.Second {
			t.Fatalf("IO timeout Exec err = %v after %v", err, time.Since(start))
		}
		_ = conn2.Close()
		r2.finishUp()
	})
}

func TestConcurrentCloseWhileExecBlocked(t *testing.T) {
	baseGo := runtime.NumGoroutine()
	gotOp := make(chan struct{})
	r := newRig(t, func(r *rig) error {
		cmd, _, err := serverHandshake(r, 1)
		if err != nil {
			return err
		}
		pt, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
		if err != nil || pt != wire.PktOperationRequest {
			return fmt.Errorf("expected OperationRequest, got %d", pt)
		}
		close(gotOp)
		// Hold the transaction open until client Close() closes the socket.
		return readUntilPeerCloses(cmd)
	})
	conn := dialMock(t, r.addr, ptpip.WithIOTimeout(30*time.Second))
	eventsCh := conn.Events()

	execErr := make(chan error, 1)
	go func() {
		_, err := conn.Exec(context.Background(), 0x1009, []uint32{5}, nil, io.Discard)
		execErr <- err
	}()
	select {
	case <-gotOp:
	case <-time.After(3 * time.Second):
		t.Fatal("server never received OperationRequest")
	}
	// Give Exec a moment to block in ReadPacket.
	time.Sleep(30 * time.Millisecond)

	start := time.Now()
	if err := conn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("Close blocked for %v", time.Since(start))
	}
	select {
	case err := <-execErr:
		if err == nil {
			t.Fatal("Exec returned nil error after concurrent Close")
		}
	case <-time.After(time.Second):
		t.Fatal("Exec did not return within 1s after Close")
	}
	select {
	case _, ok := <-eventsCh:
		if ok {
			t.Fatal("Events() yielded unexpected event after Close")
		}
	case <-time.After(time.Second):
		t.Fatal("Events() channel was not closed within 1s")
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := conn.Exec(context.Background(), 0x1004, nil, nil, io.Discard); err == nil {
		t.Fatal("Exec after Close should fail immediately")
	}
	r.finishUp()
	assertGoroutinesSettle(t, baseGo)
}

func TestEventDeliveryAndProbeFlows(t *testing.T) {
	// PIMA 15740:2000 Table 27: 0x4002 ObjectAdded, 0x4003 ObjectRemoved, 0x4004 StoreAdded.
	wantEvents := []ptpip.Event{
		{Code: 0x4002, Params: []uint32{0x80000001}},
		{Code: 0x4003, Params: []uint32{0x80000001, 0x1234}},
		{Code: 0x4004, Params: []uint32{0x00010001, 2, 3}},
	}
	serverProbeAnswered := make(chan error, 1)
	r := newRig(t, func(r *rig) error {
		_, ev, err := serverHandshake(r, 5)
		if err != nil {
			return err
		}
		for _, e := range wantEvents {
			// CIPA Clause 2.3.8: EventCode(2) TransactionID(4) Parameter1..3(4 each).
			if err := wire.WritePacket(ev, wire.PktEvent, wire.EncodeEvent(e.Code, 0xFFFFFFFF, e.Params)); err != nil {
				return err
			}
		}

		// Phase 2: answer client's Probe() ProbeRequest on event socket.
		pt, _, err := wire.ReadPacket(ev, wire.MaxPacketSize)
		if err != nil {
			return err
		}
		if pt != wire.PktProbeRequest {
			return fmt.Errorf("expected ProbeRequest from client, got %d", pt)
		}
		if err := wire.WritePacket(ev, wire.PktProbeResponse, nil); err != nil {
			return err
		}

		// Phase 3: send ProbeRequest from responder; client MUST auto-answer type 14 immediately
		// (CIPA DC-X005 Clause 2.3.13).
		if err := wire.WritePacket(ev, wire.PktProbeRequest, nil); err != nil {
			serverProbeAnswered <- err
			return err
		}
		pt, body, err := wire.ReadPacket(ev, wire.MaxPacketSize)
		if err != nil {
			serverProbeAnswered <- err
			return err
		}
		if pt != wire.PktProbeResponse || len(body) != 0 {
			err := fmt.Errorf("expected ProbeResponse (14) with empty body, got type=%d len=%d", pt, len(body))
			serverProbeAnswered <- err
			return err
		}
		serverProbeAnswered <- nil
		// Keep event channel open until client closes.
		_ = readUntilPeerCloses(ev)
		return nil
	})

	conn := dialMock(t, r.addr)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for i, want := range wantEvents {
		select {
		case got, ok := <-conn.Events():
			if !ok || got.Code != want.Code || !reflect.DeepEqual(got.Params, want.Params) {
				t.Fatalf("event %d: got %+v ok=%v, want %+v", i, got, ok, want)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for event %d", i)
		}
	}
	if err := conn.Probe(ctx); err != nil {
		t.Fatalf("Probe(): %v", err)
	}
	select {
	case err := <-serverProbeAnswered:
		if err != nil {
			t.Fatalf("server ProbeRequest auto-answer: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for server ProbeRequest verification")
	}
	_ = conn.Close()
	r.finishUp()
}

func TestEventBufferOverflowNeverBlocksProbeResponses(t *testing.T) {
	const capacity = 64
	const overflowCount = 20
	serverDone := make(chan struct{})
	r := newRig(t, func(r *rig) error {
		_, ev, err := serverHandshake(r, 5)
		if err != nil {
			return err
		}
		// Client does not read Events() until after server verification completes, so all 64
		// buffered slots fill and the remaining 20 events are dropped per non-blocking channel send.
		for i := 0; i < capacity+overflowCount; i++ {
			b := wire.EncodeEvent(0x4002, 0xFFFFFFFF, []uint32{uint32(i)})
			if err := wire.WritePacket(ev, wire.PktEvent, b); err != nil {
				return err
			}
		}
		// Send 3 ProbeRequests after overflowing events; if eventLoop blocked on full event channel
		// these ProbeResponses would never arrive (CIPA 2.3.13 requires immediate ProbeResponse).
		for i := 0; i < 3; i++ {
			if err := wire.WritePacket(ev, wire.PktProbeRequest, nil); err != nil {
				return err
			}
		}
		gotProbes := 0
		for gotProbes < 3 {
			pt, _, err := wire.ReadPacket(ev, wire.MaxPacketSize)
			if err != nil {
				return err
			}
			if pt == wire.PktProbeResponse {
				gotProbes++
			}
		}
		close(serverDone)
		// Hold sockets open while client inspects counters and drains Events().
		_ = readUntilPeerCloses(ev)
		return nil
	})

	conn := dialMock(t, r.addr)
	select {
	case <-serverDone:
	case <-time.After(4 * time.Second):
		t.Fatal("eventLoop stalled: ProbeResponses were not received after event overflow")
	}
	// Because TCP event stream is FIFO and the 3rd ProbeResponse was emitted after all 84 Event
	// packets, every one of those 84 events has already been processed by eventLoop.
	if got := conn.DroppedEvents(); got != overflowCount {
		t.Fatalf("DroppedEvents() = %d, want %d", got, overflowCount)
	}

	var gotParams []uint32
	for {
		select {
		case ev, ok := <-conn.Events():
			if !ok {
				t.Fatal("Events channel unexpectedly closed before conn.Close")
			}
			gotParams = append(gotParams, ev.Params...)
		default:
			goto drained
		}
	}

drained:
	if len(gotParams) != capacity {
		t.Fatalf("drained %d events, want %d", len(gotParams), capacity)
	}
	for i, v := range gotParams {
		if v != uint32(i) {
			t.Fatalf("delivered event order mismatch at %d: got %d", i, v)
		}
	}
	if got := conn.DroppedEvents(); got != overflowCount {
		t.Fatalf("DroppedEvents() after drain = %d, want %d", got, overflowCount)
	}
	_ = conn.Close()
	r.finishUp()
}
