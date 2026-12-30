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

type mockExecCall struct {
	op      uint16
	params  []uint32
	dataOut []byte
}

type mockTransporter struct {
	calls   []mockExecCall
	data    []byte
	rparams []uint32
	err     error
}

func (m *mockTransporter) Exec(_ context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	var recordedOut []byte
	if dataOut != nil {
		recordedOut = append([]byte{}, dataOut...)
	}
	m.calls = append(m.calls, mockExecCall{op: op, params: append([]uint32(nil), params...), dataOut: recordedOut})
	if m.err != nil {
		return nil, m.err
	}
	if data := m.data; data != nil {
		if _, err := dst.Write(data); err != nil {
			return nil, err
		}
	}
	return m.rparams, nil
}

func (m *mockTransporter) lastCall(t *testing.T) mockExecCall {
	t.Helper()
	if len(m.calls) == 0 {
		t.Fatal("expected at least one transport Exec call")
	}
	return m.calls[len(m.calls)-1]
}

// TestStandardOpcodeAndResponseValues pins values verified in PIMA 15740:2000:
// opcodes from Clause 10.2 summary (lines 2535-2553 of text), response codes from Table 20,
// protection status from Table 9.
func TestStandardOpcodeAndResponseValues(t *testing.T) {
	ops := [][2]uint16{
		{OpDeleteObject, 0x100B},
		{OpSendObjectInfo, 0x100C},
		{OpSendObject, 0x100D},
		{OpFormatStore, 0x100F},
		{OpSetObjectProtection, 0x1012},
		{OpGetDevicePropDesc, 0x1014},
		{OpGetDevicePropValue, 0x1015},
		{OpSetDevicePropValue, 0x1016},
		{OpTerminateOpenCapture, 0x1018},
	}
	for _, kv := range ops {
		if kv[0] != kv[1] {
			t.Errorf("opcode constant = %#x, want %#x", kv[0], kv[1])
		}
	}

	respTable20 := []uint16{
		0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007,
		0x2008, 0x2009, 0x200A, 0x200B, 0x200C, 0x200D, 0x200E, 0x200F,
		0x2010, 0x2011, 0x2012, 0x2013, 0x2014, 0x2015, 0x2016, 0x2017,
		0x2018, 0x2019, 0x201A, 0x201B, 0x201C, 0x201D, 0x201E, 0x201F, 0x2020,
	}
	constants := []uint16{
		RespUndefined, RespOK, RespGeneralError, RespSessionNotOpen, RespInvalidTransactionID,
		RespOperationNotSupported, RespParameterNotSupported, RespIncompleteTransfer,
		RespInvalidStorageID, RespInvalidObjectHandle, RespDevicePropNotSupported,
		RespInvalidObjectFormatCode, RespStoreFull, RespObjectWriteProtected, RespStoreReadOnly,
		RespAccessDenied, RespNoThumbnailPresent, RespSelfTestFailed, RespPartialDeletion,
		RespStoreNotAvailable, RespSpecificationByFormatUnsupported, RespNoValidObjectInfo,
		RespInvalidCodeFormat, RespUnknownVendorCode, RespCaptureAlreadyTerminated, RespDeviceBusy,
		RespInvalidParentObject, RespInvalidDevicePropFormat, RespInvalidDevicePropValue,
		RespInvalidParameter, RespSessionAlreadyOpen, RespTransactionCancelled,
		RespSpecificationOfDestinationUnsupported,
	}
	if !reflect.DeepEqual(constants, respTable20) {
		t.Fatalf("Table 20 constants mismatch:\n got %x\nwant %x", constants, respTable20)
	}
	if ProtectionNone != 0x0000 || ProtectionReadOnly != 0x0001 {
		t.Fatalf("ProtectionStatus constants = %#x, %#x", ProtectionNone, ProtectionReadOnly)
	}
}

