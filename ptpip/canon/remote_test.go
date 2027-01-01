package canon_test

import (
	"context"
	"errors"
	"io"
	"reflect"
	"sync"
	"testing"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type rvTestCall struct {
	op     uint16
	params []uint32
	out    []byte
}

type rvTestTransport struct {
	mu    sync.Mutex
	calls []rvTestCall
	exec  func(context.Context, uint16, []uint32, []byte) ([]byte, error)
}

func (f *rvTestTransport) Exec(ctx context.Context, op uint16, params []uint32, out []byte, dst io.Writer) ([]uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, rvTestCall{op: op, params: append([]uint32(nil), params...), out: append([]byte(nil), out...)})
	if f.exec != nil {
		data, err := f.exec(ctx, op, params, out)
		if err != nil {
			return nil, err
		}
		if _, err := dst.Write(data); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (f *rvTestTransport) snapshot() []rvTestCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := make([]rvTestCall, len(f.calls))
	copy(calls, f.calls)
	return calls
}

func TestEOSRemoteOperations(t *testing.T) {
	cases := []struct {
		name   string
		op     uint16
		params []uint32
		invoke func(*canon.EOS) error
	}{
		{"half press", 0x9128, []uint32{1, 0}, func(e *canon.EOS) error { return e.RemoteReleaseOn(context.Background(), canon.RemoteReleaseHalfPress) }},
		{"full press", 0x9128, []uint32{2, 0}, func(e *canon.EOS) error { return e.RemoteReleaseOn(context.Background(), canon.RemoteReleaseFullPress) }},
		{"release", 0x9129, []uint32{2}, func(e *canon.EOS) error {
			return e.RemoteReleaseOff(context.Background(), canon.RemoteReleaseFullPress)
		}},
		{"bulb start", 0x9125, nil, func(e *canon.EOS) error { return e.BulbStart(context.Background()) }},
		{"bulb end", 0x9126, nil, func(e *canon.EOS) error { return e.BulbEnd(context.Background()) }},
		{"lens reverse", 0x9155, []uint32{0x8003}, func(e *canon.EOS) error { return e.DriveLens(context.Background(), canon.DriveLensReverse+3) }},
		{"keep on", 0x911D, nil, func(e *canon.EOS) error { return e.KeepDeviceOn(context.Background()) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &rvTestTransport{}
			e := canon.NewSession(ptp.NewClient(f), canon.ProfileUSB).EOS()
			if err := tc.invoke(e); err != nil {
				t.Fatal(err)
			}
			calls := f.snapshot()
			if len(calls) != 1 || calls[0].op != tc.op || !reflect.DeepEqual(calls[0].params, tc.params) || len(calls[0].out) != 0 {
				t.Fatalf("wire calls = %+v, want op %#x params %v", calls, tc.op, tc.params)
			}
			f.exec = func(_ context.Context, op uint16, _ []uint32, _ []byte) ([]byte, error) {
				return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespDeviceBusy}
			}
			if err := tc.invoke(e); !ptpip.IsResponseCode(err, ptp.RespDeviceBusy) {
				t.Fatalf("response wrapping: %v", err)
			}
			cause := errors.New("transport failed")
			f.exec = func(context.Context, uint16, []uint32, []byte) ([]byte, error) { return nil, cause }
			if err := tc.invoke(e); !errors.Is(err, cause) {
				t.Fatalf("transport wrapping: %v", err)
			}
		})
	}
}
