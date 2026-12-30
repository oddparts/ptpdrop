package ptp

import (
	"context"
	"io"
	"testing"
)

type scriptedTransporter struct {
	t     *testing.T
	op    uint16
	data  []byte
	rparm []uint32
}

func (s *scriptedTransporter) Exec(_ context.Context, op uint16, _ []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	s.t.Helper()
	if op != s.op {
		s.t.Fatalf("opcode = %#x, want %#x", op, s.op)
	}
	if s.data != nil {
		_, _ = dst.Write(s.data)
	}
	return s.rparm, nil
}

func TestGetStorageInfoAndGetNumObjects(t *testing.T) {
	si := &StorageInfo{
		StorageType: 1, FileSystemType: 2, AccessCapability: 0,
		MaxCapacityBytes: 64 << 30, FreeSpaceBytes: 32 << 30, FreeSpaceInImages: 500,
		StorageDescription: "SD Card", VolumeLabel: "CANON",
	}
	tr := &scriptedTransporter{t: t, op: OpGetStorageInfo, data: MarshalStorageInfo(si)}
	cli := NewClient(tr)
	got, err := cli.GetStorageInfo(context.Background(), 0x00010001)
	if err != nil {
		t.Fatalf("GetStorageInfo: %v", err)
	}
	if got.StorageDescription != "SD Card" || got.FreeSpaceBytes != uint64(32<<30) {
		t.Fatalf("unexpected StorageInfo: %+v", got)
	}

	tr.op = OpGetNumObjects
	tr.data = nil
	tr.rparm = []uint32{1234}
	n, err := cli.GetNumObjects(context.Background(), 0x00010001)
	if err != nil || n != 1234 {
		t.Fatalf("GetNumObjects = %d, %v", n, err)
	}

	tr.rparm = nil
	if _, err = cli.GetNumObjects(context.Background(), 1); err == nil {
		t.Fatal("expected ErrMalformedDataset on missing param")
	}
}
