package mtp_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/mtp"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func plTestGolden() ([]byte, []mtp.ObjectProp) {
	return []byte{
		0x03, 0, 0, 0,
		0x44, 0x33, 0x22, 0x11, 0x04, 0xdc, 0x06, 0, 0x04, 0x03, 0x02, 0x01,
		0x05, 0, 0, 0, 0x07, 0xdc, 0xff, 0xff, 0x03, 0x41, 0, 0x42, 0, 0, 0,
		0x09, 0, 0, 0, 0x02, 0xdc, 0x04, 0, 0x01, 0x38,
	}, []mtp.ObjectProp{
		{Handle: 0x11223344, PropCode: mtp.PropObjectSize, DataType: ptp.DataTypeUINT32, Value: ptp.UintValue(ptp.DataTypeUINT32, 0x01020304)},
		{Handle: 5, PropCode: mtp.PropObjectFileName, DataType: ptp.DataTypeSTR, Value: ptp.StrValue("AB")},
		{Handle: 9, PropCode: mtp.PropObjectFormat, DataType: ptp.DataTypeUINT16, Value: ptp.UintValue(ptp.DataTypeUINT16, 0x3801)},
	}
}

func plTestEmptyString() []byte {
	return []byte{1, 0, 0, 0, 5, 0, 0, 0, 7, 0xdc, 0xff, 0xff, 0}
}

func TestObjectPropListGolden(t *testing.T) {
	wire, want := plTestGolden()
	str, err := ptp.MarshalPropValue(ptp.StrValue("AB"))
	if err != nil || !bytes.Equal(str, []byte{3, 0x41, 0, 0x42, 0, 0, 0}) {
		t.Fatalf("hand-encoded STR: %x, %v", str, err)
	}
	encoded, err := mtp.MarshalObjectPropList(want)
	if err != nil || !bytes.Equal(encoded, wire) {
		t.Fatalf("marshal: %x, %v; want %x", encoded, err, wire)
	}
	parsed, err := mtp.ParseObjectPropList(wire)
	if err != nil || !reflect.DeepEqual(parsed, want) {
		t.Fatalf("parse: %#v, %v; want %#v", parsed, err, want)
	}
	if roundTrip, err := mtp.ParseObjectPropList(encoded); err != nil || !reflect.DeepEqual(roundTrip, want) {
		t.Fatalf("round trip: %#v, %v", roundTrip, err)
	}
	for _, tc := range []struct {
		wire  []byte
		props []mtp.ObjectProp
	}{
		{[]byte{0, 0, 0, 0}, []mtp.ObjectProp{}},
		{plTestEmptyString(), []mtp.ObjectProp{{Handle: 5, PropCode: mtp.PropObjectFileName, DataType: ptp.DataTypeSTR, Value: ptp.StrValue("")}}},
	} {
		got, err := mtp.ParseObjectPropList(tc.wire)
		if err != nil || !reflect.DeepEqual(got, tc.props) {
			t.Fatalf("parse %x: %#v, %v", tc.wire, got, err)
		}
		encoded, err := mtp.MarshalObjectPropList(tc.props)
		if err != nil || !bytes.Equal(encoded, tc.wire) {
			t.Fatalf("marshal %x: %x, %v", tc.wire, encoded, err)
		}
	}
}

