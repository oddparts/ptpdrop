package mtp_test

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/mtp"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func goldenDescriptions() []struct {
	name string
	wire []byte
	desc mtp.ObjPropDesc
} {
	return []struct {
		name string
		wire []byte
		desc mtp.ObjPropDesc
	}{
		{
			"none",
			[]byte{0x07, 0xdc, 0x04, 0x00, 0x01, 0x2a, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
			mtp.ObjPropDesc{PropertyCode: mtp.PropObjectFileName, DataType: ptp.DataTypeUINT16, GetSet: 1, DefaultValue: ptp.UintValue(ptp.DataTypeUINT16, 42)},
		},
		{
			"enum",
			[]byte{0x04, 0xdc, 0x04, 0x00, 0x00, 0x01, 0x00, 0x78, 0x56, 0x34, 0x12, 0x02, 0x02, 0x00, 0x01, 0x00, 0x02, 0x00},
			mtp.ObjPropDesc{
				PropertyCode: mtp.PropObjectSize,
				DataType:     ptp.DataTypeUINT16,
				DefaultValue: ptp.UintValue(ptp.DataTypeUINT16, 1),
				GroupCode:    0x12345678,
				FormFlag:     mtp.FormEnumeration,
				Enum:         []ptp.Value{ptp.UintValue(ptp.DataTypeUINT16, 1), ptp.UintValue(ptp.DataTypeUINT16, 2)},
			},
		},
		{
			"range",
			[]byte{0x04, 0xdc, 0x04, 0x00, 0x01, 0x05, 0x00, 0, 0, 0, 0, 0x01, 0x00, 0x00, 0x0a, 0x00, 0x02, 0x00},
			mtp.ObjPropDesc{
				PropertyCode: mtp.PropObjectSize,
				DataType:     ptp.DataTypeUINT16,
				GetSet:       1,
				DefaultValue: ptp.UintValue(ptp.DataTypeUINT16, 5),
				FormFlag:     mtp.FormRange,
				Range:        &mtp.NumberRange{MinValue: ptp.UintValue(ptp.DataTypeUINT16, 0), MaxValue: ptp.UintValue(ptp.DataTypeUINT16, 10), StepSize: ptp.UintValue(ptp.DataTypeUINT16, 2)},
			},
		},
		{
			"unknown",
			[]byte{0x02, 0xdc, 0x02, 0x00, 0x00, 0x07, 0, 0, 0, 0, 0x80, 0x01, 0xff, 0x02},
			mtp.ObjPropDesc{PropertyCode: mtp.PropObjectFormat, DataType: ptp.DataTypeUINT8, DefaultValue: ptp.UintValue(ptp.DataTypeUINT8, 7), FormFlag: 0x80, RawForm: []byte{0x01, 0xff, 0x02}},
		},
		{
			"string",
			[]byte{0x07, 0xdc, 0xff, 0xff, 0x01, 0x03, 0x41, 0x00, 0xa9, 0x03, 0x00, 0x00, 0, 0, 0, 0, 0x06, 0x08, 0x00},
			mtp.ObjPropDesc{PropertyCode: mtp.PropObjectFileName, DataType: ptp.DataTypeSTR, GetSet: 1, DefaultValue: ptp.StrValue("AΩ"), FormFlag: mtp.FormByteArray, ArrayLength: 8},
		},
		{
			"date",
			[]byte{0x09, 0xdc, 0x02, 0, 0, 1, 0, 0, 0, 0, 0x03, 0x02, 0x32, 0, 0, 0},
			mtp.ObjPropDesc{PropertyCode: mtp.PropObjectModifiedDate, DataType: ptp.DataTypeUINT8, DefaultValue: ptp.UintValue(ptp.DataTypeUINT8, 1), FormFlag: mtp.FormDateTime, FormString: "2"},
		},
	}
}

func TestObjPropDescGolden(t *testing.T) {
	for _, tc := range goldenDescriptions() {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := mtp.MarshalObjPropDesc(&tc.desc)
			if err != nil || !bytes.Equal(wire, tc.wire) {
				t.Fatalf("marshal = %x, %v; want %x", wire, err, tc.wire)
			}
			parsed, err := mtp.ParseObjPropDesc(tc.wire)
			if err != nil || !reflect.DeepEqual(parsed, &tc.desc) {
				t.Fatalf("parse = %#v, %v; want %#v", parsed, err, tc.desc)
			}
			for i := range tc.wire {
				if tc.name == "unknown" && i >= 11 {
					continue // An unknown form may have an empty opaque payload.
				}
				if _, err := mtp.ParseObjPropDesc(tc.wire[:i]); err == nil {
					t.Fatalf("truncation at %d accepted", i)
				}
			}
		})
	}
}

func TestObjPropDescValidation(t *testing.T) {
	d := goldenDescriptions()[1].desc
	if !d.Allows(ptp.UintValue(ptp.DataTypeUINT16, 2)) || d.Allows(ptp.UintValue(ptp.DataTypeUINT16, 3)) || d.Allows(ptp.StrValue("2")) {
		t.Fatal("enumeration allows invalid value")
	}
	r := goldenDescriptions()[2].desc
	if !r.Settable() || !r.Allows(ptp.UintValue(ptp.DataTypeUINT16, 4)) || r.Allows(ptp.UintValue(ptp.DataTypeUINT16, 11)) {
		t.Fatal("range limits incorrect")
	}
	for _, data := range [][]byte{{0, 0, 4, 0, 0, 1, 0, 0, 0, 0, 2, 0xff, 0xff}, {0, 0, 0x02, 0x40, 0, 0xff, 0xff, 0xff, 0xff}} {
		start := time.Now()
		if _, err := mtp.ParseObjPropDesc(data); err == nil || time.Since(start) > 100*time.Millisecond {
			t.Fatalf("adversarial count accepted or slow: %v", err)
		}
	}
	trailing := append(bytes.Clone(goldenDescriptions()[0].wire), 0xff)
	if _, err := mtp.ParseObjPropDesc(trailing); !errors.Is(err, ptp.ErrMalformedDataset) {
		t.Fatalf("trailing data: %v", err)
	}
}

func FuzzParseObjPropDesc(f *testing.F) {
	for _, tc := range goldenDescriptions() {
		f.Add(tc.wire)
	}
	f.Add([]byte{0, 0, 0x02, 0x40, 0, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := mtp.ParseObjPropDesc(data)
		if err != nil {
			return
		}
		b, err := mtp.MarshalObjPropDesc(d)
		if err != nil {
			t.Fatalf("parsed but cannot marshal: %v", err)
		}
		d2, err := mtp.ParseObjPropDesc(b)
		if err != nil || !reflect.DeepEqual(d, d2) {
			t.Fatalf("round trip: %v, %#v / %#v", err, d, d2)
		}
	})
}
