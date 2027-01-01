package mtp_test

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
	"oddparts.dev/ptpdrop/ptpip/mtp"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type fakeTransport struct {
	t      *testing.T
	op     uint16
	params []uint32
	out    []byte
	in     []byte
	err    error
}

func (f *fakeTransport) Exec(_ context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	f.t.Helper()
	if op != f.op || !reflect.DeepEqual(params, f.params) || !bytes.Equal(dataOut, f.out) {
		f.t.Fatalf("exec op=%04x params=%v data=%x; want %04x %v %x", op, params, dataOut, f.op, f.params, f.out)
	}
	if _, err := dst.Write(f.in); err != nil {
		f.t.Fatal(err)
	}
	return []uint32{17}, f.err
}

func TestClientOperations(t *testing.T) {
	ctx := context.Background()
	f := &fakeTransport{t: t}
	c := mtp.New(ptp.NewClient(f))
	if c.PTP() == nil {
		t.Fatal("missing PTP client")
	}
	f.op, f.params, f.in = mtp.OpGetObjectPropsSupported, []uint32{0x3801}, []byte{2, 0, 0, 0, 7, 0xdc, 4, 0xdc}
	props, err := c.GetObjectPropsSupported(ctx, 0x3801)
	if err != nil || !reflect.DeepEqual(props, []uint16{mtp.PropObjectFileName, mtp.PropObjectSize}) {
		t.Fatalf("supported: %v %v", props, err)
	}
	f.op, f.params, f.in = mtp.OpGetObjectPropDesc, []uint32{0xdc04, 0x3801}, goldenDescriptions()[0].wire
	d, err := c.GetObjectPropDesc(ctx, mtp.PropObjectSize, 0x3801)
	if err != nil || d.DefaultValue.Uint != 42 {
		t.Fatalf("description: %v %v", d, err)
	}
	f.op, f.params, f.in = mtp.OpGetObjectPropValue, []uint32{13, 0xdc04}, []byte{0x2a, 0}
	v, err := c.GetObjectPropValue(ctx, 13, mtp.PropObjectSize, ptp.DataTypeUINT16)
	if err != nil || v.Uint != 42 {
		t.Fatalf("value: %v %v", v, err)
	}
	raw, err := c.GetObjectPropValueRaw(ctx, 13, mtp.PropObjectSize)
	if err != nil || !bytes.Equal(raw, f.in) {
		t.Fatalf("raw: %x %v", raw, err)
	}
	raw[0] = 0
	if f.in[0] == 0 {
		t.Fatal("raw slice aliases transport")
	}
	f.op, f.params, f.in = mtp.OpGetObjectReferences, []uint32{13}, []byte{2, 0, 0, 0, 0x34, 0x12, 0, 0, 0x78, 0x56, 0, 0}
	refs, err := c.GetObjectReferences(ctx, 13)
	if err != nil || !reflect.DeepEqual(refs, []uint32{0x1234, 0x5678}) {
		t.Fatalf("references: %v %v", refs, err)
	}
	f.op, f.params, f.in, f.out = mtp.OpSetObjectPropValue, []uint32{13, 0xdc04}, nil, []byte{0x2a, 0}
	if err := c.SetObjectPropValue(ctx, 13, mtp.PropObjectSize, ptp.UintValue(ptp.DataTypeUINT16, 42)); err != nil {
		t.Fatal(err)
	}
	f.op, f.params, f.out = mtp.OpSetObjectReferences, []uint32{13}, []byte{2, 0, 0, 0, 0x34, 0x12, 0, 0, 0x78, 0x56, 0, 0}
	if err := c.SetObjectReferences(ctx, 13, []uint32{0x1234, 0x5678}); err != nil {
		t.Fatal(err)
	}
	f.op, f.params, f.out = mtp.OpGetObjPropList, []uint32{13}, []byte{0xff}
	_, params, err := c.Execute(ctx, mtp.OpGetObjPropList, []uint32{13}, []byte{0xff})
	if err != nil || !reflect.DeepEqual(params, []uint32{17}) {
		t.Fatalf("escape hatch: %v %v", params, err)
	}
	f.err = &ptpip.ResponseError{Op: mtp.OpGetObjPropList, Code: mtp.RespInvalidObjectPropCode}
	_, _, err = c.Execute(ctx, mtp.OpGetObjPropList, []uint32{13}, []byte{0xff})
	if !mtp.IsResponseCode(err, mtp.RespInvalidObjectPropCode) {
		t.Fatalf("execute response: %v", err)
	}
	f.op, f.out = mtp.OpSetObjectReferences, []byte{2, 0, 0, 0, 0x34, 0x12, 0, 0, 0x78, 0x56, 0, 0}
	err = c.SetObjectReferences(ctx, 13, []uint32{0x1234, 0x5678})
	var re *ptpip.ResponseError
	if !mtp.IsResponseCode(err, mtp.RespInvalidObjectPropCode) || !ptpip.IsResponseCode(err, mtp.RespInvalidObjectPropCode) || !errors.As(err, &re) {
		t.Fatalf("wrapped response: %v", err)
	}
	f.op, f.params, f.out = mtp.OpSetObjectPropValue, []uint32{13, 0xdc04}, []byte{0x2a, 0}
	if err := c.SetObjectPropValue(ctx, 13, mtp.PropObjectSize, ptp.UintValue(ptp.DataTypeUINT16, 42)); !mtp.IsResponseCode(err, mtp.RespInvalidObjectPropCode) {
		t.Fatalf("set response: %v", err)
	}
	f.op, f.params, f.out, f.in = mtp.OpGetObjectReferences, []uint32{13}, nil, nil
	if _, err := c.GetObjectReferences(ctx, 13); !mtp.IsResponseCode(err, mtp.RespInvalidObjectPropCode) {
		t.Fatalf("get response: %v", err)
	}
	if _, _, err := mtp.New(nil).Execute(ctx, 0, nil, nil); err == nil {
		t.Fatal("nil client accepted")
	}
	var nilClient *mtp.Client
	if nilClient.PTP() != nil {
		t.Fatal("nil wrapper returned client")
	}
}