func TestObjectPropListMalformed(t *testing.T) {
	wire, props := plTestGolden()
	for i := range wire {
		if _, err := mtp.ParseObjectPropList(wire[:i]); !errors.Is(err, ptp.ErrMalformedDataset) {
			t.Fatalf("truncation %d: %v", i, err)
		}
	}
	invalidType := bytes.Clone(wire)
	invalidType[10], invalidType[11] = 0x34, 0x12
	missing := bytes.Clone(wire[:16])
	missing[0] = 2
	for _, data := range [][]byte{
		invalidType,
		missing,
		append(bytes.Clone(wire), 0),
		{0, 0, 0, 0, 0},
		{1, 0, 0, 0, 5, 0, 0, 0, 7, 0xdc, 0xff, 0xff, 0xff},
	} {
		if _, err := mtp.ParseObjectPropList(data); !errors.Is(err, ptp.ErrMalformedDataset) {
			t.Fatalf("malformed %x: %v", data, err)
		}
	}
	start := time.Now()
	if _, err := mtp.ParseObjectPropList([]byte{0xff, 0xff, 0xff, 0xff}); !errors.Is(err, ptp.ErrMalformedDataset) || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("huge count: %v", err)
	}
	props[0].DataType = ptp.DataTypeUINT16
	if _, err := mtp.MarshalObjectPropList(props); !errors.Is(err, ptp.ErrMalformedDataset) {
		t.Fatalf("type mismatch: %v", err)
	}
}

func FuzzParseObjectPropList(f *testing.F) {
	wire, _ := plTestGolden()
	f.Add(wire)
	f.Add([]byte{0, 0, 0, 0})
	f.Add(plTestEmptyString())
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{0, 0, 0, 0, 1})
	f.Add([]byte{1, 0, 0, 0, 5, 0, 0, 0, 7, 0xdc, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := mtp.ParseObjectPropList(data)
		if err != nil {
			return
		}
		m1, err := mtp.MarshalObjectPropList(got)
		if err != nil {
			t.Fatalf("marshal parsed list: %v", err)
		}
		got2, err := mtp.ParseObjectPropList(m1)
		if err != nil {
			t.Fatalf("reparse list: %v", err)
		}
		m2, err := mtp.MarshalObjectPropList(got2)
		if err != nil || !bytes.Equal(m1, m2) {
			t.Fatalf("canonical marshal: %x, %x, %v", m1, m2, err)
		}
	})
}

type plTestTransporter struct {
	t      *testing.T
	params []uint32
	data   []byte
	err    error
}

func (f *plTestTransporter) Exec(_ context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	f.t.Helper()
	if op != 0x9805 || !reflect.DeepEqual(params, f.params) || len(dataOut) != 0 {
		f.t.Fatalf("request op=%04x params=%v data=%x; want 9805 %v", op, params, dataOut, f.params)
	}
	if _, err := dst.Write(f.data); err != nil {
		f.t.Fatal(err)
	}
	return nil, f.err
}

func TestGetObjectPropList(t *testing.T) {
	wire, want := plTestGolden()
	f := &plTestTransporter{t: t, params: []uint32{0x1234, 0x3801, 0xdc07, 2, 1}, data: wire}
	c := mtp.New(ptp.NewClient(f))
	filter := mtp.PropListFilter{Handle: 0x1234, Format: 0x3801, Property: 0xdc07, GroupCode: 2, Depth: mtp.DepthChildren}
	got, err := c.GetObjectPropList(context.Background(), filter)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("get: %#v, %v", got, err)
	}
	defaults := mtp.NewPropListFilter(mtp.AllObjects)
	if defaults != (mtp.PropListFilter{Handle: 0xffffffff, Format: mtp.AllFormats, Property: mtp.AllProperties, GroupCode: 0, Depth: mtp.DepthThis}) {
		t.Fatalf("defaults: %#v", defaults)
	}
	f.params = []uint32{mtp.AllObjects, 0, 0xffffffff, 0, 0}
	if _, err := c.GetObjectPropList(context.Background(), defaults); err != nil {
		t.Fatalf("get defaults: %v", err)
	}
	f.err = &ptpip.ResponseError{Op: mtp.OpGetObjPropList, Code: mtp.RespInvalidObjectPropFormat}
	if _, err := c.GetObjectPropList(context.Background(), defaults); !mtp.IsResponseCode(err, mtp.RespInvalidObjectPropFormat) {
		t.Fatalf("response: %v", err)
	}
	for _, client := range []*mtp.Client{nil, mtp.New(nil)} {
		if _, err := client.GetObjectPropList(context.Background(), defaults); err == nil {
			t.Fatal("nil client accepted")
		}
	}
}
