package ptp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
)

func TestObjectInfoAllFixedFieldsRoundTrip(t *testing.T) {
	in := &ObjectInfo{
		StorageID:           0x00010001,
		Format:              0x3801,
		ProtectionStatus:    ProtectionReadOnly,
		Size:                0x01020304,
		ThumbFormat:         0x3808,
		ThumbCompressedSize: 0x11223344,
		ThumbWidth:          160,
		ThumbHeight:         120,
		ImageWidth:          6000,
		ImageHeight:         4000,
		ImageBitDepth:       14,
		Parent:              0x80000001,
		AssociationType:     AssocGenericFolder,
		AssociationDesc:     0xCAFEBABE,
		SequenceNumber:      987654,
		Filename:            "IMG_0007.JPG",
		CaptureDateRaw:      "20261230T101112",
		ModificationDateRaw: "20261230T101113",
		Keywords:            "landscape,travel",
	}
	b := MarshalObjectInfo(in)

	// Verify exact PIMA Table 8 fixed-prefix byte offsets.
	checks := []struct {
		name string
		got  uint64
		want uint64
	}{
		{"StorageID@0", uint64(binary.LittleEndian.Uint32(b[0:4])), uint64(in.StorageID)},
		{"Format@4", uint64(binary.LittleEndian.Uint16(b[4:6])), uint64(in.Format)},
		{"ProtectionStatus@6", uint64(binary.LittleEndian.Uint16(b[6:8])), uint64(in.ProtectionStatus)},
		{"ObjectCompressedSize@8", uint64(binary.LittleEndian.Uint32(b[8:12])), in.Size},
		{"ThumbFormat@12", uint64(binary.LittleEndian.Uint16(b[12:14])), uint64(in.ThumbFormat)},
		{"ThumbCompressedSize@14", uint64(binary.LittleEndian.Uint32(b[14:18])), uint64(in.ThumbCompressedSize)},
		{"ThumbWidth@18", uint64(binary.LittleEndian.Uint32(b[18:22])), uint64(in.ThumbWidth)},
		{"ThumbHeight@22", uint64(binary.LittleEndian.Uint32(b[22:26])), uint64(in.ThumbHeight)},
		{"ImageWidth@26", uint64(binary.LittleEndian.Uint32(b[26:30])), uint64(in.ImageWidth)},
		{"ImageHeight@30", uint64(binary.LittleEndian.Uint32(b[30:34])), uint64(in.ImageHeight)},
		{"ImageBitDepth@34", uint64(binary.LittleEndian.Uint32(b[34:38])), uint64(in.ImageBitDepth)},
		{"Parent@38", uint64(binary.LittleEndian.Uint32(b[38:42])), uint64(in.Parent)},
		{"AssociationType@42", uint64(binary.LittleEndian.Uint16(b[42:44])), uint64(in.AssociationType)},
		{"AssociationDesc@44", uint64(binary.LittleEndian.Uint32(b[44:48])), uint64(in.AssociationDesc)},
		{"SequenceNumber@48", uint64(binary.LittleEndian.Uint32(b[48:52])), uint64(in.SequenceNumber)},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %#x, want %#x", c.name, c.got, c.want)
		}
	}

	out, err := ParseObjectInfo(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, in) {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", out, in)
	}
	if out.Keywords != "landscape,travel" || out.AssociationDesc != 0xCAFEBABE {
		t.Fatalf("keywords/association desc lost: %+v", out)
	}
}

func TestObjectInfoZeroNewFieldsLayoutUnchanged(t *testing.T) {
	in := &ObjectInfo{
		StorageID:           1,
		Format:              0x3801,
		Size:                12345,
		Parent:              7,
		Filename:            "A.JPG",
		CaptureDateRaw:      "20260101T000000",
		ModificationDateRaw: "20260101T000000",
	}
	b := MarshalObjectInfo(in)
	for _, r := range [][2]int{{12, 38}, {44, 48}} {
		if !bytes.Equal(b[r[0]:r[1]], make([]byte, r[1]-r[0])) {
			t.Fatalf("expected zero bytes at [%d:%d], got %x", r[0], r[1], b[r[0]:r[1]])
		}
	}

	out, err := ParseObjectInfo(b)
	if err != nil {
		t.Fatal(err)
	}
	if out.ThumbFormat != 0 || out.ThumbCompressedSize != 0 || out.ThumbWidth != 0 || out.ThumbHeight != 0 ||
		out.ImageWidth != 0 || out.ImageHeight != 0 || out.ImageBitDepth != 0 || out.AssociationDesc != 0 {
		t.Fatalf("expected zero new fields, got %+v", out)
	}

	// Keywords remain optional on parse, and trailing garbage after strings is rejected.
	withoutKeywords := b[:len(b)-3]
	out2, err := ParseObjectInfo(withoutKeywords)
	if err != nil || out2.Keywords != "" {
		t.Fatalf("parse without Keywords: out=%+v err=%v", out2, err)
	}
	if _, err := ParseObjectInfo(append(append([]byte(nil), b...), 0xFF)); !errors.Is(err, ErrMalformedDataset) {
		t.Fatalf("expected ErrMalformedDataset on trailing byte, got %v", err)
	}
}