func TestDeleteObject(t *testing.T) {
	mt := &mockTransporter{}
	cli := NewClient(mt)
	if err := cli.DeleteObject(context.Background(), 0x80000012, 0); err != nil {
		t.Fatal(err)
	}
	got := mt.lastCall(t)
	if got.op != 0x100B || !reflect.DeepEqual(got.params, []uint32{0x80000012, 0}) || got.dataOut != nil {
		t.Fatalf("unexpected DeleteObject call: %+v", got)
	}

	// Delete all of a specific format (handle 0xFFFFFFFF, format 0x3801 EXIF/JPEG per Table 21).
	if err := cli.DeleteObject(context.Background(), 0xFFFFFFFF, 0x3801); err != nil {
		t.Fatal(err)
	}
	got = mt.lastCall(t)
	if !reflect.DeepEqual(got.params, []uint32{0xFFFFFFFF, 0x3801}) {
		t.Fatalf("DeleteObject all params = %v", got.params)
	}

	mt.err = &ptpip.ResponseError{Op: OpDeleteObject, Code: RespObjectWriteProtected}
	if err := cli.DeleteObject(context.Background(), 5, 0); !ptpip.IsResponseCode(err, RespObjectWriteProtected) {
		t.Fatalf("expected ObjectWriteProtected response error, got %v", err)
	}
}

