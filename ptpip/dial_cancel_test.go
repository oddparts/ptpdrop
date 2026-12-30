package ptpip

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/internal/wire"
)

func TestDialContextCancelAbortsEveryHandshakeStage(t *testing.T) {
	for _, stage := range []string{"init-command-ack", "init-event-ack", "probe-response"} {
		t.Run(stage, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()

			stalled := make(chan struct{}, 1)
			go func() {
				cmdConn, err := ln.Accept()
				if err != nil {
					return
				}
				defer func() { _ = cmdConn.Close() }()
				_ = cmdConn.SetDeadline(time.Now().Add(5 * time.Second))
				_, _, rerr := wire.ReadPacket(cmdConn, wire.MaxPacketSize)
				if rerr != nil {
					return
				}
				if stage != "init-command-ack" {
					ack, _ := wire.EncodeInitCommandAck(42, [16]byte{7}, "StallCam", wire.ProtocolVersion1_0)
					_ = wire.WritePacket(cmdConn, wire.PktInitCommandAck, ack)
					evConn, aerr := ln.Accept()
					if aerr != nil {
						return
					}
					defer func() { _ = evConn.Close() }()
					_ = evConn.SetDeadline(time.Now().Add(5 * time.Second))
					if _, _, rerr = wire.ReadPacket(evConn, wire.MaxPacketSize); rerr != nil {
						return
					}
					if stage != "init-event-ack" {
						_ = wire.WritePacket(evConn, wire.PktInitEventAck, nil)
						if _, _, rerr = wire.ReadPacket(evConn, wire.MaxPacketSize); rerr != nil {
							return
						}
					}
				}
				stalled <- struct{}{}
				// Hold connection open without sending the awaited response until test ends.
				time.Sleep(2 * time.Second)
			}()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				conn, derr := Dial(ctx, ln.Addr().String(), WithIOTimeout(20*time.Second))
				if conn != nil {
					_ = conn.Close()
				}
				done <- derr
			}()

			select {
			case <-stalled:
			case <-time.After(3 * time.Second):
				t.Fatal("server never reached stall point")
			}
			time.Sleep(30 * time.Millisecond)
			cancel()

			select {
			case derr := <-done:
				if derr == nil || !errors.Is(derr, context.Canceled) {
					t.Fatalf("Dial error = %v, want context.Canceled wrapped", derr)
				}
			case <-time.After(1 * time.Second):
				t.Fatalf("Dial did not abort within 1s after ctx cancel (ioTimeout was 20s)")
			}
		})
	}
}
