package wire

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

type dripReader struct {
	r io.Reader
	n int
}

func (d *dripReader) Read(p []byte) (int, error) {
	if len(p) > d.n {
		p = p[:d.n]
	}
	return d.r.Read(p)
}

func TestInitCommandRequestGoldenHex(t *testing.T) {
	guid, err := hex.DecodeString("4dc479e1c10e46279ee11b2abce2da29")
	if err != nil {
		t.Fatal(err)
	}
	var g [16]byte
	copy(g[:], guid)
	body, err := EncodeInitCommandRequest(g, "iPhone", ProtocolVersion1_0)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WritePacket(&buf, PktInitCommandRequest, body); err != nil {
		t.Fatal(err)
	}
	wantHex := "2a000000" + "01000000" + "4dc479e1c10e46279ee11b2abce2da29" + "6900500068006f006e0065000000" + "00000100"
	if hex.EncodeToString(buf.Bytes()) != wantHex {
		t.Fatalf("wire bytes mismatch:\n got %s\nwant %s", hex.EncodeToString(buf.Bytes()), wantHex)
	}

	gotType, gotBody, err := ReadPacket(&dripReader{r: bytes.NewReader(buf.Bytes()), n: 2}, 0)
	if err != nil || gotType != PktInitCommandRequest {
		t.Fatalf("ReadPacket via drip reader: type=%d err=%v", gotType, err)
	}
	gotGUID, gotName, gotVer, err := DecodeInitCommandRequest(gotBody)
	if err != nil {
		t.Fatal(err)
	}
	if gotGUID != g || gotName != "iPhone" || gotVer != ProtocolVersion1_0 {
		t.Fatalf("decoded mismatch: guid=%x name=%q ver=%x", gotGUID, gotName, gotVer)
	}
}

func TestInitCommandAckGoldenHex(t *testing.T) {
	want, err := hex.DecodeString("28000000" + "02000000" + "01000000" + "0000000000000000010060128b7cc240" + "3700300044000000" + "00000100")
	if err != nil {
		t.Fatal(err)
	}
	if len(want) != 40 {
		t.Fatalf("golden length %d, want 40", len(want))
	}
	var wantGUID [16]byte
	copy(wantGUID[:], want[12:28])
	body, err := EncodeInitCommandAck(1, wantGUID, "70D", ProtocolVersion1_0)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WritePacket(&buf, PktInitCommandAck, body); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("ack wire mismatch:\n got %x\nwant %x", buf.Bytes(), want)
	}
	sid, rg, name, ver, err := DecodeInitCommandAck(body)
	if err != nil || sid != 1 || rg != wantGUID || name != "70D" || ver != ProtocolVersion1_0 {
		t.Fatalf("decoded ack mismatch sid=%d name=%q ver=%x err=%v", sid, name, ver, err)
	}
}

func TestOpenSessionGoldenHex(t *testing.T) {
	req := EncodeOpRequest(PhaseNoDataOrIn, 0x1002, 0, []uint32{1})
	var buf bytes.Buffer
	if err := WritePacket(&buf, PktOperationRequest, req); err != nil {
		t.Fatal(err)
	}
	wantReq, _ := hex.DecodeString("16000000060000000100000002100000000001000000")
	if !bytes.Equal(buf.Bytes(), wantReq) {
		t.Fatalf("OpenSession request hex:\n got %x\nwant %x", buf.Bytes(), wantReq)
	}

	resp := EncodeOpResponse(0x2001, 0, nil)
	buf.Reset()
	if err := WritePacket(&buf, PktOperationResponse, resp); err != nil {
		t.Fatal(err)
	}
	wantResp, _ := hex.DecodeString("0e00000007000000012000000000")
	if !bytes.Equal(buf.Bytes(), wantResp) {
		t.Fatalf("OpenSession response hex:\n got %x\nwant %x", buf.Bytes(), wantResp)
	}
}

func TestReadPacketRejectsBadLengths(t *testing.T) {
	for _, total := range []uint32{0, 4, 7, MaxPacketSize + 1} {
		var hdr [8]byte
		hdr[0] = byte(total)
		hdr[1] = byte(total >> 8)
		hdr[2] = byte(total >> 16)
		hdr[3] = byte(total >> 24)
		hdr[4] = 6
		_, _, err := ReadPacket(bytes.NewReader(hdr[:]), 0)
		if err == nil {
			t.Fatalf("expected error for length %d", total)
		}
	}
}

func TestEventRoundTripUnaligned(t *testing.T) {
	b := EncodeEvent(0x4002, 0xFFFFFFFF, []uint32{0x10000042})
	code, txID, params, err := DecodeEvent(b)
	if err != nil || code != 0x4002 || txID != 0xFFFFFFFF || len(params) != 1 || params[0] != 0x10000042 {
		t.Fatalf("event round trip failed: code=%x tx=%x params=%v err=%v", code, txID, params, err)
	}
}

func TestFriendlyNameLimits(t *testing.T) {
	var g [16]byte
	if _, err := EncodeInitCommandRequest(g, "bad\x00name", ProtocolVersion1_0); err == nil {
		t.Fatal("expected error for NUL in friendly name")
	}
	long := make([]byte, 40)
	for i := range long {
		long[i] = 'a'
	}
	if _, err := EncodeInitCommandRequest(g, string(long), ProtocolVersion1_0); err == nil {
		t.Fatal("expected error for >39 char friendly name")
	}
}

func FuzzReadPacket(f *testing.F) {
	f.Add([]byte{14, 0, 0, 0, 7, 0, 0, 0, 1, 32, 0, 0, 0, 0})
	f.Add([]byte{8, 0, 0, 0, 4, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		pt, body, err := ReadPacket(bytes.NewReader(data), MaxPacketSize)
		if err != nil {
			return
		}
		var out bytes.Buffer
		if err := WritePacket(&out, pt, body); err != nil {
			t.Fatalf("re-encode failed after valid decode: %v", err)
		}
		pt2, body2, err := ReadPacket(&out, MaxPacketSize)
		if err != nil || pt != pt2 || !bytes.Equal(body, body2) {
			t.Fatalf("round-trip mismatch after re-encode")
		}
		_, _, _, _, _ = DecodeOpRequest(body)
		_, _, _, _ = DecodeOpResponse(body)
		if errors.Is(err, io.EOF) {
			t.Fatal("unreachable")
		}
	})
}
