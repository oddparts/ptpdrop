package canon

import (
	"context"
	"encoding/binary"
	"io"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type recordedCall struct {
	op     uint16
	params []uint32
	data   []byte
}

type fakeTransport struct {
	calls []recordedCall
}

func (f *fakeTransport) Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	_ = dataOut
	cp := append([]uint32(nil), params...)
	f.calls = append(f.calls, recordedCall{op: op, params: cp, data: dataOut})
	return nil, nil
}

func TestOpenSessionModesOrder(t *testing.T) {
	ft := &fakeTransport{}
	cli := ptp.NewClient(ft)
	if err := OpenSession(context.Background(), cli, SessionOpts{SessionID: 1, RemoteMode: true, EventMode: true}); err != nil {
		t.Fatal(err)
	}
	wantOps := []uint16{ptp.OpOpenSession, OpSetRemoteMode, OpSetEventMode}
	if len(ft.calls) != len(wantOps) {
		t.Fatalf("expected %d ops, got %d", len(wantOps), len(ft.calls))
	}
	for i, w := range wantOps {
		if ft.calls[i].op != w {
			t.Fatalf("op %d = 0x%x, want 0x%x", i, ft.calls[i].op, w)
		}
	}
}

func TestSetClockPayloadMatchesAirnef(t *testing.T) {
	ft := &fakeTransport{}
	cli := ptp.NewClient(ft)
	mt := time.Unix(1767000000, 0)
	if err := SetClock(context.Background(), cli, mt); err != nil {
		t.Fatal(err)
	}
	if len(ft.calls) != 1 || ft.calls[0].op != OpCanonSetDevicePropValue {
		t.Fatalf("unexpected calls: %+v", ft.calls)
	}
	c := ft.calls[0]
	if c.params != nil {
		t.Fatalf("expected zero command params, got %v", c.params)
	}
	if len(c.data) != 12 ||
		binary.LittleEndian.Uint32(c.data[0:4]) != 12 ||
		binary.LittleEndian.Uint32(c.data[4:8]) != PropDateTimeUTC ||
		binary.LittleEndian.Uint32(c.data[8:12]) != uint32(mt.Unix()) {
		t.Fatalf("unexpected clock payload: %x", c.data)
	}
}

func TestParseSSDPReplyLocation(t *testing.T) {
	msg := "HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.55:49152/upnp/CameraDevDesc.xml\r\nUSN: uuid:abc::x\r\nST: x\r\n\r\n"
	fc, ok := parseSSDPReply([]byte(msg))
	if !ok || fc.IP != "192.168.1.55" || fc.USN != "uuid:abc::x" {
		t.Fatalf("parseSSDPReply = %+v ok=%v", fc, ok)
	}
	if _, ok := parseSSDPReply([]byte("HTTP/1.1 200 OK\r\nST: x\r\n\r\n")); ok {
		t.Fatal("expected false when LOCATION missing")
	}
}
