package ptp_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type w3Stream struct {
	w3Transport
	got []byte
}

func (f *w3Stream) ExecReader(_ context.Context, op uint16, _ []uint32, r io.Reader, n uint64) ([]uint32, error) {
	if op != ptp.OpSendObject {
		return nil, errors.New("wrong op")
	}
	f.got = make([]byte, int(n))
	_, err := io.ReadFull(r, f.got)
	return nil, err
}

func TestUploadObjectStreamingAndBoundedFallback(t *testing.T) {
	f := &w3Stream{}
	f.exec = func(_ context.Context, op uint16, _ []uint32, _ []byte, _ io.Writer) ([]uint32, error) {
		if op != ptp.OpSendObjectInfo {
			t.Fatal(op)
		}
		return []uint32{1, 0, 88}, nil
	}
	res, err := ptp.UploadObject(context.Background(), ptp.NewClient(f), &ptp.ObjectInfo{Filename: "x"}, bytes.NewBufferString("abc"), 3, 1, 0)
	if err != nil || res.Handle != 88 || string(f.got) != "abc" {
		t.Fatalf("%+v %v %q", res, err, f.got)
	}
	plain := &w3Transport{exec: func(_ context.Context, op uint16, _ []uint32, data []byte, _ io.Writer) ([]uint32, error) {
		if op != ptp.OpSendObject || string(data) != "abc" {
			t.Fatal(op, string(data))
		}
		return nil, nil
	}}
	if err := ptp.NewClient(plain).SendObjectFromReader(context.Background(), bytes.NewBufferString("abc"), 3); err != nil {
		t.Fatal(err)
	}
	if err := ptp.NewClient(plain).SendObjectFromReader(context.Background(), bytes.NewReader(nil), ptp.MaxBufferedUploadBytes+1); !errors.Is(err, ptp.ErrStreamingUnsupported) {
		t.Fatal(err)
	}
}
