package ptpusb

import (
	"bytes"
	"context"
	"testing"
)

func TestExecReaderStreamsUSBPackets(t *testing.T) {
	dev := newSimUSBDevice(64)
	c, err := Open(dev, WithMaxPacketSize(64))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	payload := bytes.Repeat([]byte("z"), 4096)
	params, err := c.ExecReader(context.Background(), 0x9001, nil, bytes.NewReader(payload), uint64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	if len(params) != 1 || params[0] != uint32(len(payload)) || len(dev.dataOutPayloads) != 1 || !bytes.Equal(dev.dataOutPayloads[0], payload) {
		t.Fatalf("response %v, data blocks %d", params, len(dev.dataOutPayloads))
	}
	zlpPayload := bytes.Repeat([]byte("a"), 52)
	if _, err := c.ExecReader(context.Background(), 0x9001, nil, bytes.NewReader(zlpPayload), uint64(len(zlpPayload))); err != nil {
		t.Fatal(err)
	}
	if len(dev.dataOutPayloads) != 2 || !bytes.Equal(dev.dataOutPayloads[1], zlpPayload) {
		t.Fatal("exact-packet data phase not delivered")
	}
}
