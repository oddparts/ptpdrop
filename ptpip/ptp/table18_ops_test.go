package ptp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"oddparts.dev/ptpdrop/ptpip"
)

type trackingTransporter struct {
	mockTransporter
	lastTx uint32
}

func (t *trackingTransporter) Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	rparams, err := t.mockTransporter.Exec(ctx, op, params, dataOut, dst)
	if err == nil {
		t.lastTx = 0x00001042
	}
	return rparams, err
}

func (t *trackingTransporter) LastTransactionID() uint32 { return t.lastTx }

func TestTable18OpcodeConstants(t *testing.T) {
	want := map[uint16]string{
		OpGetThumb:             "OpGetThumb",
		OpInitiateCapture:      "OpInitiateCapture",
		OpResetDevice:          "OpResetDevice",
		OpSelfTest:             "OpSelfTest",
		OpPowerDown:            "OpPowerDown",
		OpResetDevicePropValue: "OpResetDevicePropValue",
		OpMoveObject:           "OpMoveObject",
		OpCopyObject:           "OpCopyObject",
		OpInitiateOpenCapture:  "OpInitiateOpenCapture",
	}
	values := []uint16{
		OpGetThumb, OpInitiateCapture, OpResetDevice, OpSelfTest, OpPowerDown,
		OpResetDevicePropValue, OpMoveObject, OpCopyObject, OpInitiateOpenCapture,
	}
	expected := []uint16{0x100A, 0x100E, 0x1010, 0x1011, 0x1013, 0x1017, 0x1019, 0x101A, 0x101C}
	for i, v := range values {
		if v != expected[i] {
			t.Fatalf("%s = %#x, want %#x", want[v], v, expected[i])
		}
	}
	if SelfTestDefault != 0x0000 {
		t.Fatalf("SelfTestDefault = %#x, want 0x0000", SelfTestDefault)
	}
	if ResetAllDeviceProps != 0xFFFFFFFF {
		t.Fatalf("ResetAllDeviceProps = %#x, want 0xFFFFFFFF", ResetAllDeviceProps)
	}
}

func TestTable18FullCoverage(t *testing.T) {
	// Method values reference every Table 18 operation directly so a missing method fails compilation.
	entries := []struct {
		code    uint16
		opConst uint16
		name    string
		method  any
	}{
		{0x1001, OpGetDeviceInfo, "GetDeviceInfo", (*Client).GetDeviceInfo},
		{0x1002, OpOpenSession, "OpenSession", (*Client).OpenSession},
		{0x1003, OpCloseSession, "CloseSession", (*Client).CloseSession},
		{0x1004, OpGetStorageIDs, "GetStorageIDs", (*Client).GetStorageIDs},
		{0x1005, OpGetStorageInfo, "GetStorageInfo", (*Client).GetStorageInfo},
		{0x1006, OpGetNumObjects, "GetNumObjects", (*Client).GetNumObjects},
		{0x1007, OpGetObjectHandles, "GetObjectHandles", (*Client).GetObjectHandles},
		{0x1008, OpGetObjectInfo, "GetObjectInfo", (*Client).GetObjectInfo},
		{0x1009, OpGetObject, "GetObject", (*Client).GetObject},
		{0x100A, OpGetThumb, "GetThumb", (*Client).GetThumb},
		{0x100B, OpDeleteObject, "DeleteObject", (*Client).DeleteObject},
		{0x100C, OpSendObjectInfo, "SendObjectInfo", (*Client).SendObjectInfo},
		{0x100D, OpSendObject, "SendObject", (*Client).SendObject},
		{0x100E, OpInitiateCapture, "InitiateCapture", (*Client).InitiateCapture},
		{0x100F, OpFormatStore, "FormatStore", (*Client).FormatStore},
		{0x1010, OpResetDevice, "ResetDevice", (*Client).ResetDevice},
		{0x1011, OpSelfTest, "SelfTest", (*Client).SelfTest},
		{0x1012, OpSetObjectProtection, "SetObjectProtection", (*Client).SetObjectProtection},
		{0x1013, OpPowerDown, "PowerDown", (*Client).PowerDown},
		{0x1014, OpGetDevicePropDesc, "GetDevicePropDesc", (*Client).GetDevicePropDesc},
		{0x1015, OpGetDevicePropValue, "GetDevicePropValue", (*Client).GetDevicePropValue},
		{0x1016, OpSetDevicePropValue, "SetDevicePropValue", (*Client).SetDevicePropValue},
		{0x1017, OpResetDevicePropValue, "ResetDevicePropValue", (*Client).ResetDevicePropValue},
		{0x1018, OpTerminateOpenCapture, "TerminateOpenCapture", (*Client).TerminateOpenCapture},
		{0x1019, OpMoveObject, "MoveObject", (*Client).MoveObject},
		{0x101A, OpCopyObject, "CopyObject", (*Client).CopyObject},
		{0x101B, OpGetPartialObject, "GetPartialObject", (*Client).GetPartialObject},
		{0x101C, OpInitiateOpenCapture, "InitiateOpenCapture", (*Client).InitiateOpenCapture},
	}
	if len(entries) != 28 {
		t.Fatalf("Table 18 entry count = %d, want 28", len(entries))
	}
	for i, e := range entries {
		wantCode := uint16(0x1001 + i)
		if e.code != wantCode || e.opConst != wantCode {
			t.Errorf("entry %d (%s): code=%#x opConst=%#x, want %#x", i, e.name, e.code, e.opConst, wantCode)
		}
		if e.method == nil {
			t.Errorf("entry %s has nil method", e.name)
		}
	}
}

