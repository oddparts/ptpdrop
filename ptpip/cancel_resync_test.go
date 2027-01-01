package ptpip_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	ptpip "oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/internal/wire"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

// crsTestCancelWriter cancels its ctx once inside Write so the remaining data packets and
// OperationResponse are deterministically still unread on the command socket.
type crsTestCancelWriter struct {
	cancel context.CancelFunc
	once   sync.Once
}

func (w *crsTestCancelWriter) Write(p []byte) (int, error) {
	w.once.Do(w.cancel)
	return len(p), nil
}

func TestExecCancelResyncsCommandStream(t *testing.T) {
	sim := ptpsim.New(ptpsim.Config{})
	addr, err := sim.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sim.Close() }()

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer dialCancel()
	conn, err := ptpip.Dial(dialCtx, addr, ptpip.WithGUID(canon.DefaultGUID), ptpip.WithFriendlyName(canon.DefaultFriendlyName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	cli := ptp.NewClient(conn)
	session, err := canon.OpenProfileSession(dialCtx, cli, canon.ProfileUSB)
	if err != nil {
		t.Fatal(err)
	}
	handle := sim.AddFile("DCIM/CANCEL.JPG", bytes.Repeat([]byte{0x5a}, 256*1024), time.Now())

	for i := 0; i < 25; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		w := &crsTestCancelWriter{cancel: cancel}
		_, err := conn.Exec(ctx, ptp.OpGetObject, []uint32{handle}, nil, w)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("iteration %d: canceled GetObject err = %v, want context.Canceled", i, err)
		}
		// Every next operation on the same session must succeed with no leftover StartData/EndData.
		if _, err := conn.Exec(dialCtx, ptp.OpGetDeviceInfo, nil, nil, io.Discard); err != nil {
			t.Fatalf("iteration %d: GetDeviceInfo after cancel = %v (command stream desynced)", i, err)
		}
	}

	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := session.Close(closeCtx); err != nil {
		t.Fatalf("CloseSession after canceled transfers: %v", err)
	}
}

func TestExecCancelUnresponsivePeerClosesConn(t *testing.T) {
	r := newRig(t, func(r *rig) error {
		cmd, _, err := serverHandshake(r, 1)
		if err != nil {
			return err
		}
		if _, _, err := wire.ReadPacket(cmd, wire.MaxPacketSize); err != nil {
			return err
		}
		_ = readUntilPeerCloses(cmd)
		return nil
	})
	conn := dialMock(t, r.addr, ptpip.WithIOTimeout(5*time.Second))

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := conn.Exec(ctx, 0x1009, []uint32{1}, nil, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Exec err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("canceled Exec with unresponsive peer took %v, want <1s", elapsed)
	}

	// Connection must be closed so a caller cannot reuse a desynchronized stream.
	checkCtx, checkCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer checkCancel()
	if _, err := conn.Exec(checkCtx, 0x1001, nil, nil, io.Discard); err == nil {
		t.Fatal("Exec on connection after failed cancel drain unexpectedly succeeded")
	}
	_ = conn.Close()
	r.finishUp()
}
