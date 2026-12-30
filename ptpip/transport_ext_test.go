package ptpip

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/internal/wire"
)

// startMockSession runs a minimal CIPA initiator handshake against an in-process server
// and passes the accepted sockets to serve, which owns protocol traffic afterwards.
func startMockSession(t *testing.T, initialProbe bool, serve func(cmd, ev net.Conn) error) (*Conn, <-chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveErr := make(chan error, 1)
	go func() {
		cmdConn, err := ln.Accept()
		if err != nil {
			serveErr <- err
			return
		}
		defer func() { _ = cmdConn.Close() }()
		_ = cmdConn.SetDeadline(time.Now().Add(5 * time.Second))

		pt, _, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
		if err != nil {
			serveErr <- err
			return
		}
		if pt != wire.PktInitCommandRequest {
			serveErr <- fmt.Errorf("expected InitCommandRequest, got %d", pt)
			return
		}
		ack, err := wire.EncodeInitCommandAck(42, [16]byte{9}, "MockCam", wire.ProtocolVersion1_0)
		if err != nil {
			serveErr <- err
			return
		}
		if err := wire.WritePacket(cmdConn, wire.PktInitCommandAck, ack); err != nil {
			serveErr <- err
			return
		}

		evConn, err := ln.Accept()
		if err != nil {
			serveErr <- err
			return
		}
		defer func() { _ = evConn.Close() }()
		_ = evConn.SetDeadline(time.Now().Add(5 * time.Second))

		ept, ebody, err := wire.ReadPacket(evConn, wire.MaxPacketSize)
		if err != nil {
			serveErr <- err
			return
		}
		sid, derr := wire.DecodeUint32Body(ebody)
		if derr != nil || ept != wire.PktInitEventRequest || sid != 42 {
			serveErr <- fmt.Errorf("bad InitEventRequest type=%d body=%v err=%w", ept, ebody, derr)
			return
		}
		if err := wire.WritePacket(evConn, wire.PktInitEventAck, nil); err != nil {
			serveErr <- err
			return
		}
		if initialProbe {
			ppt, _, err := wire.ReadPacket(evConn, wire.MaxPacketSize)
			if err != nil {
				serveErr <- fmt.Errorf("reading initial probe: %w", err)
				return
			}
			if ppt != wire.PktProbeRequest {
				serveErr <- fmt.Errorf("expected initial ProbeRequest, got %d", ppt)
				return
			}
			if err := wire.WritePacket(evConn, wire.PktProbeResponse, nil); err != nil {
				serveErr <- err
				return
			}
		}
		_ = cmdConn.SetDeadline(time.Now().Add(5 * time.Second))
		serveErr <- serve(cmdConn, evConn)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := Dial(ctx, ln.Addr().String(), WithInitialProbe(initialProbe), WithIOTimeout(3*time.Second))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		_ = ln.Close()
	})
	return conn, serveErr
}

func recvWithTimeout[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting on test channel")
		var zero T
		return zero
	}
}

func TestDeliverEventAfterEventChannelClose(t *testing.T) {
	c := &Conn{events: make(chan Event, 1)}
	c.deliverEvent(Event{Code: 1, TransactionID: 2, Params: []uint32{3}})
	c.evChanMu.Lock()
	c.evClosed = true
	close(c.events)
	c.evChanMu.Unlock()
	// Must neither panic on closed channel nor block.
	c.deliverEvent(Event{Code: 4})
}