func TestGetThumb(t *testing.T) {
	thumb := []byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 3, 0xFF, 0xD9}
	mt := &mockTransporter{data: thumb}
	cli := NewClient(mt)
	var dst bytes.Buffer
	n, err := cli.GetThumb(context.Background(), 0x80000005, &dst)
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(thumb)) || !bytes.Equal(dst.Bytes(), thumb) {
		t.Fatalf("GetThumb got n=%d data=%x, want %d %x", n, dst.Bytes(), len(thumb), thumb)
	}
	got := mt.lastCall(t)
	if got.op != 0x100A || !reflect.DeepEqual(got.params, []uint32{0x80000005}) || got.dataOut != nil {
		t.Fatalf("unexpected GetThumb call: %+v", got)
	}

	mt.err = &ptpip.ResponseError{Op: OpGetThumb, Code: RespNoThumbnailPresent}
	n, err = cli.GetThumb(context.Background(), 9, &dst)
	if n != 0 || !ptpip.IsResponseCode(err, RespNoThumbnailPresent) {
		t.Fatalf("GetThumb error case: n=%d err=%v", n, err)
	}
}

func TestInitiateCapture(t *testing.T) {
	mt := &mockTransporter{}
	cli := NewClient(mt)
	if err := cli.InitiateCapture(context.Background(), 0, 0); err != nil {
		t.Fatal(err)
	}
	got := mt.lastCall(t)
	if got.op != 0x100E || !reflect.DeepEqual(got.params, []uint32{0, 0}) || got.dataOut != nil {
		t.Fatalf("unexpected InitiateCapture call: %+v", got)
	}

	if err := cli.InitiateCapture(context.Background(), 0x00010001, 0x3801); err != nil {
		t.Fatal(err)
	}
	got = mt.lastCall(t)
	if !reflect.DeepEqual(got.params, []uint32{0x00010001, 0x3801}) {
		t.Fatalf("InitiateCapture params = %v", got.params)
	}

	mt.err = &ptpip.ResponseError{Op: OpInitiateCapture, Code: RespStoreFull}
	if err := cli.InitiateCapture(context.Background(), 1, 0); !ptpip.IsResponseCode(err, RespStoreFull) {
		t.Fatalf("expected StoreFull response error, got %v", err)
	}
}

