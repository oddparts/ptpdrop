package canon_test

import (
	"context"
	"io"
	"testing"

	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type sessionRecorder struct {
	ops    []uint16
	params [][]uint32
}

func (r *sessionRecorder) Exec(_ context.Context, op uint16, params []uint32, _ []byte, _ io.Writer) ([]uint32, error) {
	r.ops = append(r.ops, op)
	r.params = append(r.params, params)
	return nil, nil
}

func TestTransferProfileHasNoVendorPrelude(t *testing.T) {
	r := &sessionRecorder{}
	cli := ptp.NewClient(r)
	if _, err := canon.OpenProfileSession(context.Background(), cli, canon.ProfileAirnefTransfer); err != nil {
		t.Fatal(err)
	}
	if len(r.ops) != 1 || r.ops[0] != ptp.OpOpenSession {
		t.Fatalf("operations = %#v, want only OpenSession", r.ops)
	}
}

func TestSmartphoneProfilePrelude(t *testing.T) {
	r := &sessionRecorder{}
	cli := ptp.NewClient(r)
	if err := canon.ProfileSmartphone.Init(context.Background(), cli); err != nil {
		t.Fatal(err)
	}
	if len(r.ops) != 2 || r.ops[0] != canon.OpSetRemoteMode || r.ops[1] != canon.OpSetEventMode {
		t.Fatalf("operations = %#v", r.ops)
	}
	if r.params[0][0] != 0x15 || r.params[1][0] != 2 {
		t.Fatalf("parameters = %#v", r.params)
	}
}
