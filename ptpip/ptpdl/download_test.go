package ptpdl_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpdl"
)

type fakeTransfer struct {
	fail   bool
	data   []byte
	cancel context.CancelFunc
}

func (f *fakeTransfer) Exec(ctx context.Context, op uint16, p []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	switch op {
	case ptp.OpGetObjectInfo:
		_, _ = dst.Write(
			ptp.MarshalObjectInfo(&ptp.ObjectInfo{StorageID: 1, Filename: "photo.jpg", Size: uint64(len(f.data)), CaptureDateRaw: "20240102T030405", ModificationDateRaw: "20240103T040506"}),
		)
		return nil, nil
	case ptp.OpGetPartialObject:
		if f.cancel != nil && p[1] > 0 {
			f.cancel()
			return nil, ctx.Err()
		}
		if f.fail && p[1] > 0 {
			return nil, errors.New("transfer failure")
		}
		start := int(p[1])
		end := min(start+int(p[2]), len(f.data))
		_, _ = dst.Write(f.data[start:end])
		return nil, nil
	}
	return nil, errors.New("unexpected operation")
}

func TestDownloadToFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeTransfer{fail: true, data: make([]byte, 8192)}
	if _, err := ptpdl.DownloadToFile(context.Background(), ptp.NewClient(f), 1, path, &ptpdl.Options{ChunkSize: 4096}); err == nil {
		t.Fatal("expected failure")
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "original" {
		t.Fatalf("destination changed: %q %v", b, err)
	}
	partials, err := filepath.Glob(filepath.Join(dir, ".ptpdl-*"))
	if err != nil || len(partials) != 0 {
		t.Fatalf("partial left: %v %v", partials, err)
	}
	f.fail = false
	if _, err := ptpdl.DownloadToFile(context.Background(), ptp.NewClient(f), 1, path, nil); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(path)
	if err != nil || len(b) != len(f.data) {
		t.Fatalf("download: %d %v", len(b), err)
	}
	stat, err := os.Stat(path)
	if err != nil || stat.ModTime().In(time.Local).Day() != 3 {
		t.Fatalf("modification timestamp: %v %v", stat, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	_, err = ptpdl.DownloadToFile(ctx, ptp.NewClient(f), 1, path, &ptpdl.Options{ChunkSize: 4096})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	b, err = os.ReadFile(path)
	if err != nil || len(b) != len(f.data) {
		t.Fatal("cancellation changed destination")
	}
	partials, err = filepath.Glob(filepath.Join(dir, ".ptpdl-*"))
	if err != nil || len(partials) != 0 {
		t.Fatalf("partial left: %v %v", partials, err)
	}
}
