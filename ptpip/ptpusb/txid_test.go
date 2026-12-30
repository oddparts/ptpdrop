package ptpusb

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"testing"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

var (
	_ ptp.Transporter                         = (*Conn)(nil)
	_ interface{ LastTransactionID() uint32 } = (*Conn)(nil)
)

// txRecordingUSBDevice is a minimal PIMA USB Device mock that records the TransactionID of
// each Command container and immediately queues an OK Response container.
type txRecordingUSBDevice struct {
	mu      sync.Mutex
	outBuf  []byte
	inQ     [][]byte
	seenTx  []uint32
	closed  chan struct{}
	closed1 sync.Once
}

func newTxRecordingUSBDevice() *txRecordingUSBDevice {
	return &txRecordingUSBDevice{closed: make(chan struct{})}
}

func (d *txRecordingUSBDevice) BulkOut(_ context.Context, p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.outBuf = append(d.outBuf, p...)
	for len(d.outBuf) >= HeaderLen {
		declLen := int(binary.LittleEndian.Uint32(d.outBuf[0:4]))
		if declLen < HeaderLen || len(d.outBuf) < declLen {
			break
		}
		typ := binary.LittleEndian.Uint16(d.outBuf[4:6])
		code := binary.LittleEndian.Uint16(d.outBuf[6:8])
		txID := binary.LittleEndian.Uint32(d.outBuf[8:12])
		if typ == TypeCommand {
			d.seenTx = append(d.seenTx, txID)
			resp := make([]byte, HeaderLen+4)
			binary.LittleEndian.PutUint32(resp[0:4], uint32(len(resp)))
			binary.LittleEndian.PutUint16(resp[4:6], TypeResponse)
			binary.LittleEndian.PutUint16(resp[6:8], 0x2001)
			binary.LittleEndian.PutUint32(resp[8:12], txID)
			binary.LittleEndian.PutUint32(resp[12:16], uint32(code))
			d.inQ = append(d.inQ, resp)
		}
		d.outBuf = d.outBuf[declLen:]
	}
	return len(p), nil
}

func (d *txRecordingUSBDevice) BulkIn(_ context.Context, p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.inQ) == 0 {
		return 0, errors.New("ptpusb test device: no pending IN container")
	}
	b := d.inQ[0]
	d.inQ = d.inQ[1:]
	n := copy(p, b)
	if n != len(b) {
		return n, io.ErrShortBuffer
	}
	return n, nil
}

func (d *txRecordingUSBDevice) InterruptIn(ctx context.Context, _ []byte) (int, error) {
	select {
	case <-d.closed:
		return 0, errors.New("ptpusb test device closed")
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (d *txRecordingUSBDevice) Control(_ context.Context, _ ControlRequest, _ []byte) (int, error) {
	return 0, nil
}

func (d *txRecordingUSBDevice) ClearHalt(_ uint8) error { return nil }

func (d *txRecordingUSBDevice) Close() error {
	d.closed1.Do(func() { close(d.closed) })
	return nil
}

func TestUSBLastTransactionID(t *testing.T) {
	dev := newTxRecordingUSBDevice()
	conn, err := Open(dev)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if got := conn.LastTransactionID(); got != 0 {
		t.Fatalf("initial LastTransactionID = %d, want 0", got)
	}

	// Each command has 1 param and gets a 1-param response; keep responses single-container
	// per Exec so bulkStream never sees bytes for a later transaction.
	for i := 0; i < 2; i++ {
		rparams, err := conn.Exec(context.Background(), 0x9000+uint16(i), []uint32{0xA0 + uint32(i)}, nil, nil)
		if err != nil {
			t.Fatalf("Exec %d: %v", i, err)
		}
		got := conn.LastTransactionID()
		dev.mu.Lock()
		if len(dev.seenTx) != i+1 {
			t.Fatalf("device saw %d commands after Exec %d", len(dev.seenTx), i)
		}
		wireTx := dev.seenTx[i]
		dev.mu.Unlock()
		if got != wireTx {
			t.Fatalf("LastTransactionID() = %d, want Command TransactionID %d", got, wireTx)
		}
		if len(rparams) != 1 || rparams[0] != uint32(0x9000+i) {
			t.Fatalf("Exec %d rparams = %v", i, rparams)
		}
	}
	dev.mu.Lock()
	if dev.seenTx[0] == dev.seenTx[1] {
		t.Fatalf("sequential Exec calls reused TransactionID %d", dev.seenTx[0])
	}
	dev.mu.Unlock()
}