func TestSendObjectInfoAndSendObject(t *testing.T) {
	mt := &mockTransporter{rparams: []uint32{0x00010001, 0xFFFFFFFF, 0x80000077}}
	cli := NewClient(mt)
	info := &ObjectInfo{
		StorageID:        0,
		Format:           0x3801,
		ProtectionStatus: ProtectionNone,
		Size:             4096,
		Filename:         "TEST_0001.JPG",
		CaptureDateRaw:   "20261230T120000",
	}
	stID, par, h, err := cli.SendObjectInfo(context.Background(), info, 0x00010001, 0)
	if err != nil {
		t.Fatal(err)
	}
	if stID != 0x00010001 || par != 0xFFFFFFFF || h != 0x80000077 {
		t.Fatalf("SendObjectInfo returned (%x, %x, %x)", stID, par, h)
	}
	got := mt.lastCall(t)
	if got.op != 0x100C || !reflect.DeepEqual(got.params, []uint32{0x00010001, 0}) {
		t.Fatalf("unexpected SendObjectInfo op/params: %+v", got)
	}
	decoded, err := ParseObjectInfo(got.dataOut)
	if err != nil || decoded.Filename != "TEST_0001.JPG" || decoded.Size != 4096 || decoded.Format != 0x3801 {
		t.Fatalf("SendObjectInfo ObjectInfo payload decode failed: %+v err=%v", decoded, err)
	}

	mt.rparams = []uint32{1, 2}
	if _, _, _, err := cli.SendObjectInfo(context.Background(), info, 0, 0); !errors.Is(err, ErrMalformedDataset) {
		t.Fatalf("expected ErrMalformedDataset on short rparams, got %v", err)
	}
	mt.calls = nil
	if _, _, _, err := cli.SendObjectInfo(context.Background(), nil, 0, 0); !errors.Is(err, ErrMalformedDataset) {
		t.Fatalf("expected error on nil info, got %v", err)
	}
	if len(mt.calls) != 0 {
		t.Fatal("nil info must not send operation")
	}

	mt.err = &ptpip.ResponseError{Op: OpSendObjectInfo, Code: RespStoreReadOnly}
	if _, _, _, err := cli.SendObjectInfo(context.Background(), info, 0, 0); !ptpip.IsResponseCode(err, RespStoreReadOnly) {
		t.Fatalf("expected StoreReadOnly error, got %v", err)
	}
	mt.err = nil

	payload := []byte("fake-jpeg-bytes")
	if err := cli.SendObject(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
	got = mt.lastCall(t)
	if got.op != 0x100D || got.params != nil || !bytes.Equal(got.dataOut, payload) {
		t.Fatalf("unexpected SendObject call: %+v", got)
	}

	// Nil payload must still send a non-nil empty DataOut buffer so transport selects Data Out phase
	// (CIPA DC-X005 Clause 2.3.6 null data object rule).
	if err := cli.SendObject(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	got = mt.lastCall(t)
	if got.dataOut == nil || len(got.dataOut) != 0 {
		t.Fatalf("SendObject(nil) dataOut = %#v, want non-nil empty slice", got.dataOut)
	}
}

func TestSetObjectProtectionAndStoreOps(t *testing.T) {
	mt := &mockTransporter{}
	cli := NewClient(mt)
	ctx := context.Background()

	if err := cli.SetObjectProtection(ctx, 0x80000005, ProtectionReadOnly); err != nil {
		t.Fatal(err)
	}
	got := mt.lastCall(t)
	if got.op != 0x1012 || !reflect.DeepEqual(got.params, []uint32{0x80000005, 1}) {
		t.Fatalf("unexpected SetObjectProtection call: %+v", got)
	}
	if err := cli.SetObjectProtection(ctx, 0x80000005, ProtectionNone); err != nil {
		t.Fatal(err)
	}
	if got := mt.lastCall(t); !reflect.DeepEqual(got.params, []uint32{0x80000005, 0}) {
		t.Fatalf("ProtectionNone params = %v", got.params)
	}

	// FormatStore: StorageID param 1, optional FilesystemFormat param 2 (Table 12, 0x0003 = DCF).
	if err := cli.FormatStore(ctx, 0x00010001, 3); err != nil {
		t.Fatal(err)
	}
	got = mt.lastCall(t)
	if got.op != 0x100F || !reflect.DeepEqual(got.params, []uint32{0x00010001, 3}) {
		t.Fatalf("unexpected FormatStore call: %+v", got)
	}

	// TerminateOpenCapture: param 1 = TransactionID of InitiateOpenCapture (Clause 10.4.24).
	if err := cli.TerminateOpenCapture(ctx, 0x42); err != nil {
		t.Fatal(err)
	}
	got = mt.lastCall(t)
	if got.op != 0x1018 || !reflect.DeepEqual(got.params, []uint32{0x42}) {
		t.Fatalf("unexpected TerminateOpenCapture call: %+v", got)
	}

	mt.err = &ptpip.ResponseError{Code: RespCaptureAlreadyTerminated}
	if err := cli.TerminateOpenCapture(ctx, 0x42); !ptpip.IsResponseCode(err, RespCaptureAlreadyTerminated) {
		t.Fatalf("expected CaptureAlreadyTerminated error, got %v", err)
	}
}

func TestDevicePropOperations(t *testing.T) {
	ctx := context.Background()
	mt := &mockTransporter{data: []byte{0x09, 0x08, 0x07, 0x06}}
	cli := NewClient(mt)

	descBytes := []byte{0x01, 0x50, 0x06, 0x00, 0x00, 0x01}
	mt.data = descBytes
	desc, err := cli.GetDevicePropDesc(ctx, 0x5001)
	if err != nil || !bytes.Equal(desc, descBytes) {
		t.Fatalf("GetDevicePropDesc = %v, %v", desc, err)
	}
	got := mt.lastCall(t)
	if got.op != 0x1014 || !reflect.DeepEqual(got.params, []uint32{0x5001}) || got.dataOut != nil {
		t.Fatalf("unexpected GetDevicePropDesc call: %+v", got)
	}

	mt.data = []byte{0x78, 0x56, 0x34, 0x12}
	mt.rparams = nil
	v, err := cli.GetDevicePropUint32(ctx, 0xD002)
	if err != nil || v != 0x12345678 {
		t.Fatalf("GetDevicePropUint32 = %#x, %v", v, err)
	}
	if got := mt.lastCall(t); got.op != 0x1015 || !reflect.DeepEqual(got.params, []uint32{0xD002}) {
		t.Fatalf("unexpected GetDevicePropValue call: %+v", got)
	}

	for _, bad := range [][]byte{nil, {}, {1, 2}, {1, 2, 3, 4, 5}} {
		mt.data = bad
		if _, err := cli.GetDevicePropUint32(ctx, 0xD002); !errors.Is(err, ErrMalformedDataset) {
			t.Fatalf("GetDevicePropUint32(%v) err = %v, want ErrMalformedDataset", bad, err)
		}
	}

	mt.data = nil
	if err := cli.SetDevicePropUint32(ctx, 0xD002, 0xCAFEBABE); err != nil {
		t.Fatal(err)
	}
	got = mt.lastCall(t)
	if got.op != 0x1016 || !reflect.DeepEqual(got.params, []uint32{0xD002}) || !bytes.Equal(got.dataOut, []byte{0xBE, 0xBA, 0xFE, 0xCA}) {
		t.Fatalf("unexpected SetDevicePropUint32 call: %+v", got)
	}

	// Raw property fallback for non-u32/non-string property types (e.g. UINT16 BatteryLevel etc.).
	if err := cli.SetDevicePropValue(ctx, 0x5007, []byte{0x20, 0x01}); err != nil {
		t.Fatal(err)
	}
	if got := mt.lastCall(t); !bytes.Equal(got.dataOut, []byte{0x20, 0x01}) {
		t.Fatalf("SetDevicePropValue raw = %x", got.dataOut)
	}
	mt.data = []byte{0x2A, 0x00}
	raw, err := cli.GetDevicePropValue(ctx, 0x5007)
	if err != nil || !bytes.Equal(raw, []byte{0x2A, 0x00}) {
		t.Fatalf("GetDevicePropValue raw = %x, %v", raw, err)
	}

	// String property round-trip through counted UTF-16LE (PIMA 15740:2000 Table 4).
	mt.data = encodeCountedUTF16("Canon EOS R5")
	s, err := cli.GetDevicePropString(ctx, 0x501E)
	if err != nil || s != "Canon EOS R5" {
		t.Fatalf("GetDevicePropString = %q, %v", s, err)
	}
	mt.data = []byte{0x00}
	if s, err = cli.GetDevicePropString(ctx, 0x501E); err != nil || s != "" {
		t.Fatalf("empty GetDevicePropString = %q, %v", s, err)
	}
	mt.data = append(encodeCountedUTF16("A"), 0xFF)
	if _, err = cli.GetDevicePropString(ctx, 0x501E); !errors.Is(err, ErrMalformedDataset) {
		t.Fatalf("expected ErrMalformedDataset on trailing bytes, got %v", err)
	}
	mt.data = []byte{0x03, 0x41, 0x00} // declares 3 chars but only 1 present
	if _, err = cli.GetDevicePropString(ctx, 0x501E); !errors.Is(err, ErrMalformedDataset) {
		t.Fatalf("expected ErrMalformedDataset on truncated string, got %v", err)
	}

	mt.calls = nil
	if err := cli.SetDevicePropString(ctx, 0x501E, "Jane & Bob 写真"); err != nil {
		t.Fatal(err)
	}
	got = mt.lastCall(t)
	if got.op != 0x1016 || !reflect.DeepEqual(got.params, []uint32{0x501E}) || string(got.dataOut) != string(encodeCountedUTF16("Jane & Bob 写真")) {
		t.Fatalf("unexpected SetDevicePropString call: %+v", got)
	}
	mt.calls = nil
	if err := cli.SetDevicePropString(ctx, 0x501E, strings.Repeat("a", 254)); err == nil {
		t.Fatal("expected error for 254-code-unit property string")
	}
	if len(mt.calls) != 0 {
		t.Fatal("oversized string must be rejected before transport")
	}
	// Exactly 253 UTF-16 code units is allowed (count byte 254 incl NUL).
	if err := cli.SetDevicePropString(ctx, 0x501E, strings.Repeat("b", 253)); err != nil {
		t.Fatalf("253-unit string rejected: %v", err)
	}

	mt.err = &ptpip.ResponseError{Op: OpGetDevicePropValue, Code: RespDevicePropNotSupported}
	if _, err := cli.GetDevicePropUint32(ctx, 0xFFFF); !ptpip.IsResponseCode(err, RespDevicePropNotSupported) {
		t.Fatalf("expected DevicePropNotSupported, got %v", err)
	}
	mt.err = &ptpip.ResponseError{Op: OpSetDevicePropValue, Code: RespInvalidDevicePropFormat}
	if err := cli.SetDevicePropUint32(ctx, 0x5001, 1); !ptpip.IsResponseCode(err, RespInvalidDevicePropFormat) {
		t.Fatalf("expected InvalidDevicePropFormat, got %v", err)
	}
}
