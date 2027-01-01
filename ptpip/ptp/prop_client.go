package ptp

import (
	"context"
	"errors"
	"fmt"
	"reflect"
)

// ErrPropNotSettable reports that a property is read-only on this responder.
var ErrPropNotSettable = errors.New("property is not settable")

// ErrPropValueOutOfRange reports a value rejected by the advertised form or type.
var ErrPropValueOutOfRange = errors.New("property value is not allowed")

// GetPropDesc fetches and decodes the device's current property descriptor.
func (c *Client) GetPropDesc(ctx context.Context, code uint32) (*DevicePropDesc, error) {
	raw, err := c.GetDevicePropDesc(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("get property 0x%08X descriptor: %w", code, err)
	}
	desc, err := ParseDevicePropDesc(raw)
	if err != nil {
		return nil, fmt.Errorf("parse property 0x%08X descriptor: %w", code, err)
	}
	return desc, nil
}

// GetProp returns CurrentValue from the property descriptor, without a second device round-trip.
// For 32-bit vendor codes, use GetPropTyped with the known data type instead.
func (c *Client) GetProp(ctx context.Context, code uint32) (Value, error) {
	desc, err := c.GetPropDesc(ctx, code)
	if err != nil {
		return Value{}, err
	}
	return desc.CurrentValue, nil
}

// GetPropTyped fetches raw DevicePropValue bytes using the caller's known data type.
func (c *Client) GetPropTyped(ctx context.Context, code uint32, dt DataType) (Value, error) {
	raw, err := c.GetDevicePropValue(ctx, code)
	if err != nil {
		return Value{}, fmt.Errorf("get property 0x%08X: %w", code, err)
	}
	v, err := UnmarshalPropValue(dt, raw)
	if err != nil {
		return Value{}, fmt.Errorf("decode property 0x%08X: %w", code, err)
	}
	return v, nil
}

// SetProp sends a state-changing property write without checking the responder's descriptor; callers opt in explicitly.
func (c *Client) SetProp(ctx context.Context, code uint32, v Value) error {
	b, err := v.MarshalBinary()
	if err != nil {
		return fmt.Errorf("encode property 0x%08X: %w", code, err)
	}
	if err := c.SetDevicePropValue(ctx, code, b); err != nil {
		return fmt.Errorf("set property 0x%08X: %w", code, err)
	}
	return nil
}

// PropScalar is a Go scalar with a corresponding PIMA data type.
type PropScalar interface {
	~int8 | ~int16 | ~int32 | ~int64 | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~string
}

func scalarType[T PropScalar]() DataType {
	var v T
	switch reflect.TypeOf(v).Kind() {
	case reflect.Int8:
		return DataTypeINT8
	case reflect.Int16:
		return DataTypeINT16
	case reflect.Int32:
		return DataTypeINT32
	case reflect.Int64:
		return DataTypeINT64
	case reflect.Uint8:
		return DataTypeUINT8
	case reflect.Uint16:
		return DataTypeUINT16
	case reflect.Uint32:
		return DataTypeUINT32
	case reflect.Uint64:
		return DataTypeUINT64
	default:
		return DataTypeSTR
	}
}

// GetPropAs fetches a value using the PIMA type corresponding to T.
func GetPropAs[T PropScalar](ctx context.Context, c *Client, code uint32) (T, error) {
	var zero T
	v, err := c.GetPropTyped(ctx, code, scalarType[T]())
	if err != nil {
		return zero, err
	}
	switch {
	case v.Type == DataTypeSTR:
		return reflect.ValueOf(v.Str).Convert(reflect.TypeOf(zero)).Interface().(T), nil
	case isSigned(v.Type):
		return reflect.ValueOf(v.Int).Convert(reflect.TypeOf(zero)).Interface().(T), nil
	default:
		return reflect.ValueOf(v.Uint).Convert(reflect.TypeOf(zero)).Interface().(T), nil
	}
}

// SetPropAs encodes and writes the PIMA scalar type corresponding to T.
func SetPropAs[T PropScalar](ctx context.Context, c *Client, code uint32, val T) error {
	dt := scalarType[T]()
	r := reflect.ValueOf(val)
	v := Value{Type: dt}
	switch {
	case dt == DataTypeSTR:
		v.Str = r.String()
	case isSigned(dt):
		v.Int = r.Int()
	default:
		v.Uint = r.Uint()
	}
	return c.SetProp(ctx, code, v)
}

// PropCheckOptions controls whether the precondition descriptor fetch is skipped.
type PropCheckOptions struct{ Force bool }

// GetPropChecked returns the descriptor and current value, rejecting a current value outside the advertised form.
func (c *Client) GetPropChecked(ctx context.Context, code uint32) (*DevicePropDesc, Value, error) {
	desc, err := c.GetPropDesc(ctx, code)
	if err != nil {
		return nil, Value{}, err
	}
	if uint32(desc.PropertyCode) != code {
		return desc, desc.CurrentValue, fmt.Errorf("property descriptor code 0x%x does not match requested 0x%x", desc.PropertyCode, code)
	}
	if !desc.Allows(desc.CurrentValue) {
		return desc, desc.CurrentValue, fmt.Errorf("property 0x%08X current value: %w", code, ErrPropValueOutOfRange)
	}
	return desc, desc.CurrentValue, nil
}

// SetPropChecked checks writability and allowed values before writing; Force skips the descriptor fetch and checks.
func (c *Client) SetPropChecked(ctx context.Context, code uint32, v Value, opts *PropCheckOptions) error {
	if opts == nil || !opts.Force {
		desc, err := c.GetPropDesc(ctx, code)
		if err != nil {
			return err
		}
		if uint32(desc.PropertyCode) != code {
			return fmt.Errorf("property descriptor code 0x%x does not match requested 0x%x", desc.PropertyCode, code)
		}
		if !desc.Settable() {
			return fmt.Errorf("property 0x%08X: %w", code, ErrPropNotSettable)
		}
		if !desc.Allows(v) {
			return fmt.Errorf("property 0x%08X: %w", code, ErrPropValueOutOfRange)
		}
	}
	return c.SetProp(ctx, code, v)
}