func TestWithInitialProbeFalse(t *testing.T) {
	probeWindowDone := make(chan error, 1)
	serveDone := make(chan error, 1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	go func() {
		cmdConn, err := ln.Accept()
		if err != nil {
			probeWindowDone <- err
			return
		}
		defer func() { _ = cmdConn.Close() }()
		_ = cmdConn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize); err != nil {
			probeWindowDone <- err
			return
		}
		ack, _ := wire.EncodeInitCommandAck(7, [16]byte{1}, "NoProbeCam", wire.ProtocolVersion1_0)
		if err := wire.WritePacket(cmdConn, wire.PktInitCommandAck, ack); err != nil {
			probeWindowDone <- err
			return
		}
		evConn, err := ln.Accept()
		if err != nil {
			probeWindowDone <- err
			return
		}
		defer func() { _ = evConn.Close() }()
		_ = evConn.SetDeadline(time.Now().Add(5 * time.Second))
		if pt, _, err := wire.ReadPacket(evConn, wire.MaxPacketSize); err != nil || pt != wire.PktInitEventRequest {
			probeWindowDone <- fmt.Errorf("expected InitEventRequest, got %d err=%w", pt, err)
			return
		}
		if err := wire.WritePacket(evConn, wire.PktInitEventAck, nil); err != nil {
			probeWindowDone <- err
			return
		}

		_ = evConn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		pt, _, err := wire.ReadPacket(evConn, wire.MaxPacketSize)
		if err == nil {
			probeWindowDone <- fmt.Errorf("unexpected packet type %d on event socket within 300ms of InitEventAck", pt)
			return
		}
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			probeWindowDone <- fmt.Errorf("expected 300ms read timeout, got %w", err)
			return
		}
		_ = evConn.SetReadDeadline(time.Now().Add(5 * time.Second))
		probeWindowDone <- nil

		pt, body, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
		if err != nil || pt != wire.PktOperationRequest {
			serveDone <- fmt.Errorf("expected OpRequest after probe window, got type=%d err=%w", pt, err)
			return
		}
		_, _, txID, _, err := wire.DecodeOpRequest(body)
		if err != nil {
			serveDone <- err
			return
		}
		serveDone <- wire.WritePacket(cmdConn, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, []uint32{7}))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	conn, err := Dial(ctx, ln.Addr().String(), WithInitialProbe(false))
	if err != nil {
		t.Fatalf("Dial with WithInitialProbe(false): %v", err)
	}
	defer func() { _ = conn.Close() }()
	t.Logf("Dial returned in %v", time.Since(start))
	if err := recvWithTimeout(t, probeWindowDone); err != nil {
		t.Fatalf("probe window check: %v", err)
	}
	rparams, err := conn.Exec(ctx, 0x1002, []uint32{1}, nil, io.Discard)
	if err != nil {
		t.Fatalf("Exec after no-probe handshake: %v", err)
	}
	if len(rparams) != 1 || rparams[0] != 7 {
		t.Fatalf("rparams = %v, want [7]", rparams)
	}
	if err := recvWithTimeout(t, serveDone); err != nil {
		t.Fatalf("server: %v", err)
	}
}

func TestDefaultDialSendsInitialProbe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	sawProbe := make(chan bool, 1)
	go func() {
		cmdConn, err := ln.Accept()
		if err != nil {
			sawProbe <- false
			return
		}
		defer func() { _ = cmdConn.Close() }()
		_ = cmdConn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize); err != nil {
			sawProbe <- false
			return
		}
		ack, _ := wire.EncodeInitCommandAck(9, [16]byte{2}, "DefaultCam", wire.ProtocolVersion1_0)
		if err := wire.WritePacket(cmdConn, wire.PktInitCommandAck, ack); err != nil {
			sawProbe <- false
			return
		}
		evConn, err := ln.Accept()
		if err != nil {
			sawProbe <- false
			return
		}
		defer func() { _ = evConn.Close() }()
		_ = evConn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := wire.ReadPacket(evConn, wire.MaxPacketSize); err != nil {
			sawProbe <- false
			return
		}
		if err := wire.WritePacket(evConn, wire.PktInitEventAck, nil); err != nil {
			sawProbe <- false
			return
		}
		pt, _, err := wire.ReadPacket(evConn, wire.MaxPacketSize)
		isProbe := err == nil && pt == wire.PktProbeRequest
		if isProbe {
			_ = wire.WritePacket(evConn, wire.PktProbeResponse, nil)
		}
		sawProbe <- isProbe
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := Dial(ctx, ln.Addr().String())
	if err != nil {
		t.Fatalf("default Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if !recvWithTimeout(t, sawProbe) {
		t.Fatal("default Dial did not send initial ProbeRequest")
	}
}

