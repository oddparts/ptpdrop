// Package mtp implements MTP object-property and reference operations (0x98xx)
// and standard object-property codes (0xDCxx) over a PTP client.
// Get methods are read-only; Set methods change responder state.
// GetObjectPropList has a typed codec; SetObjPropList, SendObjectPropList,
// and interdependent-description operations remain available through Execute.
package mtp