func TestResetDeviceAndPowerDown(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   uint16
		code uint16
		call func(*Client) error
	}{
		{"ResetDevice", 0x1010, RespDeviceBusy, func(c *Client) error { return c.ResetDevice(context.Background()) }},
		{"PowerDown", 0x1013, RespOperationNotSupported, func(c *Client) error { return c.PowerDown(context.Background()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mt := &mockTransporter{}
			cli := NewClient(mt)
			if err := tc.call(cli); err != nil {
				t.Fatal(err)
			}
			got := mt.lastCall(t)
			if got.op != tc.op || len(got.params) != 0 || got.dataOut != nil {
				t.Fatalf("unexpected %s call: %+v", tc.name, got)
			}
			mt.err = &ptpip.ResponseError{Op: tc.op, Code: tc.code}
			var re *ptpip.ResponseError
			err := tc.call(cli)
			if !errors.As(err, &re) || re.Code != tc.code {
				t.Fatalf("%s expected ResponseError %#x, got %v", tc.name, tc.code, err)
			}
		})
	}
}

func TestSelfTest(t *testing.T) {
	mt := &mockTransporter{}
	cli := NewClient(mt)
	if err := cli.SelfTest(context.Background(), SelfTestDefault); err != nil {
		t.Fatal(err)
	}
	got := mt.lastCall(t)
	if got.op != 0x1011 || !reflect.DeepEqual(got.params, []uint32{0}) || got.dataOut != nil {
		t.Fatalf("unexpected SelfTest call: %+v", got)
	}

	if err := cli.SelfTest(context.Background(), 0x8001); err != nil {
		t.Fatal(err)
	}
	if got := mt.lastCall(t); !reflect.DeepEqual(got.params, []uint32{0x8001}) {
		t.Fatalf("SelfTest vendor param = %v", got.params)
	}

	mt.err = &ptpip.ResponseError{Op: OpSelfTest, Code: RespSelfTestFailed}
	if err := cli.SelfTest(context.Background(), SelfTestDefault); !ptpip.IsResponseCode(err, RespSelfTestFailed) {
		t.Fatalf("expected SelfTestFailed response error, got %v", err)
	}
}

func TestResetDevicePropValue(t *testing.T) {
	mt := &mockTransporter{}
	cli := NewClient(mt)
	if err := cli.ResetDevicePropValue(context.Background(), 0x5003); err != nil {
		t.Fatal(err)
	}
	got := mt.lastCall(t)
	if got.op != 0x1017 || !reflect.DeepEqual(got.params, []uint32{0x5003}) || got.dataOut != nil {
		t.Fatalf("unexpected ResetDevicePropValue call: %+v", got)
	}

	if err := cli.ResetDevicePropValue(context.Background(), ResetAllDeviceProps); err != nil {
		t.Fatal(err)
	}
	if got := mt.lastCall(t); !reflect.DeepEqual(got.params, []uint32{0xFFFFFFFF}) {
		t.Fatalf("ResetDevicePropValue all params = %v", got.params)
	}

	mt.err = &ptpip.ResponseError{Op: OpResetDevicePropValue, Code: RespDevicePropNotSupported}
	if err := cli.ResetDevicePropValue(context.Background(), 0x5FFF); !ptpip.IsResponseCode(err, RespDevicePropNotSupported) {
		t.Fatalf("expected DevicePropNotSupported response error, got %v", err)
	}
}

func TestMoveObject(t *testing.T) {
	mt := &mockTransporter{}
	cli := NewClient(mt)
	if err := cli.MoveObject(context.Background(), 0x80000010, 0x00010002, 0); err != nil {
		t.Fatal(err)
	}
	got := mt.lastCall(t)
	if got.op != 0x1019 || !reflect.DeepEqual(got.params, []uint32{0x80000010, 0x00010002, 0}) || got.dataOut != nil {
		t.Fatalf("unexpected MoveObject call: %+v", got)
	}

	mt.err = &ptpip.ResponseError{Op: OpMoveObject, Code: RespInvalidParentObject}
	if err := cli.MoveObject(context.Background(), 1, 1, 0xDEAD); !ptpip.IsResponseCode(err, RespInvalidParentObject) {
		t.Fatalf("expected InvalidParentObject response error, got %v", err)
	}
}

