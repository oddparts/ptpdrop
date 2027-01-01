package canon_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func rvTestFrame() ([]byte, []byte) {
	jpeg := []byte{0xff, 0xd8, 0x10, 0x20, 0xff, 0xd9}
	raw := make([]byte, 8+len(jpeg))
	binary.LittleEndian.PutUint32(raw, uint32(len(raw)))
	binary.LittleEndian.PutUint32(raw[4:], 1)
	copy(raw[8:], jpeg)
	return raw, jpeg
}

func TestViewFinderGetFrame(t *testing.T) {
	raw, jpeg := rvTestFrame()
	for _, tc := range []struct {
		name string
		data []byte
		want []byte
		bad  bool
	}{
		{"container", raw, jpeg, false},
		{"bare JPEG", jpeg, jpeg, false},
		{"container with trailer", append(append([]byte(nil), raw...), 0xa0), jpeg, false},
		{"short", raw[:7], nil, true},
		{"truncated", raw[:len(raw)-1], nil, true},
		{"bad type", append(append([]byte(nil), raw[:4]...), append([]byte{2, 0, 0, 0}, raw[8:]...)...), nil, true},
		{"missing EOI", raw[:len(raw)-2], nil, true},
		{"empty", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &rvTestTransport{exec: func(context.Context, uint16, []uint32, []byte) ([]byte, error) { return tc.data, nil }}
			frame, err := canon.NewViewFinder(ptp.NewClient(f)).GetFrame(context.Background())
			if tc.bad {
				if !errors.Is(err, ptp.ErrMalformedDataset) {
					t.Fatalf("malformed frame error = %v", err)
				}
			} else if err != nil || !bytes.Equal(frame.Raw, tc.data) || !bytes.Equal(frame.JPEG, tc.want) {
				t.Fatalf("frame = %+v, error = %v", frame, err)
			}
			calls := f.snapshot()
			if len(calls) != 1 || calls[0].op != 0x9153 || !reflect.DeepEqual(calls[0].params, []uint32{0x200000}) || len(calls[0].out) != 0 {
				t.Fatalf("frame request = %+v", calls)
			}
		})
	}
	for n := 0; n < 8; n++ {
		f := &rvTestTransport{exec: func(context.Context, uint16, []uint32, []byte) ([]byte, error) { return raw[:n], nil }}
		if _, err := canon.NewViewFinder(ptp.NewClient(f)).GetFrame(context.Background()); !errors.Is(err, ptp.ErrMalformedDataset) {
			t.Fatalf("length %d: %v", n, err)
		}
	}
}

func rvTestProperties() (*rvTestTransport, map[uint32]uint32) {
	props := map[uint32]uint32{canon.PropVFOutput: 1, canon.PropCaptureDestination: 2}
	f := &rvTestTransport{}
	f.exec = func(_ context.Context, op uint16, params []uint32, out []byte) ([]byte, error) {
		switch op {
		case ptp.OpGetDevicePropValue:
			return binary.LittleEndian.AppendUint32(nil, props[params[0]]), nil
		case canon.OpCanonSetDevicePropValue:
			if len(out) != 12 || len(params) != 0 || binary.LittleEndian.Uint32(out) != 12 {
				return nil, errors.New("invalid vendor property payload")
			}
			props[binary.LittleEndian.Uint32(out[4:])] = binary.LittleEndian.Uint32(out[8:])
			return nil, nil
		default:
			return nil, errors.New("unexpected operation")
		}
	}
	return f, props
}

func TestViewFinderStartStopRestoresOriginal(t *testing.T) {
	f, props := rvTestProperties()
	v := canon.NewSession(ptp.NewClient(f), canon.ProfileUSB).EOS().ViewFinder()
	if err := v.Start(context.Background(), canon.ViewFinderConfig{}); err != nil {
		t.Fatal(err)
	}
	calls := f.snapshot()
	if len(calls) != 4 || calls[0].op != ptp.OpGetDevicePropValue || calls[1].op != ptp.OpGetDevicePropValue || calls[2].op != 0x9110 || calls[3].op != 0x9110 ||
		!reflect.DeepEqual(calls[0].params, []uint32{0xD1B0}) ||
		!reflect.DeepEqual(calls[1].params, []uint32{0xD11C}) {
		t.Fatalf("start call order = %+v", calls)
	}
	if props[canon.PropVFOutput] != 3 || props[canon.PropCaptureDestination] != 4 {
		t.Fatalf("start property values = %v", props)
	}
	if err := v.Start(context.Background(), canon.ViewFinderConfig{}); err == nil || len(f.snapshot()) != 4 {
		t.Fatalf("duplicate start: %v", err)
	}
	props[canon.PropVFOutput], props[canon.PropCaptureDestination] = 9, 9
	if err := v.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if props[canon.PropVFOutput] != 1 || props[canon.PropCaptureDestination] != 2 {
		t.Fatalf("restored property values = %v", props)
	}
	if err := v.Stop(context.Background()); err != nil || len(f.snapshot()) != 6 {
		t.Fatalf("idempotent stop: %v; calls = %+v", err, f.snapshot())
	}
}

