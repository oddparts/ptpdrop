package ptp_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type propsTransport struct {
	desc    []byte
	value   []byte
	ops     []uint16
	params  [][]uint32
	written []byte
}

func (p *propsTransport) Exec(_ context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	p.ops = append(p.ops, op)
	p.params = append(p.params, append([]uint32(nil), params...))
	switch op {
	case ptp.OpGetDevicePropDesc:
		_, _ = dst.Write(p.desc)
	case ptp.OpGetDevicePropValue:
		_, _ = dst.Write(p.value)
	case ptp.OpSetDevicePropValue:
		p.written = append([]byte(nil), dataOut...)
	default:
		return nil, errors.New("unexpected operation")
	}
	return nil, nil
}

func TestPropertyClientChecked(t *testing.T) {
	ctx := context.Background()
	code := uint32(ptp.PropFNumber)
	transport := &propsTransport{desc: propHex("07500400002003210300")}
	c := ptp.NewClient(transport)
	v, err := c.GetProp(ctx, code)
	if err != nil || v.Uint != 801 || len(transport.ops) != 1 || transport.ops[0] != ptp.OpGetDevicePropDesc {
		t.Fatalf("GetProp: %+v, %v, ops %v", v, err, transport.ops)
	}
	transport.ops = nil
	if err := c.SetPropChecked(ctx, code, ptp.UintValue(ptp.DataTypeUINT16, 900), nil); !errors.Is(err, ptp.ErrPropNotSettable) {
		t.Fatalf("read-only: %v", err)
	}
	if len(transport.ops) != 1 || transport.ops[0] != ptp.OpGetDevicePropDesc {
		t.Fatalf("read-only sent write: %v", transport.ops)
	}
	transport.desc = propHex("075004000120032103010003e8036400")
	transport.ops = nil
	if err := c.SetPropChecked(ctx, code, ptp.UintValue(ptp.DataTypeUINT16, 1001), nil); !errors.Is(err, ptp.ErrPropValueOutOfRange) {
		t.Fatalf("out-of-range: %v", err)
	}
	if len(transport.ops) != 1 {
		t.Fatalf("out-of-range sent write: %v", transport.ops)
	}
	transport.ops = nil
	if err := c.SetPropChecked(ctx, code, ptp.UintValue(ptp.DataTypeUINT16, 800), nil); err != nil {
		t.Fatal(err)
	}
	if len(transport.ops) != 2 || transport.ops[1] != ptp.OpSetDevicePropValue || string(transport.written) != string(propHex("2003")) {
		t.Fatalf("valid write: %v %x", transport.ops, transport.written)
	}
	transport.ops = nil
	if err := c.SetPropChecked(ctx, code, ptp.UintValue(ptp.DataTypeUINT16, 1001), &ptp.PropCheckOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if len(transport.ops) != 1 || transport.ops[0] != ptp.OpSetDevicePropValue {
		t.Fatalf("force should skip desc: %v", transport.ops)
	}
	transport.desc = propHex("0750040001200321030201002003")
	if _, _, err := c.GetPropChecked(ctx, code); !errors.Is(err, ptp.ErrPropValueOutOfRange) {
		t.Fatalf("invalid advertised current value: %v", err)
	}
}

func TestPropertyClientForwardsFullWidthCode(t *testing.T) {
	const code uint32 = 0x02000010
	tr := &propsTransport{desc: propHex("07500400012003210300"), value: propHex("2003")}
	cli := ptp.NewClient(tr)
	ctx := context.Background()
	if _, err := cli.GetPropDesc(ctx, code); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.GetProp(ctx, code); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.GetPropTyped(ctx, code, ptp.DataTypeUINT16); err != nil {
		t.Fatal(err)
	}
	if err := cli.SetProp(ctx, code, ptp.UintValue(ptp.DataTypeUINT16, 800)); err != nil {
		t.Fatal(err)
	}
	for i, op := range []uint16{ptp.OpGetDevicePropDesc, ptp.OpGetDevicePropDesc, ptp.OpGetDevicePropValue, ptp.OpSetDevicePropValue} {
		if tr.ops[i] != op || len(tr.params[i]) != 1 || tr.params[i][0] != code {
			t.Fatalf("operation %d: op=0x%x params=%v, want op=0x%x code=0x%x", i, tr.ops[i], tr.params[i], op, code)
		}
	}
}

func TestPropertyClientScalars(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		raw  []byte
		run  func(*testing.T, *ptp.Client, context.Context)
	}{
		{"uint16", propHex("2003"), func(t *testing.T, c *ptp.Client, ctx context.Context) {
			got, err := ptp.GetPropAs[uint16](ctx, c, 0x5007)
			if err != nil || got != 800 {
				t.Fatalf("read: %d, %v", got, err)
			}
			if err := ptp.SetPropAs(ctx, c, 0x5007, uint16(800)); err != nil {
				t.Fatal(err)
			}
		}},
		{"uint32", propHex("78563412"), func(t *testing.T, c *ptp.Client, ctx context.Context) {
			got, err := ptp.GetPropAs[uint32](ctx, c, 0x5007)
			if err != nil || got != 0x12345678 {
				t.Fatalf("read: %d, %v", got, err)
			}
			if err := ptp.SetPropAs(ctx, c, 0x5007, uint32(0x12345678)); err != nil {
				t.Fatal(err)
			}
		}},
		{"int32", propHex("feffffff"), func(t *testing.T, c *ptp.Client, ctx context.Context) {
			got, err := ptp.GetPropAs[int32](ctx, c, 0x5007)
			if err != nil || got != -2 {
				t.Fatalf("read: %d, %v", got, err)
			}
			if err := ptp.SetPropAs(ctx, c, 0x5007, int32(-2)); err != nil {
				t.Fatal(err)
			}
		}},
		{"string", propHex("0241000000"), func(t *testing.T, c *ptp.Client, ctx context.Context) {
			got, err := ptp.GetPropAs[string](ctx, c, 0x5007)
			if err != nil || got != "A" {
				t.Fatalf("read: %q, %v", got, err)
			}
			if err := ptp.SetPropAs(ctx, c, 0x5007, "A"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &propsTransport{value: tc.raw}
			tc.run(t, ptp.NewClient(transport), ctx)
			if string(transport.written) != string(tc.raw) || len(transport.ops) != 2 || transport.ops[0] != ptp.OpGetDevicePropValue || transport.ops[1] != ptp.OpSetDevicePropValue {
				t.Fatalf("scalar ops %v wrote %x", transport.ops, transport.written)
			}
		})
	}
}
