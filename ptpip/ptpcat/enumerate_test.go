package ptpcat_test

import (
	"context"
	"io"
	"testing"

	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpcat"
)

type catalogTransport struct {
	objects map[uint32]ptp.ObjectInfo
}

func (t *catalogTransport) Exec(_ context.Context, op uint16, params []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	switch op {
	case ptp.OpGetDeviceInfo:
		_, _ = dst.Write(ptp.MarshalDeviceInfo(&ptp.DeviceInfo{SerialNumber: "test"}))
	case ptp.OpGetStorageIDs:
		_, _ = dst.Write(ptp.MarshalStorageIDs([]uint32{1}))
	case ptp.OpGetObjectHandles:
		parent := params[2]
		var handles []uint32
		for h, obj := range t.objects {
			if parent == 0 || obj.Parent == parent || (parent == 0xffffffff && obj.Parent == 0) {
				handles = append(handles, h)
			}
		}
		_, _ = dst.Write(ptp.MarshalStorageIDs(handles))
	case ptp.OpGetObjectInfo:
		obj, ok := t.objects[params[0]]
		if !ok {
			return nil, io.ErrUnexpectedEOF
		}
		_, _ = dst.Write(ptp.MarshalObjectInfo(&obj))
	}
	return nil, nil
}

type countingCatalogTransport struct {
	catalogTransport
	oiCalls int
	failOn  uint32
	cancel  context.CancelFunc
}

func (t *countingCatalogTransport) Exec(ctx context.Context, op uint16, params []uint32, data []byte, dst io.Writer) ([]uint32, error) {
	if op == ptp.OpGetObjectInfo {
		t.oiCalls++
		if params[0] == t.failOn {
			if t.cancel != nil {
				t.cancel()
			}
			return nil, io.ErrUnexpectedEOF
		}
	}
	return t.catalogTransport.Exec(ctx, op, params, data, dst)
}

type batchProvider struct{}

func (batchProvider) BatchFolder(_ context.Context, _ uint32, parent uint32) ([]ptpcat.BatchEntry, error) {
	if parent == 0xffffffff {
		return []ptpcat.BatchEntry{{Handle: 99, Info: ptp.ObjectInfo{Format: ptp.FormatAssociation, AssociationType: ptp.AssocGenericFolder, Filename: "DCIM"}}}, nil
	}
	return []ptpcat.BatchEntry{{Handle: 12345, Info: ptp.ObjectInfo{Parent: parent, Filename: "IMG.JPG", Size: 4}}}, nil
}