func TestViewFinderStartRequiresReadableOriginal(t *testing.T) {
	for _, tc := range []struct {
		name string
		code uint32
	}{{"output", canon.PropVFOutput}, {"destination", canon.PropCaptureDestination}} {
		t.Run(tc.name, func(t *testing.T) {
			f, props := rvTestProperties()
			originalExec := f.exec
			f.exec = func(ctx context.Context, op uint16, params []uint32, out []byte) ([]byte, error) {
				if op == ptp.OpGetDevicePropValue && params[0] == tc.code {
					return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespDevicePropNotSupported}
				}
				return originalExec(ctx, op, params, out)
			}
			v := canon.NewViewFinder(ptp.NewClient(f))
			if err := v.Start(context.Background(), canon.ViewFinderConfig{}); !ptpip.IsResponseCode(err, ptp.RespDevicePropNotSupported) {
				t.Fatalf("read failure: %v", err)
			}
			for _, call := range f.snapshot() {
				if call.op == canon.OpCanonSetDevicePropValue {
					t.Fatalf("mutated without restorable original: %+v", call)
				}
			}
			if props[canon.PropVFOutput] != 1 || props[canon.PropCaptureDestination] != 2 {
				t.Fatalf("original properties altered: %v", props)
			}
		})
	}
}

func TestViewFinderStopJoinsRestoreErrors(t *testing.T) {
	f, _ := rvTestProperties()
	v := canon.NewViewFinder(ptp.NewClient(f))
	if err := v.Start(context.Background(), canon.ViewFinderConfig{}); err != nil {
		t.Fatal(err)
	}
	first, second := errors.New("first restore"), errors.New("second restore")
	calls := 0
	f.exec = func(_ context.Context, op uint16, _ []uint32, _ []byte) ([]byte, error) {
		if op != canon.OpCanonSetDevicePropValue {
			return nil, errors.New("unexpected operation")
		}
		calls++
		if calls == 1 {
			return nil, first
		}
		return nil, second
	}
	if err := v.Stop(context.Background()); !errors.Is(err, first) || !errors.Is(err, second) || calls != 2 {
		t.Fatalf("joined restore errors: %v; calls = %d", err, calls)
	}
	if err := v.Stop(context.Background()); err != nil || calls != 2 {
		t.Fatalf("duplicate stop: %v; calls = %d", err, calls)
	}
}

func TestViewFinderStartRollbackAndOverrides(t *testing.T) {
	f, props := rvTestProperties()
	v := canon.NewViewFinder(ptp.NewClient(f))
	fail := errors.New("set destination")
	write := func(_ context.Context, code, value uint32) error {
		if code == canon.PropCaptureDestination {
			return fail
		}
		props[code] = value
		return nil
	}
	if err := v.Start(context.Background(), canon.ViewFinderConfig{WriteProp: write}); !errors.Is(err, fail) || props[canon.PropVFOutput] != 1 {
		t.Fatalf("rollback: %v; properties %v", err, props)
	}
	if err := v.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	readFail := errors.New("no read available")
	write = func(_ context.Context, code, value uint32) error { props[code] = value; return nil }
	if err := v.Start(context.Background(), canon.ViewFinderConfig{
		SkipRestore: true,
		ReadProp:    func(context.Context, uint32) (uint32, error) { return 0, readFail },
		WriteProp:   write,
	}); err != nil {
		t.Fatal(err)
	}
	if err := v.Stop(context.Background()); err != nil || props[canon.PropVFOutput] != 3 || props[canon.PropCaptureDestination] != 4 {
		t.Fatalf("skip restore: %v; properties %v", err, props)
	}
}

func TestViewFinderWaitForFrame(t *testing.T) {
	raw, jpeg := rvTestFrame()
	f := &rvTestTransport{}
	f.exec = func(_ context.Context, op uint16, _ []uint32, _ []byte) ([]byte, error) {
		if len(f.calls) < 3 {
			return nil, &ptpip.ResponseError{Op: op, Code: canon.RespCanonNotReady}
		}
		return raw, nil
	}
	v := canon.NewViewFinder(ptp.NewClient(f))
	frame, err := v.WaitForFrame(context.Background(), time.Second)
	if err != nil || !bytes.Equal(frame.JPEG, jpeg) || len(f.snapshot()) != 3 {
		t.Fatalf("retry result = %+v, %v; calls = %d", frame, err, len(f.snapshot()))
	}
	if !canon.IsViewFinderNotReady(&ptpip.ResponseError{Code: 0xA102}) || canon.IsViewFinderNotReady(&ptpip.ResponseError{Code: ptp.RespDeviceBusy}) {
		t.Fatal("warmup classification")
	}
	f = &rvTestTransport{exec: func(_ context.Context, op uint16, _ []uint32, _ []byte) ([]byte, error) {
		return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespDeviceBusy}
	}}
	v = canon.NewViewFinder(ptp.NewClient(f))
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Millisecond)
	defer cancel()
	if _, err := v.WaitForFrame(ctx, 0); !errors.Is(err, context.DeadlineExceeded) || len(f.snapshot()) < 2 {
		t.Fatalf("busy canceled: %v; calls = %d", err, len(f.snapshot()))
	}
	f = &rvTestTransport{exec: func(_ context.Context, op uint16, _ []uint32, _ []byte) ([]byte, error) {
		return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespInvalidParameter}
	}}
	v = canon.NewViewFinder(ptp.NewClient(f))
	start := time.Now()
	if _, err := v.WaitForFrame(context.Background(), time.Second); !ptpip.IsResponseCode(err, ptp.RespInvalidParameter) || len(f.snapshot()) != 1 || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("nonretryable error: %v; calls = %d", err, len(f.snapshot()))
	}
	ctx, cancel = context.WithCancel(context.Background())
	f = &rvTestTransport{exec: func(_ context.Context, op uint16, _ []uint32, _ []byte) ([]byte, error) {
		cancel()
		return nil, &ptpip.ResponseError{Op: op, Code: canon.RespCanonNotReady}
	}}
	v = canon.NewViewFinder(ptp.NewClient(f))
	if _, err := v.WaitForFrame(ctx, 0); !errors.Is(err, context.Canceled) || len(f.snapshot()) != 1 {
		t.Fatalf("canceled during wait: %v; calls = %d", err, len(f.snapshot()))
	}
}
