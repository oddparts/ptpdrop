package ptp_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

type w2SessionTransport struct {
	calls    []uint32
	response []error
}

func (tr *w2SessionTransport) Exec(_ context.Context, op uint16, params []uint32, _ []byte, _ io.Writer) ([]uint32, error) {
	if op != ptp.OpOpenSession {
		return nil, errors.New("unexpected operation")
	}
	tr.calls = append(tr.calls, params[0])
	return nil, tr.response[len(tr.calls)-1]
}

func TestOpenSessionRetryOnlyInvalidParameter(t *testing.T) {
	for _, tc := range []struct {
		name     string
		id       uint32
		code     uint16
		wantCall []uint32
	}{
		{"legacy retry", 42, ptp.RespInvalidParameter, []uint32{42, 1}},
		{"zero is sent", 0, ptp.RespInvalidParameter, []uint32{0, 1}},
		{"generic error", 42, ptp.RespGeneralError, []uint32{42}},
		{"already open", 42, ptp.RespSessionAlreadyOpen, []uint32{42}},
		{"id one", 1, ptp.RespInvalidParameter, []uint32{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &w2SessionTransport{response: []error{&ptpip.ResponseError{Op: ptp.OpOpenSession, Code: tc.code}, nil}}
			err := ptp.NewClient(tr).OpenSession(context.Background(), tc.id)
			if !reflect.DeepEqual(tr.calls, tc.wantCall) {
				t.Fatalf("calls %v, want %v", tr.calls, tc.wantCall)
			}
			if len(tc.wantCall) == 2 {
				if err != nil {
					t.Fatal(err)
				}
			} else if !ptpip.IsResponseCode(err, tc.code) {
				t.Fatalf("response error = %v, want %#x", err, tc.code)
			}
		})
	}
}

type w2Call struct {
	op     uint16
	params []uint32
}

type w2Transport struct {
	calls   []w2Call
	data    []byte
	rparams []uint32
	err     error
}

func (tr *w2Transport) Exec(_ context.Context, op uint16, params []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	tr.calls = append(tr.calls, w2Call{op: op, params: append([]uint32(nil), params...)})
	if _, err := dst.Write(tr.data); err != nil {
		return nil, err
	}
	return tr.rparams, tr.err
}

func TestGetPartialObjectInfo(t *testing.T) {
	tr := &w2Transport{data: bytes.Repeat([]byte{0xA5}, 480), rparams: []uint32{470}}
	cli := ptp.NewClient(tr)
	var buf bytes.Buffer
	n, param, err := cli.GetPartialObjectInfo(context.Background(), 7, 512, 1024, &buf)
	if err != nil || n != 480 || param != 470 || buf.Len() != 480 {
		t.Fatalf("short read = (%d, %d, %v), buffer %d", n, param, err, buf.Len())
	}
	if got := tr.calls[0]; got.op != ptp.OpGetPartialObject || !reflect.DeepEqual(got.params, []uint32{7, 512, 1024}) {
		t.Fatalf("request = %+v", got)
	}
	tr.rparams = nil
	tr.data = []byte("ok")
	n, param, err = cli.GetPartialObjectInfo(context.Background(), 7, 0, 2, io.Discard)
	if err != nil || n != 2 || param != 0 {
		t.Fatalf("missing response param = (%d, %d, %v)", n, param, err)
	}
}

func TestThumbBytesAndHandleFilters(t *testing.T) {
	tr := &w2Transport{data: []byte("thumbnail")}
	cli := ptp.NewClient(tr)
	got, err := cli.ThumbBytes(context.Background(), 9)
	if err != nil || string(got) != "thumbnail" || !reflect.DeepEqual(tr.calls[0].params, []uint32{9}) {
		t.Fatalf("ThumbBytes = (%q, %v), calls %+v", got, err, tr.calls)
	}
	tr.err = &ptpip.ResponseError{Op: ptp.OpGetThumb, Code: ptp.RespNoThumbnailPresent}
	_, err = cli.ThumbBytes(context.Background(), 9)
	if !ptpip.IsResponseCode(err, ptp.RespNoThumbnailPresent) || !errors.As(err, new(*ptpip.ResponseError)) {
		t.Fatalf("missing thumbnail error = %v", err)
	}
	tr.err = nil
	tr.data = binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, 2), 11), 12)
	root, err := cli.RootObjectHandles(context.Background(), 1)
	if err != nil || !reflect.DeepEqual(root, []uint32{11, 12}) || !reflect.DeepEqual(tr.calls[2].params, []uint32{1, 0, 0xFFFFFFFF}) {
		t.Fatalf("root handles = (%v, %v), calls %+v", root, err, tr.calls)
	}
	child, err := cli.ChildObjectHandles(context.Background(), 1, 11)
	if err != nil || !reflect.DeepEqual(child, []uint32{11, 12}) || !reflect.DeepEqual(tr.calls[3].params, []uint32{1, 0, 11}) {
		t.Fatalf("child handles = (%v, %v), calls %+v", child, err, tr.calls)
	}
}

func TestPartialHelpersWithSimulator(t *testing.T) {
	sim := ptpsim.New(ptpsim.Config{})
	file := sim.AddFile("DCIM/A.JPG", []byte("abcdefghij"), time.Now())
	addr, err := sim.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sim.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := ptpip.Dial(ctx, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	cli := ptp.NewClient(conn)
	if err := cli.OpenSession(ctx, 1); err != nil {
		t.Fatal(err)
	}
	root, err := cli.RootObjectHandles(ctx, 0x00010001)
	if err != nil || len(root) != 1 || root[0] == file {
		t.Fatalf("root = %v, %v", root, err)
	}
	child, err := cli.ChildObjectHandles(ctx, 0x00010001, root[0])
	if err != nil || !reflect.DeepEqual(child, []uint32{file}) {
		t.Fatalf("child = %v, %v", child, err)
	}
	var buf bytes.Buffer
	n, _, err := cli.GetPartialObjectInfo(ctx, file, 8, 20, &buf)
	if err != nil || n != 2 || buf.String() != "ij" {
		t.Fatalf("partial = (%d, %q, %v)", n, buf.String(), err)
	}
}

func TestGetNumObjectsFilteredResponseParameter(t *testing.T) {
	tr := &w2Transport{rparams: []uint32{42}}
	cli := ptp.NewClient(tr)
	n, err := cli.GetNumObjectsFiltered(context.Background(), 1, 0x3801, 7)
	if err != nil || n != 42 || !reflect.DeepEqual(tr.calls[0].params, []uint32{1, 0x3801, 7}) {
		t.Fatalf("count = (%d, %v), call %+v", n, err, tr.calls)
	}
	n, err = cli.GetNumObjects(context.Background(), 1)
	if err != nil || n != 42 || !reflect.DeepEqual(tr.calls[1].params, []uint32{1, 0, 0}) {
		t.Fatalf("unfiltered count = (%d, %v), call %+v", n, err, tr.calls[1])
	}
	tr.rparams = nil
	_, err = cli.GetNumObjectsFiltered(context.Background(), 1, 0, 0)
	if !errors.Is(err, ptp.ErrMalformedDataset) {
		t.Fatalf("missing count error = %v", err)
	}
}
