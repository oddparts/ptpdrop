package ptp

import (
	"bytes"
	"testing"
	"time"
)

func TestObjectInfoRoundTrip(t *testing.T) {
	in := &ObjectInfo{
		StorageID:           0x00010001,
		Format:              0x3801,
		ProtectionStatus:    1,
		Size:                5_242_880,
		Parent:              0x80000001,
		AssociationType:     0,
		SequenceNumber:      42,
		Filename:            "IMG_1234.CR2",
		CaptureDateRaw:      "20261229T143022.0",
		ModificationDateRaw: "20261229T143022",
	}
	b := MarshalObjectInfo(in)
	out, err := ParseObjectInfo(b)
	if err != nil {
		t.Fatal(err)
	}
	if out.Filename != in.Filename || out.Size != in.Size || out.ProtectionStatus != 1 || out.Parent != in.Parent {
		t.Fatalf("round trip mismatch: %+v vs %+v", out, in)
	}
	ct, err := out.CaptureTime(time.UTC)
	if err != nil || ct.Format("20060102T150405") != "20261229T143022" {
		t.Fatalf("CaptureTime got %v err=%v", ct, err)
	}
	if !out.IsProtected() || out.IsFolder() {
		t.Fatalf("unexpected flags: %+v", out)
	}
}

func TestDeviceInfoRoundTrip(t *testing.T) {
	in := &DeviceInfo{
		StandardVersion:           100,
		VendorExtensionID:         6,
		VendorExtensionVersion:    100,
		VendorExtensionDesc:       "canon",
		OperationsSupported:       []uint16{OpOpenSession, OpGetObjectInfo},
		EventsSupported:           []uint16{0x4002},
		DevicePropertiesSupported: []uint16{0x5001},
		CaptureFormatsSupported:   []uint16{0x3801},
		ImageFormatsSupported:     []uint16{0x3801},
		Manufacturer:              "Canon Inc.",
		Model:                     "Canon EOS 6D Mark II",
		DeviceVersion:             "1.0.2",
		SerialNumber:              "000012345678",
	}
	b := MarshalDeviceInfo(in)
	out, err := ParseDeviceInfo(b)
	if err != nil {
		t.Fatal(err)
	}
	if out.Model != in.Model || out.Manufacturer != in.Manufacturer || out.SerialNumber != "12345678" {
		t.Fatalf("unexpected parsed fields: %+v", out)
	}
	if len(out.OperationsSupported) != 2 || out.OperationsSupported[1] != OpGetObjectInfo {
		t.Fatalf("ops list mismatch: %v", out.OperationsSupported)
	}
}

func TestStorageIDsRoundTrip(t *testing.T) {
	ids := []uint32{0x00010001, 0x00020000}
	b := MarshalStorageIDs(ids)
	got, err := ParseStorageIDs(b)
	if err != nil || !bytes.Equal(b, MarshalStorageIDs(got)) || len(got) != 2 || got[0] != ids[0] {
		t.Fatalf("storage IDs round trip failed: %v %v", got, err)
	}
}

func FuzzParseObjectInfo(f *testing.F) {
	f.Add(MarshalObjectInfo(&ObjectInfo{StorageID: 1, Filename: "A.JPG", CaptureDateRaw: "20260101T000000"}))
	f.Fuzz(func(t *testing.T, data []byte) {
		o, err := ParseObjectInfo(data)
		if err != nil {
			return
		}
		_, _ = o.CaptureTime(time.UTC)
		_ = o.IsFolder()
	})
}

func FuzzParseDeviceInfo(f *testing.F) {
	f.Add(MarshalDeviceInfo(&DeviceInfo{Manufacturer: "Canon", Model: "X", SerialNumber: "1"}))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseDeviceInfo(data)
	})
}
