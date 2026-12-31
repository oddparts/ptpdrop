package ptpip_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/internal/wire"
)

func TestOpenSessionTransactionSequence(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	result := make(chan error, 1)
	go func() {
		result <- w2ServeSessionTransactions(ln)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := ptpip.Dial(ctx, ln.Addr().String(), ptpip.WithInitialProbe(false))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	for i, op := range []uint16{0x1004, 0x1002, 0x1001, 0x1004} {
		if _, err := c.Exec(ctx, op, nil, nil, io.Discard); err != nil {
			t.Fatalf("Exec %d: %v", i, err)
		}
		want := []uint32{1, 0, 1, 2}[i]
		if got := c.LastTransactionID(); got != want {
			t.Fatalf("LastTransactionID after op %d = %d, want %d", i, got, want)
		}
	}
	if _, err := c.ExecStream(ctx, 0x1002, []uint32{1}, bytes.NewReader([]byte("abc")), 3, io.Discard); err != nil {
		t.Fatalf("ExecStream OpenSession: %v", err)
	}
	if got := c.LastTransactionID(); got != 0 {
		t.Fatalf("LastTransactionID after streamed OpenSession = %d, want 0", got)
	}
	if _, err := c.Exec(ctx, 0x1004, nil, nil, io.Discard); err != nil {
		t.Fatalf("Exec after streamed OpenSession: %v", err)
	}
	if got := c.LastTransactionID(); got != 1 {
		t.Fatalf("LastTransactionID after streamed OpenSession's next op = %d, want 1", got)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func w2ServeSessionTransactions(ln net.Listener) error {
	cmd, err := ln.Accept()
	if err != nil {
		return err
	}
	defer func() { _ = cmd.Close() }()
	_ = cmd.SetDeadline(time.Now().Add(5 * time.Second))
	if typ, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil || typ != wire.PktInitCommandRequest {
		return fmt.Errorf("command handshake type %d: %w", typ, err)
	}
	ack, _ := wire.EncodeInitCommandAck(1, [16]byte{1}, "LocalTest", wire.ProtocolVersion1_0)
	if err := wire.WritePacket(cmd, wire.PktInitCommandAck, ack); err != nil {
		return err
	}
	ev, err := ln.Accept()
	if err != nil {
		return err
	}
	defer func() { _ = ev.Close() }()
	_ = ev.SetDeadline(time.Now().Add(5 * time.Second))
	if typ, _, err := wire.ReadPacket(ev, wire.MaxPacketSize); err != nil || typ != wire.PktInitEventRequest {
		return fmt.Errorf("event handshake type %d: %w", typ, err)
	}
	if err := wire.WritePacket(ev, wire.PktInitEventAck, nil); err != nil {
		return err
	}
	for i, op := range []uint16{0x1004, 0x1002, 0x1001, 0x1004, 0x1002, 0x1004} {
		typ, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
		if err != nil {
			return err
		}
		if typ != wire.PktOperationRequest {
			return fmt.Errorf("request %d type %d", i, typ)
		}
		_, gotOp, tx, _, err := wire.DecodeOpRequest(body)
		if err != nil {
			return err
		}
		want := []uint32{1, 0, 1, 2, 0, 1}[i]
		if gotOp != op || tx != want {
			return fmt.Errorf("command %d: op %#x tx %d; want %#x tx %d", i, gotOp, tx, op, want)
		}
		if i == 4 {
			if err := w2VerifyStreamedSessionData(cmd); err != nil {
				return err
			}
		}
		if err := wire.WritePacket(cmd, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, tx, nil)); err != nil {
			return err
		}
	}
	return nil
}

func w2VerifyStreamedSessionData(cmd net.Conn) error {
	for _, wantType := range []uint32{wire.PktStartData, wire.PktEndData} {
		typ, body, err := wire.ReadPacket(cmd, wire.MaxPacketSize)
		if err != nil {
			return err
		}
		if typ != wantType {
			return fmt.Errorf("stream packet type %d, want %d", typ, wantType)
		}
		if typ == wire.PktStartData {
			tx, size, err := wire.DecodeStartData(body)
			if err != nil || tx != 0 || size != 3 {
				return fmt.Errorf("stream StartData tx=%d size=%d: %w", tx, size, err)
			}
		} else {
			tx, payload, err := wire.DecodeDataPacket(body)
			if err != nil || tx != 0 || string(payload) != "abc" {
				return fmt.Errorf("stream EndData tx=%d payload=%q: %w", tx, payload, err)
			}
		}
	}
	return nil
}
