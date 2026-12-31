package canon

import (
	"context"
	"testing"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestBatchProviderBatchFolder(t *testing.T) {
	payload := packEOSBatch(makeEOSRecord(56, 0x55, 0x00010001, 0x3801, 0, 0, 77, "B.JPG", 1704067200))
	mt := &batchMockTransport{data: payload}
	bp := NewBatchProvider(ptp.NewClient(mt))

	entries, err := bp.BatchFolder(context.Background(), 0x00010001, 0xFFFFFFFF)
	if err != nil {
		t.Fatalf("BatchFolder: %v", err)
	}
	if len(entries) != 1 || entries[0].Handle != 0x55 || entries[0].Info.Filename != "B.JPG" {
		t.Fatalf("entries = %+v", entries)
	}
	if mt.gotOp != OpEOSGetObjectInfoEx || len(mt.gotArgs) != 3 ||
		mt.gotArgs[0] != 0x00010001 || mt.gotArgs[1] != 0xFFFFFFFF || mt.gotArgs[2] != maxBatchBytes {
		t.Fatalf("unexpected 0x9109 call: op=%x args=%v", mt.gotOp, mt.gotArgs)
	}

	mt.err = &ptpip.ResponseError{Op: OpEOSGetObjectInfoEx, Code: ptp.RespGeneralError}
	if _, err := bp.BatchFolder(context.Background(), 0x00010001, 0xFFFFFFFF); !ptpip.IsResponseCode(err, ptp.RespGeneralError) {
		t.Fatalf("error passthrough = %v", err)
	}
}
