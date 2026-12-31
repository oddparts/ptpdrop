package ptp_test

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestEncodeCountedUTF16Boundaries(t *testing.T) {
	got, err := ptp.EncodeCountedUTF16("中")
	if err != nil || !bytes.Equal(got, []byte{2, 0x2D, 0x4E, 0, 0}) {
		t.Fatalf("CJK encoding = %x, %v", got, err)
	}
	for _, n := range []int{253, 254} {
		got, err = ptp.EncodeCountedUTF16(strings.Repeat("中", n))
		if err != nil || len(got) != 1+2*(n+1) || int(got[0]) != n+1 {
			t.Fatalf("%d UTF-16 units = %d bytes, %v", n, len(got), err)
		}
	}
	if _, err := ptp.EncodeCountedUTF16(strings.Repeat("中", 255)); err == nil {
		t.Fatal("255 code units should exceed max NumChars")
	}
	if _, err := ptp.EncodeCountedUTF16(strings.Repeat("😀", 128)); err == nil {
		t.Fatal("128 surrogate pairs should exceed max NumChars")
	}
}

func TestMarshalObjectInfoCheckedRejectsLoss(t *testing.T) {
	o := &ptp.ObjectInfo{Filename: "A.JPG", Size: math.MaxUint32 + 1}
	if _, err := ptp.MarshalObjectInfoChecked(o); err == nil || !strings.Contains(err.Error(), "Size") {
		t.Fatalf("size error = %v", err)
	}
	o.Size = 100
	o.Filename = strings.Repeat("中", 300)
	if _, err := ptp.MarshalObjectInfoChecked(o); err == nil || !strings.Contains(err.Error(), "Filename") {
		t.Fatalf("filename error = %v", err)
	}
	if o.Size != 100 || len([]rune(o.Filename)) != 300 {
		t.Fatal("checked marshal mutated source on failure")
	}
	o.Filename = strings.Repeat("中", 254)
	got, err := ptp.MarshalObjectInfoChecked(o)
	if err != nil {
		t.Fatal(err)
	}
	if parsed, err := ptp.ParseObjectInfo(got); err != nil || parsed.Filename != o.Filename || parsed.Size != o.Size {
		t.Fatalf("round trip = %+v, %v", parsed, err)
	}
}

func TestMarshalDeviceInfoCheckedRejectsLongStrings(t *testing.T) {
	d := &ptp.DeviceInfo{Model: strings.Repeat("😀", 128)}
	if _, err := ptp.MarshalDeviceInfoChecked(d); err == nil || !strings.Contains(err.Error(), "Model") {
		t.Fatalf("model error = %v", err)
	}
	if len([]rune(d.Model)) != 128 {
		t.Fatal("checked marshal mutated source")
	}
	d.Model = strings.Repeat("中", 254)
	got, err := ptp.MarshalDeviceInfoChecked(d)
	if err != nil {
		t.Fatal(err)
	}
	if parsed, err := ptp.ParseDeviceInfo(got); err != nil || parsed.Model != d.Model {
		t.Fatalf("round trip = %+v, %v", parsed, err)
	}
}