func TestEventTransactionIDPaths(t *testing.T) {
	t.Run("eventLoop socket", func(t *testing.T) {
		conn, serveErr := startMockSession(t, true, func(_, ev net.Conn) error {
			if err := wire.WritePacket(ev, wire.PktEvent, wire.EncodeEvent(0x4002, 0x11223344, []uint32{0x80000005, 99})); err != nil {
				return err
			}
			// Keep connection open until client closes it.
			_, _, err := wire.ReadPacket(ev, wire.MaxPacketSize)
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		})
		select {
		case ev, ok := <-conn.Events():
			if !ok {
				t.Fatal("Events channel closed early")
			}
			if ev.Code != 0x4002 || ev.TransactionID != 0x11223344 || len(ev.Params) != 2 || ev.Params[0] != 0x80000005 || ev.Params[1] != 99 {
				t.Fatalf("unexpected event: %+v", ev)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for event")
		}
		_ = serveErr
	})

	t.Run("inline during Exec", func(t *testing.T) {
		conn, _ := startMockSession(t, true, func(cmd, _ net.Conn) error {
			pt, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
			if err != nil || pt != wire.PktOperationRequest {
				return fmt.Errorf("reading OpRequest: %w (type %d)", err, pt)
			}
			_, _, txID, _, err := wire.DecodeOpRequest(body)
			if err != nil {
				return err
			}
			// CIPA allows event packets on the Data/Command connection during a transaction.
			if err := wire.WritePacket(cmd, wire.PktEvent, wire.EncodeEvent(0x4003, 0x55667788, []uint32{42})); err != nil {
				return err
			}
			if err := wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, []uint32{1})); err != nil {
				return err
			}
			// Hold sockets open until client Close so eventLoop cannot close Events() before delivery.
			_, _, err = wire.ReadPacket(cmd, wire.MaxPacketSize)
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		})
		rparams, err := conn.Exec(context.Background(), 0x1009, nil, nil, io.Discard)
		if err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if len(rparams) != 1 || rparams[0] != 1 {
			t.Fatalf("rparams = %v", rparams)
		}
		select {
		case ev := <-conn.Events():
			if ev.Code != 0x4003 || ev.TransactionID != 0x55667788 || len(ev.Params) != 1 || ev.Params[0] != 42 {
				t.Fatalf("unexpected inline event: %+v", ev)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for inline event")
		}
	})
}

func TestConnLastTransactionID(t *testing.T) {
	txSeen := make(chan uint32, 4)
	conn, serveErr := startMockSession(t, true, func(cmd, _ net.Conn) error {
		for i := 0; i < 3; i++ {
			pt, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
			if err != nil || pt != wire.PktOperationRequest {
				return fmt.Errorf("op %d read: pt=%d err=%w", i, pt, err)
			}
			_, _, txID, _, err := wire.DecodeOpRequest(body)
			if err != nil {
				return err
			}
			txSeen <- txID
			if err := wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, []uint32{txID})); err != nil {
				return err
			}
		}
		return nil
	})
	if got := conn.LastTransactionID(); got != 0 {
		t.Fatalf("initial LastTransactionID = %d, want 0", got)
	}
	var prev uint32
	for i := 0; i < 3; i++ {
		rparams, err := conn.Exec(context.Background(), 0x1004, nil, nil, io.Discard)
		if err != nil {
			t.Fatalf("Exec %d: %v", i, err)
		}
		got := conn.LastTransactionID()
		srvTx := recvWithTimeout(t, txSeen)
		if got != srvTx {
			t.Fatalf("LastTransactionID = %d, server-observed txID = %d", got, srvTx)
		}
		if len(rparams) != 1 || rparams[0] != got {
			t.Fatalf("LastTransactionID = %d, response param = %v", got, rparams)
		}
		if i > 0 && got <= prev {
			t.Fatalf("txID did not increment: %d after %d", got, prev)
		}
		prev = got
	}
	if err := recvWithTimeout(t, serveErr); err != nil {
		t.Fatalf("server: %v", err)
	}
}