func TestCopyObject(t *testing.T) {
	mt := &mockTransporter{rparams: []uint32{0x80000099}}
	cli := NewClient(mt)
	h, err := cli.CopyObject(context.Background(), 0x80000010, 0x00010002, 0x80000020)
	if err != nil || h != 0x80000099 {
		t.Fatalf("CopyObject = (%#x, %v), want (0x80000099, nil)", h, err)
	}
	got := mt.lastCall(t)
	if got.op != 0x101A || !reflect.DeepEqual(got.params, []uint32{0x80000010, 0x00010002, 0x80000020}) || got.dataOut != nil {
		t.Fatalf("unexpected CopyObject call: %+v", got)
	}

	for _, rparams := range [][]uint32{nil, {}} {
		mt.rparams = rparams
		h, err = cli.CopyObject(context.Background(), 1, 1, 0)
		if h != 0 || !errors.Is(err, ErrMalformedDataset) {
			t.Fatalf("CopyObject rparams=%v: got (%#x, %v), want ErrMalformedDataset", rparams, h, err)
		}
	}

	mt.rparams = []uint32{0x55}
	mt.err = &ptpip.ResponseError{Op: OpCopyObject, Code: RespStoreFull}
	h, err = cli.CopyObject(context.Background(), 1, 1, 0)
	if h != 0 || !ptpip.IsResponseCode(err, RespStoreFull) {
		t.Fatalf("CopyObject StoreFull: got (%#x, %v)", h, err)
	}
}

func TestInitiateOpenCapture(t *testing.T) {
	ctx := context.Background()
	tt := &trackingTransporter{}
	cli := NewClient(tt)
	txID, err := cli.InitiateOpenCapture(ctx, 0, 0)
	if err != nil || txID != 0x00001042 {
		t.Fatalf("InitiateOpenCapture = (%#x, %v), want (0x1042, nil)", txID, err)
	}
	got := tt.lastCall(t)
	if got.op != 0x101C || !reflect.DeepEqual(got.params, []uint32{0, 0}) || got.dataOut != nil {
		t.Fatalf("unexpected InitiateOpenCapture call: %+v", got)
	}

	if err := cli.TerminateOpenCapture(ctx, txID); err != nil {
		t.Fatal(err)
	}
	termCall := tt.lastCall(t)
	if termCall.op != 0x1018 || !reflect.DeepEqual(termCall.params, []uint32{0x00001042}) {
		t.Fatalf("TerminateOpenCapture after InitiateOpenCapture call: %+v", termCall)
	}

	tt2 := &trackingTransporter{}
	cli2 := NewClient(tt2)
	if _, err := cli2.InitiateOpenCapture(ctx, 0x00010001, 0x3801); err != nil {
		t.Fatal(err)
	}
	if got := tt2.lastCall(t); !reflect.DeepEqual(got.params, []uint32{0x00010001, 0x3801}) {
		t.Fatalf("InitiateOpenCapture params = %v", got.params)
	}

	// Transports without TransactionTracker must not start physical capture.
	plain := &mockTransporter{}
	cliPlain := NewClient(plain)
	txID, err = cliPlain.InitiateOpenCapture(ctx, 0, 0)
	if err == nil || txID != 0 || !strings.Contains(err.Error(), "TransactionTracker") {
		t.Fatalf("InitiateOpenCapture without TransactionTracker = (%#x, %v)", txID, err)
	}
	if len(plain.calls) != 0 {
		t.Fatalf("unexpected InitiateOpenCapture Exec on plain transport: %+v", plain.calls)
	}

	// Non-OK response still propagates when the transport supports tracking.
	busy := &trackingTransporter{}
	busy.err = &ptpip.ResponseError{Op: OpInitiateOpenCapture, Code: RespDeviceBusy}
	txID, err = NewClient(busy).InitiateOpenCapture(ctx, 0, 0)
	if txID != 0 || !ptpip.IsResponseCode(err, RespDeviceBusy) {
		t.Fatalf("InitiateOpenCapture DeviceBusy = (%#x, %v)", txID, err)
	}
	if got := busy.lastCall(t); got.op != OpInitiateOpenCapture {
		t.Fatalf("missing InitiateOpenCapture Exec on tracking transport: %+v", got)
	}
}