func TestListBounds(t *testing.T) {
	f := &fakeTransport{t: t, op: mtp.OpGetObjectReferences, params: []uint32{4}}
	c := mtp.New(ptp.NewClient(f))
	for _, data := range [][]byte{{}, {0xff, 0xff, 0xff, 0xff}, {0, 0, 0, 0, 1}, {1, 0, 0, 0, 1}} {
		f.in = data
		start := time.Now()
		if _, err := c.GetObjectReferences(context.Background(), 4); !errors.Is(err, ptp.ErrMalformedDataset) || time.Since(start) > 100*time.Millisecond {
			t.Fatalf("invalid list %x: %v", data, err)
		}
	}
	f.op, f.params, f.in = mtp.OpGetObjectPropsSupported, []uint32{0x3801}, []byte{0xff, 0xff, 0xff, 0xff}
	if _, err := c.GetObjectPropsSupported(context.Background(), 0x3801); !errors.Is(err, ptp.ErrMalformedDataset) {
		t.Fatalf("invalid property count: %v", err)
	}
}

func FuzzParseReferences(f *testing.F) {
	f.Add([]byte{2, 0, 0, 0, 1, 0, 0, 0, 2, 0, 0, 0})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		fake := &fakeTransport{t: t, op: mtp.OpGetObjectReferences, params: []uint32{1}, in: data}
		refs, err := mtp.New(ptp.NewClient(fake)).GetObjectReferences(context.Background(), 1)
		if err != nil {
			return
		}
		if len(data) < 4 || uint64(len(refs))*4 != uint64(len(data)-4) || binary.LittleEndian.Uint32(data) != uint32(len(refs)) {
			t.Fatalf("decoded invalid list: %x => %v", data, refs)
		}
	})
}