func TestExecStreamKnownLength(t *testing.T) {
	payload := make([]byte, 200_000)
	for i := range payload {
		payload[i] = byte(i * 31 % 251)
	}
	type res struct {
		got     []byte
		total   uint64
		endSize int
		err     error
	}
	// Custom server to also record Data vs EndData framing and EndData payload size.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	resCh := make(chan res, 1)
	go func() {
		cmdConn, err := ln.Accept()
		if err != nil {
			resCh <- res{err: err}
			return
		}
		defer func() { _ = cmdConn.Close() }()
		_ = cmdConn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _, err = wire.ReadPacket(cmdConn, wire.MaxPacketSize)
		if err != nil {
			resCh <- res{err: err}
			return
		}
		ack, _ := wire.EncodeInitCommandAck(42, [16]byte{9}, "MockCam", wire.ProtocolVersion1_0)
		if err := wire.WritePacket(cmdConn, wire.PktInitCommandAck, ack); err != nil {
			resCh <- res{err: err}
			return
		}
		evConn, err := ln.Accept()
		if err != nil {
			resCh <- res{err: err}
			return
		}
		defer func() { _ = evConn.Close() }()
		_ = evConn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := wire.ReadPacket(evConn, wire.MaxPacketSize); err != nil {
			resCh <- res{err: err}
			return
		}
		if err := wire.WritePacket(evConn, wire.PktInitEventAck, nil); err != nil {
			resCh <- res{err: err}
			return
		}
		if _, _, err := wire.ReadPacket(evConn, wire.MaxPacketSize); err != nil {
			resCh <- res{err: err}
			return
		}
		if err := wire.WritePacket(evConn, wire.PktProbeResponse, nil); err != nil {
			resCh <- res{err: err}
			return
		}

		pt, body, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
		if err != nil || pt != wire.PktOperationRequest {
			resCh <- res{err: fmt.Errorf("OpRequest pt=%d err=%w", pt, err)}
			return
		}
		phase, _, txID, _, err := wire.DecodeOpRequest(body)
		if err != nil || phase != wire.PhaseDataOut {
			resCh <- res{err: fmt.Errorf("phase=%d err=%w", phase, err)}
			return
		}
		_, body, err = wire.ReadPacket(cmdConn, wire.MaxPacketSize)
		if err != nil {
			resCh <- res{err: err}
			return
		}
		_, total, err := wire.DecodeStartData(body)
		if err != nil {
			resCh <- res{err: err}
			return
		}
		var got bytes.Buffer
		endSize := -1
		dataCount := 0
		for {
			dpt, dbody, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
			if err != nil {
				resCh <- res{err: err}
				return
			}
			dtx, pl, err := wire.DecodeDataPacket(dbody)
			if err != nil || dtx != txID {
				resCh <- res{err: fmt.Errorf("data decode tx=%d err=%w", dtx, err)}
				return
			}
			switch dpt {
			case wire.PktData:
				if endSize >= 0 {
					resCh <- res{err: errors.New("Data packet after EndData")}
					return
				}
				dataCount++
				got.Write(pl)
			case wire.PktEndData:
				endSize = len(pl)
				got.Write(pl)
			default:
				resCh <- res{err: fmt.Errorf("unexpected packet %d", dpt)}
				return
			}
			if dpt == wire.PktEndData {
				break
			}
		}
		if dataCount == 0 || endSize == 0 {
			resCh <- res{err: fmt.Errorf("expected non-final Data packets and non-empty EndData, dataCount=%d endSize=%d", dataCount, endSize)}
			return
		}
		if err := wire.WritePacket(cmdConn, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, []uint32{123})); err != nil {
			resCh <- res{err: err}
			return
		}
		resCh <- res{got: got.Bytes(), total: total, endSize: endSize}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := Dial(ctx, ln.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	rparams, err := conn.ExecStream(ctx, 0x100D, []uint32{0x3801}, bytes.NewReader(payload), uint64(len(payload)), io.Discard)
	if err != nil {
		t.Fatalf("ExecStream: %v", err)
	}
	if len(rparams) != 1 || rparams[0] != 123 {
		t.Fatalf("rparams = %v, want [123]", rparams)
	}
	r := recvWithTimeout(t, resCh)
	if r.err != nil {
		t.Fatalf("server: %v", r.err)
	}
	if r.total != uint64(len(payload)) {
		t.Fatalf("StartData total = %d, want %d", r.total, len(payload))
	}
	if !bytes.Equal(r.got, payload) {
		t.Fatalf("payload mismatch: got %d bytes", len(r.got))
	}
	if conn.LastTransactionID() == 0 {
		t.Fatal("LastTransactionID not set after ExecStream")
	}
}

func TestExecStreamUnknownAndEmpty(t *testing.T) {
	bigPayload := make([]byte, 150_000)
	for i := range bigPayload {
		bigPayload[i] = byte(i % 199)
	}
	exact64k := bytes.Repeat([]byte{0x5A}, 2*65_536)
	cases := []struct {
		name      string
		reader    io.Reader
		length    uint64
		wantStart uint64
		wantBody  []byte
	}{
		{"unknown length stream", bytes.NewReader(bigPayload), UnknownDataLength, UnknownDataLength, bigPayload},
		{"empty known zero", bytes.NewReader(nil), 0, 0, nil},
		{"empty unknown length", bytes.NewReader(nil), UnknownDataLength, UnknownDataLength, nil},
		{"exact 64KiB multiple ends in EndData", bytes.NewReader(exact64k), uint64(len(exact64k)), uint64(len(exact64k)), exact64k},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, serveErr := startMockSession(t, true, func(cmd, _ net.Conn) error {
				pt, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
				if err != nil || pt != wire.PktOperationRequest {
					return fmt.Errorf("OpRequest: pt=%d err=%w", pt, err)
				}
				_, _, txID, _, err := wire.DecodeOpRequest(body)
				if err != nil {
					return err
				}
				pt, body, err = wire.ReadPacket(cmd, wire.MaxPacketSize)
				if err != nil || pt != wire.PktStartData {
					return fmt.Errorf("StartData: pt=%d err=%w", pt, err)
				}
				_, total, err := wire.DecodeStartData(body)
				if err != nil {
					return err
				}
				if total != tc.wantStart {
					return fmt.Errorf("StartData total = %#x, want %#x", total, tc.wantStart)
				}
				var got bytes.Buffer
				sawEnd := false
				for !sawEnd {
					dpt, dbody, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
					if err != nil {
						return err
					}
					dtx, pl, err := wire.DecodeDataPacket(dbody)
					if err != nil || dtx != txID {
						return fmt.Errorf("bad data packet tx=%d err=%w", dtx, err)
					}
					switch dpt {
					case wire.PktData:
						got.Write(pl)
					case wire.PktEndData:
						got.Write(pl)
						sawEnd = true
					default:
						return fmt.Errorf("unexpected packet type %d in data phase", dpt)
					}
				}
				if !bytes.Equal(got.Bytes(), tc.wantBody) {
					return fmt.Errorf("reconstructed payload mismatch: %d vs %d bytes", got.Len(), len(tc.wantBody))
				}
				return wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, []uint32{123}))
			})
			rparams, err := conn.ExecStream(context.Background(), 0x100D, nil, tc.reader, tc.length, io.Discard)
			if err != nil {
				t.Fatalf("ExecStream: %v", err)
			}
			if len(rparams) != 1 || rparams[0] != 123 {
				t.Fatalf("rparams = %v", rparams)
			}
			if err := recvWithTimeout(t, serveErr); err != nil {
				t.Fatalf("server: %v", err)
			}
		})
	}
}

