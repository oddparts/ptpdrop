package canon

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func makeEOSRecord(size uint32, handle, storage uint32, format, prot uint16, flag byte, sizeBytes uint32, name string, epoch uint32) []byte {
	rec := make([]byte, size)
	binary.LittleEndian.PutUint32(rec[0:4], size)
	binary.LittleEndian.PutUint32(rec[4:8], handle)
	binary.LittleEndian.PutUint32(rec[8:12], storage)
	binary.LittleEndian.PutUint16(rec[12:14], format)
	binary.LittleEndian.PutUint16(rec[14:16], prot)
	rec[20] = flag
	binary.LittleEndian.PutUint32(rec[24:28], sizeBytes)
	// Poison unused +28/+32 fields so tests catch treating them as Parent.
	binary.LittleEndian.PutUint32(rec[28:32], 0xDEADBEEF)
	binary.LittleEndian.PutUint32(rec[32:36], 0xCAFEBABE)
	copy(rec[36:52], name)
	binary.LittleEndian.PutUint32(rec[52:56], epoch)
	return rec
}

func packEOSBatch(recs ...[]byte) []byte {
	out := make([]byte, 4, 4+56*len(recs))
	binary.LittleEndian.PutUint32(out[0:4], uint32(len(recs)))
	for _, r := range recs {
		out = append(out, r...)
	}
	return out
}

func TestParseEOSGetObjectInfoExMultiStrideAndProtection(t *testing.T) {
	const epoch uint32 = 1704067200
	r1 := makeEOSRecord(56, 0x101, 0x00010001, 0x3001, 0, 0, 0, "DCIM   ", epoch)
	// Non-NUL 16-byte field with trailing spaces and non-ASCII byte must trim cleanly.
	copy(r1[36:52], []byte{'D', 'C', 'I', 'M', 0xFF, 0, 'X', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' '})
	r2 := makeEOSRecord(64, 0x102, 0x00010001, 0x3801, 0, 1, 123456, "IMG_0001.JPG  ", epoch+60)
	r3 := makeEOSRecord(56, 0x103, 0x00010001, 0xB103, 2, 1, 42, "RAW+16CHARSNAME!", epoch+120)

	entries, err := ParseEOSGetObjectInfoEx(packEOSBatch(r1, r2, r3))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3", len(entries))
	}
	if entries[0].Name != "DCIM\xff" {
		t.Fatalf("entry 0 name = %q", entries[0].Name)
	}
	if entries[1].Name != "IMG_0001.JPG" || entries[1].ProtectionStatus != 1 || entries[1].Size != 123456 {
		t.Fatalf("entry 1 = %+v", entries[1])
	}
	if entries[2].ProtectionStatus != 2 || entries[2].Name != "RAW+16CHARSNAME!" {
		t.Fatalf("entry 2 = %+v", entries[2])
	}

	full16 := makeEOSRecord(56, 0x104, 0x00010001, 0x3801, 0, 0, 1, "ABCDEFGHIJKLMNOP", epoch)
	got, err := ParseEOSGetObjectInfoEx(packEOSBatch(full16))
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Name != "ABCDEFGHIJKLMNOP" || got[0].ProtectionStatus != 0 {
		t.Fatalf("16-char name entry = %+v", got[0])
	}
}

func TestParseEOSGetObjectInfoExZeroProtection(t *testing.T) {
	rec := makeEOSRecord(56, 1, 0x00010001, 0x3801, 0, 0, 10, "A.JPG", 1704067200)
	entries, err := ParseEOSGetObjectInfoEx(packEOSBatch(rec))
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].ProtectionStatus != 0 {
		t.Fatalf("protection = %d, want 0", entries[0].ProtectionStatus)
	}
}

func TestEOSDirEntryToObjectInfo(t *testing.T) {
	const epoch uint32 = 1704067200
	file := EOSDirEntryToObjectInfo(EOSDirEntry{
		Handle: 7, StorageID: 0x00010001, Format: 0x3801, ProtectionStatus: 1, Size: 99, Name: "A.JPG", Epoch: epoch,
	}, 0xFFFFFFFF, time.Local)
	if file.Parent != 0 || file.AssociationType != 0 || file.Size != 99 || file.ProtectionStatus != 1 {
		t.Fatalf("file mapping = %+v", file)
	}
	ct, err := file.CaptureTime(time.Local)
	if err != nil {
		t.Fatal(err)
	}
	if ct.Unix() != int64(epoch) {
		t.Fatalf("CaptureTime unix = %d, want %d", ct.Unix(), epoch)
	}
	folder := EOSDirEntryToObjectInfo(EOSDirEntry{
		StorageID: 0x00010001, Format: 0x3001, Name: "DCIM", Epoch: epoch,
	}, 0x1234, nil)
	if folder.Parent != 0x1234 || folder.AssociationType != 1 || !folder.IsFolder() {
		t.Fatalf("folder mapping = %+v", folder)
	}
}

