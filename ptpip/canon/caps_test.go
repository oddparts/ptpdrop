package canon_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"testing"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type capsTestCall struct {
	op     uint16
	params []uint32
}

type capsTestTransport struct {
	calls        []capsTestCall
	operations   []uint16
	partialError error
	cancelAfter  uint16
	cancel       context.CancelFunc
	deviceError  error
}

func (tr *capsTestTransport) Exec(_ context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	tr.calls = append(tr.calls, capsTestCall{op: op, params: append([]uint32(nil), params...)})
	if dataOut != nil {
		return nil, errors.New("probe sent outgoing data")
	}
	if op == tr.cancelAfter && tr.cancel != nil {
		tr.cancel()
	}
	var data []byte
	switch op {
	case ptp.OpGetDeviceInfo:
		if tr.deviceError != nil {
			return nil, tr.deviceError
		}
		data = ptp.MarshalDeviceInfo(&ptp.DeviceInfo{Model: "test camera", OperationsSupported: tr.operations, DevicePropertiesSupported: []uint16{0x5001}})
	case ptp.OpGetDevicePropDesc:
		data = []byte{1, 2}
	case ptp.OpGetStorageIDs:
		data = ptp.MarshalStorageIDs([]uint32{3})
	case canon.OpEOSGetObjectInfoEx:
		data = make([]byte, 4)
	case ptp.OpGetObjectHandles:
		data = make([]byte, 12)
		binary.LittleEndian.PutUint32(data, 2)
		binary.LittleEndian.PutUint32(data[4:], 7)
		binary.LittleEndian.PutUint32(data[8:], 8)
	case ptp.OpGetObjectInfo:
		obj := &ptp.ObjectInfo{Size: 10 << 30, Filename: "image.jpg"}
		if params[0] == 7 {
			obj.Format = ptp.FormatAssociation
		}
		data = ptp.MarshalObjectInfo(obj)
	case ptp.OpGetPartialObject:
		if params[2] > 64<<10 {
			return nil, errors.New("unbounded partial request")
		}
		if tr.partialError != nil {
			return nil, tr.partialError
		}
		data = []byte{1, 2, 3}
	default:
		return nil, errors.New("unexpected or state-changing operation")
	}
	_, err := dst.Write(data)
	return nil, err
}

func TestProbeCapabilitiesReadOnlyAdvertisedAndBounded(t *testing.T) {
	tr := &capsTestTransport{operations: []uint16{ptp.OpGetDevicePropDesc, ptp.OpGetObjectHandles, ptp.OpGetPartialObject, canon.OpEOSGetObjectInfoEx, 0x9021}}
	report, err := canon.ProbeCapabilities(t.Context(), ptp.NewClient(tr), canon.CapabilitiesOptions{AutoPickHandle: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.SupportsEOSBatchInfo || !report.SupportsPartialObject || report.SampleHandle != 8 ||
		report.EOSBatchProbe == nil || !report.EOSBatchProbe.OK || report.PartialProbe == nil || !report.PartialProbe.OK ||
		report.PropertyDescProbe == nil || !report.PropertyDescProbe.OK || !reflect.DeepEqual(report.VendorOperations, []uint16{0x9109, 0x9021}) {
		t.Fatalf("unexpected report: %+v", report)
	}
	want := []capsTestCall{
		{op: ptp.OpGetDeviceInfo},
		{op: ptp.OpGetDevicePropDesc, params: []uint32{0x5001}},
		{op: ptp.OpGetStorageIDs},
		{op: canon.OpEOSGetObjectInfoEx, params: []uint32{3, 0xffffffff, 64 << 10}},
		{op: ptp.OpGetObjectHandles, params: []uint32{3, 0, 0}},
		{op: ptp.OpGetObjectInfo, params: []uint32{7}},
		{op: ptp.OpGetObjectInfo, params: []uint32{8}},
		{op: ptp.OpGetObjectInfo, params: []uint32{8}},
		{op: ptp.OpGetPartialObject, params: []uint32{8, 0, 64 << 10}},
	}
	if !reflect.DeepEqual(tr.calls, want) {
		t.Fatalf("operations/params: got %+v, want %+v", tr.calls, want)
	}
}

func TestProbeCapabilitiesUnadvertisedAndSkipped(t *testing.T) {
	tr := &capsTestTransport{operations: []uint16{ptp.OpGetPartialObject}}
	report, err := canon.ProbeCapabilities(t.Context(), ptp.NewClient(tr), canon.CapabilitiesOptions{})
	if err != nil || report.EOSBatchProbe != nil || report.PartialProbe != nil || len(tr.calls) != 1 {
		t.Fatalf("skipped probes: report=%+v calls=%+v err=%v", report, tr.calls, err)
	}
}

func TestProbeCapabilitiesUnsupportedPartialRecorded(t *testing.T) {
	tr := &capsTestTransport{operations: []uint16{ptp.OpGetPartialObject}, partialError: &ptpip.ResponseError{Op: ptp.OpGetPartialObject, Code: ptp.RespOperationNotSupported}}
	report, err := canon.ProbeCapabilities(t.Context(), ptp.NewClient(tr), canon.CapabilitiesOptions{SampleHandle: 8})
	if err != nil || report.PartialProbe == nil || report.PartialProbe.OK || report.PartialProbe.ResponseCode != ptp.RespOperationNotSupported || report.PartialProbe.Error == "" {
		t.Fatalf("unsupported response: report=%+v err=%v", report, err)
	}
}

func TestProbeCapabilitiesCancellationAndDeviceInfoFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := &capsTestTransport{operations: []uint16{ptp.OpGetDevicePropDesc}, cancelAfter: ptp.OpGetDevicePropDesc, cancel: cancel}
	_, err := canon.ProbeCapabilities(ctx, ptp.NewClient(tr), canon.CapabilitiesOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	failure := errors.New("device unavailable")
	tr = &capsTestTransport{deviceError: failure}
	_, err = canon.ProbeCapabilities(t.Context(), ptp.NewClient(tr), canon.CapabilitiesOptions{})
	if !errors.Is(err, failure) {
		t.Fatalf("device info: %v", err)
	}
}
