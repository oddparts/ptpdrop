package ptpip

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/internal/wire"
)

func TestExecDataOutFramingAndGUID(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	type result struct {
		phase  uint32
		got    []byte
		endLen int
		err    error
	}
	resCh := make(chan result, 1)
	release := make(chan struct{})

	go func() {
		cmdConn, err := ln.Accept()
		if err != nil {
			resCh <- result{err: err}
			return
		}
		defer func() { _ = cmdConn.Close() }()
		_ = cmdConn.SetDeadline(time.Now().Add(5 * time.Second))
		pt, body, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
		if err != nil || pt != wire.PktInitCommandRequest {
			resCh <- result{err: err}
			return
		}
		_, _, _, derr := wire.DecodeInitCommandRequest(body)
		if derr != nil {
			resCh <- result{err: derr}
			return
		}
		ackBody, _ := wire.EncodeInitCommandAck(42, [16]byte{9}, "FakeCam", wire.ProtocolVersion1_0)
		_ = wire.WritePacket(cmdConn, wire.PktInitCommandAck, ackBody)

		evConn, err := ln.Accept()
		if err != nil {
			resCh <- result{err: err}
			return
		}
		defer func() { _ = evConn.Close() }()
		_ = evConn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, _, err = wire.ReadPacket(evConn, wire.MaxPacketSize); err != nil {
			resCh <- result{err: err}
			return
		}
		_ = wire.WritePacket(evConn, wire.PktInitEventAck, nil)
		// Initial probe.
		if _, _, err = wire.ReadPacket(evConn, wire.MaxPacketSize); err != nil {
			resCh <- result{err: err}
			return
		}
		_ = wire.WritePacket(evConn, wire.PktProbeResponse, nil)
		// Keep draining event probes so Probe() and event loop succeed.
		go func() {
			for {
				p, _, rerr := wire.ReadPacket(evConn, wire.MaxPacketSize)
				if rerr != nil {
					return
				}
				if p == wire.PktProbeRequest {
					_ = wire.WritePacket(evConn, wire.PktProbeResponse, nil)
				}
			}
		}()

		pt, opBody, err := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
		if err != nil || pt != wire.PktOperationRequest {
			resCh <- result{err: err}
			return
		}
		phase, _, txID, _, err := wire.DecodeOpRequest(opBody)
		if err != nil {
			resCh <- result{err: err}
			return
		}
		var got bytes.Buffer
		endLen := -1
		for {
			dpt, dbody, derr := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
			if derr != nil {
				resCh <- result{err: derr}
				return
			}
			switch dpt {
			case wire.PktStartData:
				_, _, err = wire.DecodeStartData(dbody)
				if err != nil {
					resCh <- result{err: err}
					return
				}
			case wire.PktData, wire.PktEndData:
				_, payload, derr := wire.DecodeDataPacket(dbody)
				if derr != nil {
					resCh <- result{err: derr}
					return
				}
				got.Write(payload)
				if dpt == wire.PktEndData {
					endLen = len(payload)
					goto gotAll
				}
			default:
			}
		}
	gotAll:
		_ = wire.WritePacket(cmdConn, wire.PktOperationResponse, wire.EncodeOpResponse(0x2001, txID, []uint32{99}))
		resCh <- result{phase: phase, got: got.Bytes(), endLen: endLen}
		<-release
	}()

	guid := canonTestGUID()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := Dial(ctx, ln.Addr().String(), WithGUID(guid), WithFriendlyName("tester"), WithIOTimeout(3*time.Second))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if conn.GUID() != guid {
		t.Fatalf("GUID() = %v, want %v", conn.GUID(), guid)
	}

	payload := bytes.Repeat([]byte{0xab}, 100_000)
	rparams, err := conn.Exec(ctx, 0x9110, []uint32{0xd002}, payload, io.Discard)
	if err != nil {
		t.Fatalf("Exec DataOut: %v", err)
	}
	if len(rparams) != 1 || rparams[0] != 99 {
		t.Fatalf("unexpected rparams: %v", rparams)
	}
	if err := conn.Probe(ctx); err != nil {
		close(release)
		t.Fatalf("Probe: %v", err)
	}
	close(release)

	r := <-resCh
	if r.err != nil {
		t.Fatalf("server side: %v", r.err)
	}
	if r.phase != wire.PhaseDataOut {
		t.Fatalf("phase = %d, want PhaseDataOut (%d)", r.phase, wire.PhaseDataOut)
	}
	if !bytes.Equal(r.got, payload) {
		t.Fatalf("reconstructed payload mismatch: %d bytes", len(r.got))
	}
	if r.endLen != 100_000-65_536 {
		t.Fatalf("EndData must carry final %d bytes, got endLen=%d", 100_000-65_536, r.endLen)
	}
}

func canonTestGUID() GUID { return GUIDFromPairs(0x7766554433221100, 0x0000000000009988) }
