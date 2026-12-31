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

type batchProvider struct{}

func (batchProvider) BatchFolder(_ context.Context, _ uint32, parent uint32) ([]ptpcat.BatchEntry, error) {
	if parent == 0xffffffff {
		return []ptpcat.BatchEntry{{Handle: 99, Info: ptp.ObjectInfo{Format: ptp.FormatAssociation, AssociationType: ptp.AssocGenericFolder, Filename: "DCIM"}}}, nil
	}
	return []ptpcat.BatchEntry{{Handle: 12345, Info: ptp.ObjectInfo{Parent: parent, Filename: "IMG.JPG", Size: 4}}}, nil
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
