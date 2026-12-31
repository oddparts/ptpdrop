package ptp_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestDefaultStorageID(t *testing.T) {
	ids := []uint32{9, 7}
	f := &w3Transport{exec: func(_ context.Context, op uint16, _ []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
		if op != ptp.OpGetStorageIDs {
			t.Fatal(op)
		}
		_, _ = dst.Write(ptp.MarshalStorageIDs(ids))
		return nil, nil
	}}
	c := ptp.NewClient(f)
	id, err := c.DefaultStorageID(context.Background())
	if err != nil || id != 9 {
		t.Fatalf("%d %v", id, err)
	}
	ids = nil
	_, err = c.DefaultStorageID(context.Background())
	if !errors.Is(err, ptp.ErrNoStorage) {
		t.Fatal(err)
	}
}

func TestStorageRootHandlesUsesRootOnlyParent(t *testing.T) {
	f := &w3Transport{exec: func(_ context.Context, op uint16, p []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
		switch op {
		case ptp.OpGetDeviceInfo:
			_, _ = dst.Write(ptp.MarshalDeviceInfo(&ptp.DeviceInfo{}))
		case ptp.OpGetObjectHandles:
			if len(p) != 3 || p[0] != 7 || p[1] != 0 || p[2] != ^uint32(0) {
				t.Fatalf("root query params: %v", p)
			}
			_, _ = dst.Write(ptp.MarshalStorageIDs([]uint32{123}))
		case ptp.OpOpenSession, ptp.OpCloseSession:
		default:
			t.Fatal(op)
		}
		return nil, nil
	}}
	ctx := context.Background()
	session, err := ptp.OpenSessionOn(ctx, f, &w3Closer{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close(ctx) }()
	handles, err := ptp.NewStorage(session, 7).RootHandles(ctx)
	if err != nil || len(handles) != 1 || handles[0] != 123 {
		t.Fatalf("%v %v", handles, err)
	}
}
