package ptpfs_test

import (
	"bytes"
	"context"
	"io"
	stdfs "io/fs"
	"testing"
	"testing/fstest"

	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpfs"
)

type fsTransport struct {
	objects map[uint32]ptp.ObjectInfo
	data    map[uint32][]byte
}

func (t *fsTransport) Exec(_ context.Context, op uint16, params []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	switch op {
	case ptp.OpGetDeviceInfo:
		_, _ = dst.Write(ptp.MarshalDeviceInfo(&ptp.DeviceInfo{SerialNumber: "fs-test"}))
	case ptp.OpGetStorageIDs:
		_, _ = dst.Write(ptp.MarshalStorageIDs([]uint32{1}))
	case ptp.OpGetObjectHandles:
		var handles []uint32
		for h := range t.objects {
			handles = append(handles, h)
		}
		_, _ = dst.Write(ptp.MarshalStorageIDs(handles))
	case ptp.OpGetObjectInfo:
		obj := t.objects[params[0]]
		_, _ = dst.Write(ptp.MarshalObjectInfo(&obj))
	case ptp.OpGetObject:
		_, _ = dst.Write(t.data[params[0]])
	case ptp.OpGetPartialObject:
		data := t.data[params[0]]
		start := int(params[1])
		end := start + int(params[2])
		if start > len(data) {
			start = len(data)
		}
		if end > len(data) {
			end = len(data)
		}
		_, _ = dst.Write(data[start:end])
	}
	return nil, nil
}

func TestFSWithFSTest(t *testing.T) {
	tr := &fsTransport{
		objects: map[uint32]ptp.ObjectInfo{
			10: {StorageID: 1, Format: ptp.FormatAssociation, AssociationType: ptp.AssocGenericFolder, Filename: "DCIM"},
			20: {StorageID: 1, Parent: 10, Format: 0x3801, Filename: "A.JPG", Size: 5},
		},
		data: map[uint32][]byte{20: []byte("hello")},
	}
	camera, err := ptpfs.New(context.Background(), ptp.NewClient(tr), &ptpfs.Options{StorageID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := fstest.TestFS(camera, "DCIM", "DCIM/A.JPG"); err != nil {
		t.Fatal(err)
	}
	got, err := stdfs.ReadFile(camera, "DCIM/A.JPG")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte("hello")) {
		t.Fatalf("read %q", got)
	}
}
