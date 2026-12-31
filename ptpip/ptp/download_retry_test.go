package ptp_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type w3WholeRetryTransport struct {
	obj        []byte
	calls      []uint16
	partialOK  bool
	wholeCalls int
}

func (t *w3WholeRetryTransport) Exec(_ context.Context, op uint16, params []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	t.calls = append(t.calls, op)
	switch op {
	case ptp.OpGetPartialObject:
		if !t.partialOK {
			return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespOperationNotSupported}
		}
		off, size := int(params[1]), int(params[2])
		if off+size > len(t.obj) {
			size = len(t.obj) - off
		}
		n, _ := dst.Write(t.obj[off : off+size])
		return []uint32{uint32(n)}, nil
	case ptp.OpGetObject:
		t.wholeCalls++
		if t.wholeCalls == 1 {
			_, _ = dst.Write(t.obj[:70])
			return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespDeviceBusy}
		}
		_, err := dst.Write(t.obj)
		return nil, err
	default:
		return nil, errors.New("unexpected op")
	}
}

func TestDownloadObjectWholeRetrySkipsAlreadyDeliveredPrefix(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 20) // 320 bytes
	tr := &w3WholeRetryTransport{obj: payload}
	cli := ptp.NewClient(tr)

	var out bytes.Buffer
	res, err := cli.DownloadObject(context.Background(), &out, 42, ptp.WithDownloadSizeHint(uint64(len(payload))), ptp.WithDownloadDeviceBusyRetries(3, 1))
	if err != nil {
		t.Fatalf("DownloadObject: %v", err)
	}
	if !res.UsedWholeObject || tr.wholeCalls != 2 {
		t.Fatalf("expected whole-object fallback with 1 retry, UsedWhole=%v wholeCalls=%d", res.UsedWholeObject, tr.wholeCalls)
	}
	if res.BytesWritten != int64(len(payload)) {
		t.Fatalf("BytesWritten=%d want %d", res.BytesWritten, len(payload))
	}
	if !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("reassembled output differs from original (len=%d want %d)", out.Len(), len(payload))
	}
}