func TestExecStreamNilReaderHasNoDataOut(t *testing.T) {
	conn, serveErr := startMockSession(t, true, func(cmd, _ net.Conn) error {
		pt, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
		if err != nil || pt != wire.PktOperationRequest {
			return fmt.Errorf("OpRequest: %w", err)
		}
		phase, _, txID, _, err := wire.DecodeOpRequest(body)
		if err != nil || phase != wire.PhaseNoDataOrIn {
			return fmt.Errorf("phase = %d, want PhaseNoDataOrIn (no Data-Out)", phase)
		}
		return wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, nil))
	})
	rparams, err := conn.ExecStream(context.Background(), 0x1001, nil, nil, 99999, io.Discard)
	if err != nil {
		t.Fatalf("ExecStream nil reader: %v", err)
	}
	if len(rparams) != 0 {
		t.Fatalf("rparams = %v", rparams)
	}
	if err := recvWithTimeout(t, serveErr); err != nil {
		t.Fatalf("server: %v", err)
	}
}

func TestExecStreamShortAndLongReader(t *testing.T) {
	t.Run("short reader fails", func(t *testing.T) {
		conn, serveErr := startMockSession(t, true, func(cmd, _ net.Conn) error {
			_, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
			if err != nil {
				return err
			}
			_, _, txID, _, err := wire.DecodeOpRequest(body)
			if err != nil {
				return err
			}
			if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil { // StartData
				return err
			}
			_ = cmd.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			var totalPayload int
			var sawEnd bool
			for {
				dpt, dbody, rerr := wire.ReadPacket(cmd, wire.MaxPacketSize)
				if rerr != nil {
					break
				}
				_, pl, _ := wire.DecodeDataPacket(dbody)
				totalPayload += len(pl)
				if dpt == wire.PktEndData {
					sawEnd = true
					break
				}
			}
			return fmt.Errorf("observed total=%d end=%v tx=%d", totalPayload, sawEnd, txID)
		})
		_, err := conn.ExecStream(context.Background(), 0x100D, nil, bytes.NewReader(make([]byte, 1000)), 5000, io.Discard)
		if err == nil {
			t.Fatal("ExecStream succeeded on short reader, want error")
		}
		obsErr := recvWithTimeout(t, serveErr)
		if obsErr == nil {
			t.Fatal("server returned nil observation")
		}
		msg := obsErr.Error()
		wantSubstr := "observed total=0 end=false"
		if len(msg) < len(wantSubstr) || msg[:len(wantSubstr)] != wantSubstr {
			t.Fatalf("server observed unexpected framing: %s (want prefix %q)", msg, wantSubstr)
		}
	})

	t.Run("long reader never exceeds declared length", func(t *testing.T) {
		obsCh := make(chan int, 1)
		conn, _ := startMockSession(t, true, func(cmd, _ net.Conn) error {
			if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil {
				return err
			}
			if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil { // StartData
				return err
			}
			_ = cmd.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			total := 0
			for {
				_, dbody, rerr := wire.ReadPacket(cmd, wire.MaxPacketSize)
				if rerr != nil {
					break
				}
				_, pl, _ := wire.DecodeDataPacket(dbody)
				total += len(pl)
			}
			obsCh <- total
			return errors.New("observation complete")
		})
		_, err := conn.ExecStream(context.Background(), 0x100D, nil, bytes.NewReader(make([]byte, 5000)), 1000, io.Discard)
		if err == nil {
			t.Fatal("ExecStream succeeded on overflowing reader, want error")
		}
		gotBytes := recvWithTimeout(t, obsCh)
		if gotBytes > 1000 {
			t.Fatalf("client wrote %d data bytes, exceeding declared length 1000", gotBytes)
		}
	})
}