func TestEnumerateCacheUnchangedAndHandleChanges(t *testing.T) {
	tr := &countingCatalogTransport{catalogTransport: catalogTransport{objects: map[uint32]ptp.ObjectInfo{
		10: {StorageID: 1, Format: ptp.FormatAssociation, AssociationType: ptp.AssocGenericFolder, Filename: "DCIM", CaptureDateRaw: "20250101T000000"},
		20: {StorageID: 1, Parent: 10, Format: 0x3801, Filename: "A.JPG", Size: 4},
	}}}
	cache := ptpcat.NewMemoryCacheStore()
	opts := ptpcat.Options{Cache: cache, CacheKey: "test", Batch: batchProvider{}}
	cli := ptp.NewClient(tr)
	first, err := ptpcat.Enumerate(context.Background(), cli, opts)
	if err != nil || len(first.Objects) != 2 {
		t.Fatalf("first=%v, err=%v", first, err)
	}
	tr.oiCalls = 0
	second, err := ptpcat.Enumerate(context.Background(), cli, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Stats.CacheValid || second.Stats.FromCache != len(second.Objects)-1 || second.Stats.BatchCalls != 0 || second.Stats.FromBatch != 0 || len(second.Objects) != 2 {
		t.Fatalf("warm stats=%+v, objects=%v", second.Stats, second.Objects)
	}
	if second.Stats.OICalls != 1 || second.Stats.OICalls >= 5 {
		t.Fatalf("folder identity calls=%d, want one", second.Stats.OICalls)
	}
	// The one metadata call above is the folder identity proof, not a file refill.
	delete(tr.objects, 20)
	tr.objects[21] = ptp.ObjectInfo{StorageID: 1, Parent: 10, Format: 0x3801, Filename: "B.JPG", Size: 5}
	third, err := ptpcat.Enumerate(context.Background(), cli, opts)
	if err != nil || third.Objects[20].Filename != "" || third.Objects[21].Filename != "B.JPG" || third.Stats.OICalls != 2 {
		t.Fatalf("changed=%v, err=%v", third, err)
	}
	fourth, err := ptpcat.Enumerate(context.Background(), cli, opts)
	if err != nil || !fourth.Stats.CacheValid || fourth.Stats.BatchCalls != 0 || fourth.Stats.FromCache != 1 {
		t.Fatalf("unchanged=%v, err=%v", fourth, err)
	}
	folder := tr.objects[10]
	folder.Filename = "RENAMED"
	tr.objects[10] = folder
	opts.Batch = nil
	renamed, err := ptpcat.Enumerate(context.Background(), cli, opts)
	if err != nil || renamed.Stats.CacheValid || renamed.Objects[10].Filename != "RENAMED" {
		t.Fatalf("renamed=%v, err=%v", renamed, err)
	}
}

func TestEnumerateFailedPassKeepsPreviousCache(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "cancel"}[canceled], func(t *testing.T) {
			tr := &countingCatalogTransport{catalogTransport: catalogTransport{objects: map[uint32]ptp.ObjectInfo{
				20: {StorageID: 1, Format: 0x3801, Filename: "A.JPG"},
			}}}
			cache := ptpcat.NewMemoryCacheStore()
			opts := ptpcat.Options{Cache: cache, CacheKey: "test"}
			cli := ptp.NewClient(tr)
			if _, err := ptpcat.Enumerate(context.Background(), cli, opts); err != nil {
				t.Fatal(err)
			}
			tr.objects[21] = ptp.ObjectInfo{StorageID: 1, Format: 0x3801, Filename: "B.JPG"}
			tr.failOn = 21
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if canceled {
				tr.cancel = cancel
			}
			if _, err := ptpcat.Enumerate(ctx, cli, opts); err == nil {
				t.Fatal("expected failed enumeration")
			}
			cached, err := cache.LoadObjectCache(context.Background(), "test")
			if err != nil || len(cached) != 1 || cached[20].Filename != "A.JPG" {
				t.Fatalf("cache after failure=%v, err=%v", cached, err)
			}
		})
	}
}

func TestBatchEntryHandleIsPreserved(t *testing.T) {
	tr := &catalogTransport{objects: map[uint32]ptp.ObjectInfo{
		99:    {StorageID: 1, Format: ptp.FormatAssociation, AssociationType: ptp.AssocGenericFolder, Filename: "DCIM"},
		12345: {StorageID: 1, Parent: 99, Format: 0x3801, Filename: "IMG.JPG", Size: 4},
	}}
	result, err := ptpcat.Enumerate(context.Background(), ptp.NewClient(tr), ptpcat.Options{Batch: batchProvider{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := result.Objects[12345]; !ok || result.Stats.OICalls != 0 || !result.Stats.UsedBatch {
		t.Fatalf("result = %#v", result)
	}
}

func TestEnumerateBuildsDeterministicPaths(t *testing.T) {
	tr := &catalogTransport{objects: map[uint32]ptp.ObjectInfo{
		10: {StorageID: 1, Format: ptp.FormatAssociation, AssociationType: ptp.AssocGenericFolder, Filename: "DCIM"},
		20: {StorageID: 1, Parent: 10, Format: 0x3801, Filename: "IMG.JPG", Size: 4},
	}}
	result, err := ptpcat.Enumerate(context.Background(), ptp.NewClient(tr), ptpcat.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) != 2 || result.Entries[0].Path != "DCIM" || result.Entries[1].Path != "DCIM/IMG.JPG" {
		t.Fatalf("entries = %#v", result.Entries)
	}
	if result.Stats.OICalls != 2 {
		t.Fatalf("object-info calls = %d, want 2", result.Stats.OICalls)
	}
}
