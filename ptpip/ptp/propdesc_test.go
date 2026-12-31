package ptp_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func propHex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

func TestPropValueGolden(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value ptp.Value
		hex   string
	}{
		{"int8", ptp.IntValue(ptp.DataTypeINT8, -2), "fe"},
		{"uint8", ptp.UintValue(ptp.DataTypeUINT8, 200), "c8"},
		{"int16", ptp.IntValue(ptp.DataTypeINT16, -300), "d4fe"},
		{"uint16", ptp.UintValue(ptp.DataTypeUINT16, 800), "2003"},
		{"int32", ptp.IntValue(ptp.DataTypeINT32, -2), "feffffff"},
		{"uint32", ptp.UintValue(ptp.DataTypeUINT32, 0x12345678), "78563412"},
		{"int64", ptp.IntValue(ptp.DataTypeINT64, -2), "feffffffffffffff"},
		{"uint64", ptp.UintValue(ptp.DataTypeUINT64, 0x123456789abcdef0), "f0debc9a78563412"},
		{"int128", ptp.BytesValue(ptp.DataTypeINT128, propHex("feffffffffffffffffffffffffffffff")), "feffffffffffffffffffffffffffffff"},
		{"uint128", ptp.BytesValue(ptp.DataTypeUINT128, propHex("00112233445566778899aabbccddeeff")), "00112233445566778899aabbccddeeff"},
		{"empty string", ptp.StrValue(""), "00"},
		{"A string", ptp.StrValue("A"), "0241000000"},
		{"ISO string", ptp.StrValue("ISO"), "04490053004f000000"},
		{"unicode string", ptp.StrValue("é中"), "03e9002d4e0000"},
		{"empty array", ptp.Value{Type: ptp.DataTypeAUINT8}, "00000000"},
		{"uint32 array", ptp.Value{Type: ptp.DataTypeAUINT32, Uints: []uint64{1, 256, 0x12345678}}, "03000000010000000001000078563412"},
		{"int16 array", ptp.Value{Type: ptp.DataTypeAINT16, Ints: []int64{-1, -300}}, "02000000ffffd4fe"},
		{"uint128 array", ptp.BytesValue(ptp.DataTypeAUINT128, propHex("00112233445566778899aabbccddeeff")), "0100000000112233445566778899aabbccddeeff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := propHex(tc.hex)
			got, err := tc.value.MarshalBinary()
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("encoded %x, want %x: %v", got, want, err)
			}
			decoded, err := ptp.UnmarshalPropValue(tc.value.Type, want)
			if err != nil {
				t.Fatal(err)
			}
			again, err := ptp.MarshalPropValue(decoded)
			if err != nil || !bytes.Equal(again, want) {
				t.Fatalf("roundtrip %x, %v", again, err)
			}
			if _, err := ptp.UnmarshalPropValue(tc.value.Type, append(bytes.Clone(want), 0)); err == nil {
				t.Fatal("accepted trailing byte")
			}
			for i := range want {
				if _, err := ptp.UnmarshalPropValue(tc.value.Type, want[:i]); err == nil {
					t.Fatalf("accepted truncated prefix %d", i)
				}
			}
		})
	}
	if _, err := ptp.IntValue(ptp.DataTypeINT8, 128).MarshalBinary(); err == nil {
		t.Fatal("accepted overflowing signed value")
	}
	if _, err := ptp.UintValue(ptp.DataTypeUINT8, 256).MarshalBinary(); err == nil {
		t.Fatal("accepted overflowing unsigned value")
	}
	for _, raw := range [][]byte{propHex("02 41 00"), propHex("02 00 d8 00 00"), propHex("02 00 00 00 00")} {
		if _, err := ptp.UnmarshalPropValue(ptp.DataTypeSTR, raw); !errors.Is(err, ptp.ErrMalformedDataset) {
			t.Errorf("invalid STR %x: %v", raw, err)
		}
	}
}