func TestCancelTransactionConcurrentMidDataIn(t *testing.T) {
	type txObs struct {
		txID uint32
		err  error
	}
	op1Ch := make(chan txObs, 1)
	evCancelCh := make(chan txObs, 1)
	serverReady := make(chan error, 1)
	cancelDone := make(chan error, 1)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	go func() {
		cmdConn, err := ln.Accept()
		if err != nil {
			op1Ch <- txObs{err: err}
			return
		}
		defer func() { _ = cmdConn.Close() }()
		_ = cmdConn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize); err != nil {
			op1Ch <- txObs{err: err}
			return
		}
		ack, _ := wire.EncodeInitCommandAck(42, [16]byte{9}, "MockCam", wire.ProtocolVersion1_0)
		if err := wire.WritePacket(cmdConn, wire.PktInitCommandAck, ack); err != nil {
			op1Ch <- txObs{err: err}
			return
		}
		evConn, err := ln.Accept()
		if err != nil {
			op1Ch <- txObs{err: err}
			return
		}
		defer func() { _ = evConn.Close() }()
		_ = evConn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := wire.ReadPacket(evConn, wire.MaxPacketSize); err != nil {
			op1Ch <- txObs{err: err}
			return
		}
		if err := wire.WritePacket(evConn, wire.PktInitEventAck, nil); err != nil {
			op1Ch <- txObs{err: err}
			return
		}
		if pt, _, err := wire.ReadPacket(evConn, wire.MaxPacketSize); err != nil || pt != wire.PktProbeRequest {
			op1Ch <- txObs{err: fmt.Errorf("initial probe: pt=%d err=%w", pt, err)}
			return
		}
		if err := wire.WritePacket(evConn, wire.PktProbeResponse, nil); err != nil {
			op1Ch <- txObs{err: err}
			return
		}

		// Read event-socket packets for Cancel while command-socket loop handles Cancel and ops.
		go func() {
			for {
				pt, body, rerr := wire.ReadPacket(evConn, wire.MaxPacketSize)
				if rerr != nil {
					return
				}
				if pt == wire.PktCancel {
					v, derr := wire.DecodeUint32Body(body)
					evCancelCh <- txObs{txID: v, err: derr}
					return
				}
			}
		}()

		// First transaction: read OpRequest and withhold any Data/Response until cancelled.
		pt, body, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
		if err != nil || pt != wire.PktOperationRequest {
			op1Ch <- txObs{err: fmt.Errorf("first OpRequest pt=%d err=%w", pt, err)}
			return
		}
		_, _, op1Tx, op1Params, err := wire.DecodeOpRequest(body)
		if err != nil || len(op1Params) != 1 || op1Params[0] != 0xCAFE {
			op1Ch <- txObs{err: fmt.Errorf("first OpRequest params=%v err=%w", op1Params, err)}
			return
		}
		op1Ch <- txObs{txID: op1Tx}

		// Server MUST observe Cancel on BOTH sockets with matching TransactionID (§2.7.1.2).
		var cmdCancelTx uint32
		for cmdCancelTx == 0 {
			cpt, cbody, rerr := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
			if rerr != nil {
				serverReady <- fmt.Errorf("waiting for cmd Cancel: %w", rerr)
				return
			}
			if cpt != wire.PktCancel {
				serverReady <- fmt.Errorf("expected Cancel type 11 on command socket, got type %d", cpt)
				return
			}
			v, derr := wire.DecodeUint32Body(cbody)
			if derr != nil || v != op1Tx {
				serverReady <- fmt.Errorf("cmd Cancel tx=%d err=%w want %d", v, derr, op1Tx)
				return
			}
			cmdCancelTx = v
		}
		evObs := <-evCancelCh
		if evObs.err != nil || evObs.txID != op1Tx {
			serverReady <- fmt.Errorf("ev Cancel tx=%d err=%w want %d", evObs.txID, evObs.err, op1Tx)
			return
		}
		// Reply with Transaction_Cancelled (0x201F) on Data/Command connection.
		if err := wire.WritePacket(cmdConn, wire.PktOperationResponse, wire.EncodeOpResponse(0x201F, op1Tx, nil)); err != nil {
			serverReady <- err
			return
		}
		cancelDone <- nil

		// Second normal transaction on the SAME sockets must be byte-synchronized.
		_ = cmdConn.SetDeadline(time.Now().Add(5 * time.Second))
		pt, body, err = wire.ReadPacket(cmdConn, wire.MaxPacketSize)
		if err != nil || pt != wire.PktOperationRequest {
			serverReady <- fmt.Errorf("second OpRequest pt=%d err=%w", pt, err)
			return
		}
		_, op2, op2Tx, op2Params, err := wire.DecodeOpRequest(body)
		if err != nil || op2 != 0x1004 || len(op2Params) != 2 || op2Params[0] != 7 || op2Params[1] != 8 {
			serverReady <- fmt.Errorf("second OpRequest op=%x params=%v err=%w", op2, op2Params, err)
			return
		}
		serverReady <- wire.WritePacket(cmdConn, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, op2Tx, []uint32{0xBEEF}))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := Dial(ctx, ln.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	type execRes struct {
		rparams []uint32
		err     error
	}
	exec1Ch := make(chan execRes, 1)
	go func() {
		rp, err := conn.Exec(ctx, 0x9001, []uint32{0xCAFE}, nil, io.Discard)
		exec1Ch <- execRes{rp, err}
	}()

	op1 := recvWithTimeout(t, op1Ch)
	if op1.err != nil {
		t.Fatalf("server op1: %v", op1.err)
	}
	if got := conn.LastTransactionID(); got != op1.txID {
		t.Fatalf("LastTransactionID = %d, want server-observed %d", got, op1.txID)
	}

	cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer ccancel()
	if err := conn.CancelTransaction(cctx, op1.txID); err != nil {
		t.Fatalf("CancelTransaction: %v", err)
	}

	r1 := recvWithTimeout(t, exec1Ch)
	if r1.err == nil {
		t.Fatal("cancelled Exec returned nil error")
	}
	var re *ResponseError
	if !errors.As(r1.err, &re) {
		t.Fatalf("cancelled Exec error = %T (%v), want *ResponseError", r1.err, r1.err)
	}
	if re.Code != 0x201F {
		t.Fatalf("ResponseError.Code = 0x%04x, want 0x201F (Transaction_Cancelled)", re.Code)
	}
	if err := recvWithTimeout(t, cancelDone); err != nil {
		t.Fatalf("server after cancel write: %v", err)
	}

	rp2, err := conn.Exec(ctx, 0x1004, []uint32{7, 8}, nil, io.Discard)
	if err != nil {
		t.Fatalf("second Exec after CancelTransaction failed: %v", err)
	}
	if len(rp2) != 1 || rp2[0] != 0xBEEF {
		t.Fatalf("second Exec rparams = %v, want [0xBEEF]", rp2)
	}
	if err := recvWithTimeout(t, serverReady); err != nil {
		t.Fatalf("server second op: %v", err)
	}
}
