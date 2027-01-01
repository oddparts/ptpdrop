package canon

import (
	"context"
	"errors"
	"fmt"
	"io"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// CapabilitiesOptions selects optional read-only object probes; zero values skip handle probes.
type CapabilitiesOptions struct {
	SampleHandle     uint32
	AutoPickHandle   bool
	SkipObjectProbes bool
}

// ProbeCheck records one attempted read; a rejected operation does not abort the report.
type ProbeCheck struct {
	Attempted    bool   `json:"attempted"`
	OK           bool   `json:"ok"`
	ResponseCode uint16 `json:"response_code,omitempty"`
	Error        string `json:"error,omitempty"`
}

// Capabilities reports advertised operations and the results of safe read-only probes.
type Capabilities struct {
	Manufacturer          string      `json:"manufacturer"`
	Model                 string      `json:"model"`
	DeviceVersion         string      `json:"device_version"`
	SerialNumber          string      `json:"serial_number"`
	VendorOperations      []uint16    `json:"vendor_operations"`
	OperationCount        int         `json:"operation_count"`
	EventCount            int         `json:"event_count"`
	DevicePropertyCount   int         `json:"device_property_count"`
	SupportsEOSBatchInfo  bool        `json:"supports_eos_batch_info"`
	SupportsPartialObject bool        `json:"supports_partial_object"`
	SampleHandle          uint32      `json:"sample_handle,omitempty"`
	SampleError           string      `json:"sample_error,omitempty"`
	EOSBatchProbe         *ProbeCheck `json:"eos_batch_probe,omitempty"`
	PartialProbe          *ProbeCheck `json:"partial_probe,omitempty"`
	PropertyDescProbe     *ProbeCheck `json:"property_desc_probe,omitempty"`
}

func probeCheck(err error) *ProbeCheck {
	check := &ProbeCheck{Attempted: true, OK: err == nil}
	if err != nil {
		check.Error = err.Error()
		var response *ptpip.ResponseError
		if errors.As(err, &response) {
			check.ResponseCode = response.Code
		}
	}
	return check
}

// ProbeCapabilities assumes cli already has an open session; it never opens/closes one or changes camera state.
// Zero options probe advertised properties and batch info; handle reads need a sample handle or AutoPickHandle.
func ProbeCapabilities(ctx context.Context, cli *ptp.Client, opts CapabilitiesOptions) (*Capabilities, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("capability probe: %w", err)
	}
	dev, err := cli.GetDeviceInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetDeviceInfo: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("GetDeviceInfo canceled: %w", err)
	}
	report := &Capabilities{
		Manufacturer: dev.Manufacturer, Model: dev.Model, DeviceVersion: dev.DeviceVersion,
		SerialNumber: dev.SerialNumber, VendorOperations: []uint16{},
		OperationCount: len(dev.OperationsSupported), EventCount: len(dev.EventsSupported),
		DevicePropertyCount: len(dev.DevicePropertiesSupported),
	}
	for _, op := range dev.OperationsSupported {
		if op >= 0x9000 && op <= 0x9fff {
			report.VendorOperations = append(report.VendorOperations, op)
		}
		switch op {
		case OpEOSGetObjectInfoEx:
			report.SupportsEOSBatchInfo = true
		case ptp.OpGetPartialObject:
			report.SupportsPartialObject = true
		}
	}
	advertised := func(op uint16) bool {
		for _, supported := range dev.OperationsSupported {
			if supported == op {
				return true
			}
		}
		return false
	}
	if len(dev.DevicePropertiesSupported) > 0 && advertised(ptp.OpGetDevicePropDesc) {
		_, err := cli.GetDevicePropDesc(ctx, uint32(dev.DevicePropertiesSupported[0]))
		report.PropertyDescProbe = probeCheck(err)
		if ctx.Err() != nil {
			return nil, fmt.Errorf("property probe: %w", ctx.Err())
		}
	}
	if opts.SkipObjectProbes {
		return report, nil
	}
	var storageID uint32
	if report.SupportsEOSBatchInfo || (opts.AutoPickHandle && opts.SampleHandle == 0) {
		ids, storageErr := cli.GetStorageIDs(ctx)
		if storageErr != nil {
			report.SampleError = storageErr.Error()
		} else if len(ids) == 0 {
			report.SampleError = "camera reports no storage IDs"
		} else {
			storageID = ids[0]
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("storage probe: %w", ctx.Err())
		}
	}
	if report.SupportsEOSBatchInfo && storageID != 0 {
		_, err := GetEOSObjectInfoEx(ctx, cli, storageID, eosRootHandle, 64<<10)
		report.EOSBatchProbe = probeCheck(err)
		if ctx.Err() != nil {
			return nil, fmt.Errorf("batch probe: %w", ctx.Err())
		}
	}
	handle := opts.SampleHandle
	if handle == 0 && opts.AutoPickHandle && storageID != 0 && advertised(ptp.OpGetObjectHandles) {
		var handles []uint32
		handles, err = cli.GetObjectHandles(ctx, storageID, 0, 0)
		if err == nil {
			for _, candidate := range handles {
				var info *ptp.ObjectInfo
				info, err = cli.GetObjectInfo(ctx, candidate)
				if err != nil {
					break
				}
				if !info.IsFolder() {
					handle = candidate
					break
				}
			}
		}
		if err != nil {
			report.SampleError = err.Error()
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("sample probe: %w", ctx.Err())
		}
	}
	if handle != 0 && report.SupportsPartialObject {
		info, infoErr := cli.GetObjectInfo(ctx, handle)
		if infoErr != nil {
			report.SampleError = infoErr.Error()
		} else if info.IsFolder() {
			report.SampleError = "sample handle is a folder"
		} else {
			report.SampleHandle = handle
			size := uint32(min(info.Size, 64<<10))
			if size > 0 {
				_, err := cli.GetPartialObject(ctx, handle, 0, size, io.Discard)
				report.PartialProbe = probeCheck(err)
			}
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("partial probe: %w", ctx.Err())
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("capability probe: %w", err)
	}
	return report, nil
}
