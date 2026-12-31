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

func TestDownloadObjectShortReadAndRefresh(t *testing.T) {
	data := []byte("abcdefghijklmnop")
	f := &w3Transport{exec: func(_ context.Context, op uint16, p []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
		switch op {
		case ptp.OpGetPartialObject:
			if p[0] == 1 {
				return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespInvalidObjectHandle}
			}
			off := int(p[1])
			_, _ = dst.Write(data[off:min(off+3, len(data))])
			return nil, nil
		}
		t.Fatal(op)
		return nil, nil
	}}
	var out bytes.Buffer
	res, err := ptp.NewClient(f).
		DownloadObject(context.Background(), &out, 1, ptp.WithDownloadSizeHint(uint64(len(data))), ptp.WithDownloadHandleRefresh(func(context.Context) (uint32, error) { return 2, nil }))
	if err != nil || out.String() != string(data) || res.Handle != 2 || res.HandleRefreshes != 1 {
		t.Fatalf("%+v %v %q", res, err, out.String())
	}
}

type w3WriterAt struct{ data []byte }

func (w *w3WriterAt) Write([]byte) (int, error) { return 0, errors.New("must use WriteAt") }
func (w *w3WriterAt) WriteAt(p []byte, offset int64) (int, error) {
	return copy(w.data[offset:], p), nil
}

func TestDownloadObjectOffsetWriterAt(t *testing.T) {
	data := []byte("abcdefgh")
	f := &w3Transport{exec: func(_ context.Context, op uint16, p []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
		if op != ptp.OpGetPartialObject {
			t.Fatal(op)
		}
		_, err := dst.Write(data[int(p[1]):])
		return nil, err
	}}
	w := &w3WriterAt{data: make([]byte, len(data))}
	res, err := ptp.NewClient(f).DownloadObject(context.Background(), w, 1, ptp.WithDownloadSizeHint(uint64(len(data))), ptp.WithDownloadOffset(4))
	if err != nil || res.BytesWritten != 4 || string(w.data[4:]) != "efgh" {
		t.Fatalf("%+v %v %q", res, err, w.data)
	}
}

func TestDownloadObjectWholeFallback(t *testing.T) {
	data := []byte("whole")
	f := &w3Transport{exec: func(_ context.Context, op uint16, _ []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
		if op == ptp.OpGetPartialObject {
			return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespOperationNotSupported}
		}
		_, _ = dst.Write(data)
		return nil, nil
	}}
	var out bytes.Buffer
	res, err := ptp.NewClient(f).DownloadObject(context.Background(), &out, 1, ptp.WithDownloadSizeHint(5))
	if err != nil || !res.UsedWholeObject || out.String() != "whole" {
		t.Fatalf("%+v %v %s", res, err, out.String())
	}
}