func TestDevicePropDescGolden(t *testing.T) {
	for _, tc := range []struct {
		name, hex string
		desc      *ptp.DevicePropDesc
	}{
		{"none", "07500400002003210300", &ptp.DevicePropDesc{PropertyCode: ptp.PropFNumber, DataType: ptp.DataTypeUINT16, GetSet: 0, DefaultValue: ptp.UintValue(ptp.DataTypeUINT16, 800), CurrentValue: ptp.UintValue(ptp.DataTypeUINT16, 801)}},
		{"range", "0750030001feffffff01fcff0a000200", &ptp.DevicePropDesc{PropertyCode: ptp.PropFNumber, DataType: ptp.DataTypeINT16, GetSet: 1, DefaultValue: ptp.IntValue(ptp.DataTypeINT16, -2), CurrentValue: ptp.IntValue(ptp.DataTypeINT16, -1), FormFlag: 1, Range: &ptp.PropRange{Min: ptp.IntValue(ptp.DataTypeINT16, -4), Max: ptp.IntValue(ptp.DataTypeINT16, 10), Step: ptp.IntValue(ptp.DataTypeINT16, 2)}}},
		{"enum", "0f500600010100000002000000020300010000000200000003000000", &ptp.DevicePropDesc{PropertyCode: ptp.PropExposureIndex, DataType: ptp.DataTypeUINT32, GetSet: 1, DefaultValue: ptp.UintValue(ptp.DataTypeUINT32, 1), CurrentValue: ptp.UintValue(ptp.DataTypeUINT32, 2), FormFlag: 2, Enum: []ptp.Value{ptp.UintValue(ptp.DataTypeUINT32, 1), ptp.UintValue(ptp.DataTypeUINT32, 2), ptp.UintValue(ptp.DataTypeUINT32, 3)}}},
		{"unknown", "075004000120032103099988", &ptp.DevicePropDesc{PropertyCode: ptp.PropFNumber, DataType: ptp.DataTypeUINT16, GetSet: 1, DefaultValue: ptp.UintValue(ptp.DataTypeUINT16, 800), CurrentValue: ptp.UintValue(ptp.DataTypeUINT16, 801), FormFlag: 9, RawForm: []byte{0x99, 0x88}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := propHex(tc.hex)
			got, err := tc.desc.MarshalBinary()
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("encoded %x, want %x: %v", got, want, err)
			}
			decoded, err := ptp.ParseDevicePropDesc(want)
			if err != nil {
				t.Fatal(err)
			}
			got, err = ptp.MarshalDevicePropDesc(decoded)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("roundtrip %x, want %x: %v", got, want, err)
			}
			if tc.name != "unknown" {
				for i := range want {
					if _, err := ptp.ParseDevicePropDesc(want[:i]); err == nil {
						t.Fatalf("accepted truncated prefix %d", i)
					}
				}
				if _, err := ptp.ParseDevicePropDesc(append(bytes.Clone(want), 0)); err == nil {
					t.Fatal("accepted trailing byte")
				}
			}
		})
	}
	d := &ptp.DevicePropDesc{DataType: ptp.DataTypeINT16, FormFlag: 1, Range: &ptp.PropRange{Min: ptp.IntValue(ptp.DataTypeINT16, -4), Max: ptp.IntValue(ptp.DataTypeINT16, 10)}}
	if !d.Allows(ptp.IntValue(ptp.DataTypeINT16, 3)) || d.Allows(ptp.IntValue(ptp.DataTypeINT16, 11)) || d.Allows(ptp.UintValue(ptp.DataTypeUINT16, 3)) {
		t.Fatal("range/type validation")
	}
}

func TestParseDateTime(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text    string
		zone    string
		nanos   int
		invalid bool
	}{
		{"20240715T120304", "EDT", 0, false},
		{"20240115T120304", "EST", 0, false},
		{"20240715T120304Z", "UTC", 0, false},
		{"20240715T120304+0200", "+0200", 0, false},
		{"20240715T120304-0530", "-0530", 0, false},
		{"20240715T120304.5", "EDT", 500000000, false},
		{"20240715T120304.0", "EDT", 0, false},
		{"20240229T120304", "EST", 0, false},
		{"20241315T120304", "", 0, true},
		{"20240132T120304", "", 0, true},
		{"20240230T120304", "", 0, true},
		{"20240115T250304", "", 0, true},
		{"20240115X120304", "", 0, true},
		{"20240115T120304garbage", "", 0, true},
		{"20240115T120304+2460", "", 0, true},
		{"20240115T120304.00", "", 0, true},
		{"20240115T120304\U0001F600", "", 0, true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			got, err := ptp.ParseDateTime(tc.text, loc)
			if (err != nil) != tc.invalid {
				t.Fatalf("date %v, err %v", got, err)
			}
			if tc.invalid {
				return
			}
			zone, _ := got.Zone()
			if zone != tc.zone || got.Nanosecond() != tc.nanos {
				t.Fatalf("date %s, zone %s, nanos %d", got, zone, got.Nanosecond())
			}
		})
	}
	o := ptp.ObjectInfo{CaptureDateRaw: "20240115T120304"}
	if _, err := o.ModificationTime(nil); err != nil {
		t.Fatal(err)
	}
}

func FuzzParseDevicePropDesc(f *testing.F) {
	for _, s := range []string{"07500400002003210300", "0750030001feffffff01fcff0a000200", "0f500600010100000002000000020300010000000200000003000000", "075004000120032103099988"} {
		f.Add(propHex(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		d, err := ptp.ParseDevicePropDesc(raw)
		if err != nil {
			return
		}
		encoded, err := d.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		again, err := ptp.ParseDevicePropDesc(encoded)
		if err != nil {
			t.Fatal(err)
		}
		canonical, err := again.MarshalBinary()
		if err != nil || !bytes.Equal(encoded, canonical) {
			t.Fatalf("descriptor encoding not stable: %x -> %x -> %x: %v", raw, encoded, canonical, err)
		}
	})
}

func FuzzUnmarshalPropValue(f *testing.F) {
	for _, tc := range []struct {
		dt  uint16
		raw []byte
	}{{uint16(ptp.DataTypeSTR), propHex("0241000000")}, {uint16(ptp.DataTypeAUINT32), propHex("03000000010000000001000078563412")}, {uint16(ptp.DataTypeINT128), make([]byte, 16)}} {
		f.Add(tc.dt, tc.raw)
	}
	f.Fuzz(func(t *testing.T, dt uint16, raw []byte) {
		v, err := ptp.UnmarshalPropValue(ptp.DataType(dt), raw)
		if err != nil {
			return
		}
		encoded, err := v.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		again, err := ptp.UnmarshalPropValue(ptp.DataType(dt), encoded)
		if err != nil {
			t.Fatal(err)
		}
		canonical, err := again.MarshalBinary()
		if err != nil || !bytes.Equal(encoded, canonical) {
			t.Fatalf("value encoding not stable: %x -> %x -> %x: %v", raw, encoded, canonical, err)
		}
	})
}

func FuzzParseDateTime(f *testing.F) {
	for _, s := range []string{"20240715T120304Z", "20240715T120304.5+0200", "20240229T120304", "20241315T120304"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) { _, _ = ptp.ParseDateTime(s, time.UTC) })
}
