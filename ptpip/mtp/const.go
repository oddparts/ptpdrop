package mtp

import "oddparts.dev/ptpdrop/ptpip"

// MTP object-property and reference operation codes.
const (
	OpGetObjectPropsSupported uint16 = 0x9801
	OpGetObjectPropDesc       uint16 = 0x9802
	OpGetObjectPropValue      uint16 = 0x9803
	OpSetObjectPropValue      uint16 = 0x9804
	OpGetObjPropList          uint16 = 0x9805
	OpSetObjPropList          uint16 = 0x9806
	OpSendObjectPropList      uint16 = 0x9808
	OpGetObjectReferences     uint16 = 0x9810
	OpSetObjectReferences     uint16 = 0x9811
)

// MTP response codes (0xA805 is unassigned).
const (
	RespUndefined                       uint16 = 0xA800
	RespInvalidObjectPropCode           uint16 = 0xA801
	RespInvalidObjectPropFormat         uint16 = 0xA802
	RespInvalidObjectPropValue          uint16 = 0xA803
	RespInvalidObjectReference          uint16 = 0xA804
	RespInvalidDataset                  uint16 = 0xA806
	RespSpecificationByGroupUnsupported uint16 = 0xA807
	RespSpecificationByDepthUnsupported uint16 = 0xA808
	RespObjectTooLarge                  uint16 = 0xA809
	RespObjectPropNotSupported          uint16 = 0xA80A
)

// Standard MTP object-property codes.
const (
	PropStorageID          uint16 = 0xDC01
	PropObjectFormat       uint16 = 0xDC02
	PropObjectSize         uint16 = 0xDC04
	PropObjectFileName     uint16 = 0xDC07
	PropObjectCreatedDate  uint16 = 0xDC08
	PropObjectModifiedDate uint16 = 0xDC09
	PropParentObject       uint16 = 0xDC0B
)

// IsResponseCode reports whether err wraps a PTP response with code.
func IsResponseCode(err error, code uint16) bool { return ptpip.IsResponseCode(err, code) }
