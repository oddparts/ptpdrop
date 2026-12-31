package ptp

import "fmt"

// Standard PIMA event codes (ISO 15740 Table 22).
const (
	EventUndefined             uint16 = 0x4000
	EventCancelTransaction     uint16 = 0x4001
	EventObjectAdded           uint16 = 0x4002
	EventObjectRemoved         uint16 = 0x4003
	EventStoreAdded            uint16 = 0x4004
	EventStoreRemoved          uint16 = 0x4005
	EventDevicePropChanged     uint16 = 0x4006
	EventObjectInfoChanged     uint16 = 0x4007
	EventDeviceInfoChanged     uint16 = 0x4008
	EventRequestObjectTransfer uint16 = 0x4009
	EventStoreFull             uint16 = 0x400A
	EventDeviceReset           uint16 = 0x400B
	EventStorageInfoChanged    uint16 = 0x400C
	EventCaptureComplete       uint16 = 0x400D
	EventUnreportedStatus      uint16 = 0x400E
)

// EventCodeName names standard events and renders unknown codes as hexadecimal.
func EventCodeName(code uint16) string {
	names := [...]string{
		"Undefined",
		"CancelTransaction",
		"ObjectAdded",
		"ObjectRemoved",
		"StoreAdded",
		"StoreRemoved",
		"DevicePropChanged",
		"ObjectInfoChanged",
		"DeviceInfoChanged",
		"RequestObjectTransfer",
		"StoreFull",
		"DeviceReset",
		"StorageInfoChanged",
		"CaptureComplete",
		"UnreportedStatus",
	}
	if code >= EventUndefined && int(code-EventUndefined) < len(names) {
		return names[code-EventUndefined]
	}
	return fmt.Sprintf("0x%04X", code)
}