func TestParseEOSGetObjectInfoExMalformed(t *testing.T) {
	valid := packEOSBatch(makeEOSRecord(56, 1, 1, 0x3801, 0, 0, 1, "A", 1704067200))
	shortRec := make([]byte, 4+55)
	binary.LittleEndian.PutUint32(shortRec[0:4], 1)
	binary.LittleEndian.PutUint32(shortRec[4:8], 55)
	overrunRec := make([]byte, 4+56)
	binary.LittleEndian.PutUint32(overrunRec[0:4], 1)
	binary.LittleEndian.PutUint32(overrunRec[4:8], 57)
	hugeCount := make([]byte, 4)
	binary.LittleEndian.PutUint32(hugeCount[0:4], 0xFFFFFFFF)
	countOneNoBody := make([]byte, 4)
	binary.LittleEndian.PutUint32(countOneNoBody[0:4], 1)
	zeroCountExtra := make([]byte, 8)

	cases := map[string][]byte{
		"nil":               nil,
		"short":             {1, 0, 0},
		"huge count":        hugeCount,
		"count over max":    append([]byte{2, 0, 0, 0}, make([]byte, 56)...),
		"count one no body": countOneNoBody,
		"entry too small":   shortRec,
		"entry past end":    overrunRec,
		"trailing bytes":    append(append([]byte(nil), valid...), 0),
		"count zero extra":  zeroCountExtra,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseEOSGetObjectInfoEx(data); !errors.Is(err, ErrMalformedEOSBatch) {
				t.Fatalf("err = %v, want ErrMalformedEOSBatch", err)
			}
		})
	}

	empty, err := ParseEOSGetObjectInfoEx([]byte{0, 0, 0, 0})
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty batch = %v, %v", empty, err)
	}
}

type batchMockTransport struct {
	data    []byte
	err     error
	gotOp   uint16
	gotArgs []uint32
	gotOut  []byte
}

func (m *batchMockTransport) Exec(_ context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	m.gotOp = op
	m.gotArgs = append([]uint32(nil), params...)
	m.gotOut = dataOut
	if m.err != nil {
		return nil, m.err
	}
	if len(m.data) > 0 {
		_, _ = dst.Write(m.data)
	}
	return []uint32{0x2001}, nil
}

func TestGetEOSObjectInfoEx(t *testing.T) {
	payload := packEOSBatch(makeEOSRecord(56, 0x55, 0x00010001, 0x3801, 0, 0, 77, "B.JPG", 1704067200))
	mt := &batchMockTransport{data: payload}
	cli := ptp.NewClient(mt)
	entries, err := GetEOSObjectInfoEx(context.Background(), cli, 0x00010001, 0xFFFFFFFF, 0x100000)
	if err != nil {
		t.Fatal(err)
	}
	if mt.gotOp != OpEOSGetObjectInfoEx || len(mt.gotArgs) != 3 ||
		mt.gotArgs[0] != 0x00010001 || mt.gotArgs[1] != 0xFFFFFFFF || mt.gotArgs[2] != 0x100000 || mt.gotOut != nil {
		t.Fatalf("unexpected Execute call: op=0x%x args=%v out=%v", mt.gotOp, mt.gotArgs, mt.gotOut)
	}
	if len(entries) != 1 || entries[0].Handle != 0x55 {
		t.Fatalf("entries = %+v", entries)
	}

	re := &ptpip.ResponseError{Op: OpEOSGetObjectInfoEx, Code: 0x2002}
	mt.err = re
	_, err = GetEOSObjectInfoEx(context.Background(), cli, 0x00010001, 0xFFFFFFFF, 0x100000)
	var gotRE *ptpip.ResponseError
	if !errors.As(err, &gotRE) || gotRE != re || !ptpip.IsResponseCode(err, 0x2002) {
		t.Fatalf("ResponseError passthrough failed: %v", err)
	}

	mt.err = nil
	mt.data = nil
	if _, err := GetEOSObjectInfoEx(context.Background(), cli, 1, 0xFFFFFFFF, 100); !errors.Is(err, ErrMalformedEOSBatch) {
		t.Fatalf("nil payload err = %v", err)
	}
}

func FuzzParseEOSGetObjectInfoEx(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0})
	f.Add(packEOSBatch(makeEOSRecord(56, 1, 0x00010001, 0x3001, 0, 0, 0, "DCIM", 1704067200)))
	f.Add(packEOSBatch(
		makeEOSRecord(56, 1, 1, 0x3801, 0, 1, 10, "A.JPG", 1704067200),
		makeEOSRecord(72, 2, 1, 0x3801, 1, 0, 20, "B.JPG", 1704067200),
	))
	f.Add([]byte{0xFF, 0xFF, 0xFF, 0xFF})
	f.Add([]byte{1, 0, 0, 0, 32, 0, 0, 0})

	f.Fuzz(func(t *testing.T, data []byte) {
		entries, err := ParseEOSGetObjectInfoEx(data)
		if err != nil {
			if !errors.Is(err, ErrMalformedEOSBatch) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		if len(data) < 4 || uint64(len(entries)) != uint64(binary.LittleEndian.Uint32(data[:4])) {
			t.Fatalf("entry count mismatch: got %d data=%x", len(entries), data)
		}
	})
}
