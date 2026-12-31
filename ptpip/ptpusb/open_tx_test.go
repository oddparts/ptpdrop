package ptpusb

import (
	"context"
	"encoding/binary"
	"testing"
)

type w2RecordingUSB struct {
	*txRecordingUSBDevice
	commands [][]byte
}

func (d *w2RecordingUSB) BulkOut(ctx context.Context, p []byte) (int, error) {
	// The mock's command containers are emitted as a single BulkOut write.
	if len(p) >= HeaderLen && binary.LittleEndian.Uint16(p[4:6]) == TypeCommand {
		d.commands = append(d.commands, append([]byte(nil), p...))
	}
	return d.txRecordingUSBDevice.BulkOut(ctx, p)
}

func TestOpenSessionUSBTransactionSequence(t *testing.T) {
	d := &w2RecordingUSB{txRecordingUSBDevice: newTxRecordingUSBDevice()}
	c, err := Open(d)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	for i, op := range []uint16{0x1004, 0x1002, 0x1001, 0x1004} {
		if _, err := c.Exec(context.Background(), op, nil, nil, nil); err != nil {
			t.Fatalf("Exec %d: %v", i, err)
		}
		want := uint32(1)
		if i == 1 {
			want = 0
		} else if i > 1 {
			want = uint32(i - 1)
		}
		if got := c.LastTransactionID(); got != want {
			t.Fatalf("LastTransactionID after op %d = %d, want %d", i, got, want)
		}
	}
	if len(d.commands) != 4 {
		t.Fatalf("captured %d USB commands, want 4", len(d.commands))
	}
	for i, cmd := range d.commands {
		want := uint32(1)
		if i == 1 {
			want = 0
		} else if i > 1 {
			want = uint32(i - 1)
		}
		if len(cmd) < HeaderLen || binary.LittleEndian.Uint32(cmd[0:4]) != uint32(len(cmd)) ||
			binary.LittleEndian.Uint16(cmd[4:6]) != TypeCommand ||
			binary.LittleEndian.Uint16(cmd[6:8]) != []uint16{0x1004, 0x1002, 0x1001, 0x1004}[i] ||
			binary.LittleEndian.Uint32(cmd[8:12]) != want {
			t.Fatalf("USB command %d invalid header: %x, want tx %d", i, cmd, want)
		}
	}
}
