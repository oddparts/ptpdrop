package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

func fuzzU32ParamsFromBytes(b []byte) []uint32 {
	n := len(b) / 4
	out := make([]uint32, n)
	for i := 0; i < n; i++ {
		out[i] = binary.LittleEndian.Uint32(b[i*4 : (i+1)*4])
	}
	return out
}

func fuzzAssertU32ParamsEqual(t *testing.T, got, want []uint32) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("param count = %d, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("param[%d] = %#x, want %#x", i, got[i], want[i])
		}
	}
}

// FuzzOpRequestRoundTrip exercises EncodeOpRequest/DecodeOpRequest with arbitrary txID, opcode,
// phase and parameter byte patterns (0..many params; CIPA DC-X005 Clause 2.3.6 caps standard
// operations at 5 parameters). Bodies with non-multiple-of-4 parameter bytes must return a clean
// ErrInvalidPacket error and never panic.
func FuzzOpRequestRoundTrip(f *testing.F) {
	f.Add(PhaseNoDataOrIn, uint16(0x1002), uint32(1), []byte{})
	f.Add(PhaseDataOut, uint16(0x100D), uint32(0xFFFFFFFF), []byte{1, 0, 0, 0, 2, 0, 0, 0, 3, 0, 0, 0})
	f.Add(uint32(3), uint16(0x9001), uint32(0), bytes.Repeat([]byte{0xAB}, 4*7)) // >5 params
	f.Add(uint32(0), uint16(0), uint32(0x80000000), []byte{0xFF})

	f.Fuzz(func(t *testing.T, phase uint32, op uint16, txID uint32, rawParams []byte) {
		params := fuzzU32ParamsFromBytes(rawParams)
		enc := EncodeOpRequest(phase, op, txID, params)
		if len(enc) != 10+4*len(params) {
			t.Fatalf("encoded length = %d, want %d", len(enc), 10+4*len(params))
		}
		dPhase, dOp, dTx, dParams, err := DecodeOpRequest(enc)
		if err != nil {
			t.Fatalf("DecodeOpRequest failed on encoded body: %v", err)
		}
		if dPhase != phase || dOp != op || dTx != txID {
			t.Fatalf("header mismatch: got (%d, %#x, %d), want (%d, %#x, %d)", dPhase, dOp, dTx, phase, op, txID)
		}
		fuzzAssertU32ParamsEqual(t, dParams, params)
		if !bytes.Equal(EncodeOpRequest(dPhase, dOp, dTx, dParams), enc) {
			t.Fatal("re-encoded OperationRequest bytes differ")
		}

		// Arbitrary raw bodies of valid aligned length (including >5 params if ever rejected by a
		// stricter validator, and malformed bodies otherwise) must never panic.
		rawBody := make([]byte, 10+len(rawParams))
		binary.LittleEndian.PutUint32(rawBody[0:4], phase)
		binary.LittleEndian.PutUint16(rawBody[4:6], op)
		binary.LittleEndian.PutUint32(rawBody[6:10], txID)
		copy(rawBody[10:], rawParams)
		_, _, _, bParams, derr := DecodeOpRequest(rawBody)
		if derr != nil {
			if !errors.Is(derr, ErrInvalidPacket) {
				t.Fatalf("DecodeOpRequest non-ErrInvalidPacket error: %v", derr)
			}
			return
		}
		if len(rawBody)%4 != 2 { // 10+4n is congruent to 2 mod 4
			t.Fatalf("DecodeOpRequest accepted misaligned length %d", len(rawBody))
		}
		if len(params) <= 5 {
			fuzzAssertU32ParamsEqual(t, bParams, params)
		}
	})
}

// FuzzOpResponseRoundTrip exercises EncodeOpResponse/DecodeOpResponse round-trips and rejects
// misaligned/truncated response bodies cleanly. Standard PTP responses carry 0..3 params (CIPA
// Clause 2.3.7); larger counts are checked for exact codec round-trip or clean rejection.
func FuzzOpResponseRoundTrip(f *testing.F) {
	f.Add(uint16(0x2001), uint32(1), []byte{9, 0, 0, 0, 8, 0, 0, 0, 7, 0, 0, 0})
	f.Add(uint16(0x2009), uint32(0xFFFFFFFF), []byte{})
	f.Add(uint16(0x2019), uint32(0), bytes.Repeat([]byte{0x11}, 4*6)) // >5 params

	f.Fuzz(func(t *testing.T, code uint16, txID uint32, rawParams []byte) {
		params := fuzzU32ParamsFromBytes(rawParams)
		enc := EncodeOpResponse(code, txID, params)
		dCode, dTx, dParams, err := DecodeOpResponse(enc)
		if err != nil {
			t.Fatalf("DecodeOpResponse failed on encoded body: %v", err)
		}
		if dCode != code || dTx != txID {
			t.Fatalf("header mismatch: got (%#x, %d), want (%#x, %d)", dCode, dTx, code, txID)
		}
		fuzzAssertU32ParamsEqual(t, dParams, params)
		if !bytes.Equal(EncodeOpResponse(dCode, dTx, dParams), enc) {
			t.Fatal("re-encoded OperationResponse bytes differ")
		}

		// Misaligned or truncated encodings must always fail cleanly with ErrInvalidPacket.
		if len(enc) > 0 {
			if _, _, _, err := DecodeOpResponse(enc[:len(enc)-1]); !errors.Is(err, ErrInvalidPacket) {
				t.Fatalf("truncated OperationResponse accepted or wrong error: %v", err)
			}
		}
		for n := 0; n < 6 && n <= len(enc); n++ {
			if _, _, _, err := DecodeOpResponse(enc[:n]); !errors.Is(err, ErrInvalidPacket) {
				t.Fatalf("short OperationResponse length %d accepted or wrong error: %v", n, err)
			}
		}
	})
}

// FuzzDataPacketRoundTrip exercises EncodeDataPacket/DecodeDataPacket with arbitrary txIDs and
// payloads (empty, odd sizes, binary garbage) and checks short/malformed bodies never panic.
func FuzzDataPacketRoundTrip(f *testing.F) {
	f.Add(uint32(1), []byte(nil))
	f.Add(uint32(0xFFFFFFFF), []byte{0x00, 0xFF, 0x7F, 0x80, 0xAB})
	f.Add(uint32(42), bytes.Repeat([]byte{0x55}, 1024))

	f.Fuzz(func(t *testing.T, txID uint32, payload []byte) {
		enc := EncodeDataPacket(txID, payload)
		dTx, dPayload, err := DecodeDataPacket(enc)
		if err != nil {
			t.Fatalf("DecodeDataPacket failed on encoded packet: %v", err)
		}
		if dTx != txID || !bytes.Equal(dPayload, payload) {
			t.Fatalf("DataPacket round-trip mismatch: tx %d/%d payload %d/%d bytes", dTx, txID, len(dPayload), len(payload))
		}
		if !bytes.Equal(EncodeDataPacket(dTx, dPayload), enc) {
			t.Fatal("re-encoded DataPacket bytes differ")
		}

		for n := 0; n < 4 && n <= len(enc); n++ {
			if _, _, err := DecodeDataPacket(enc[:n]); !errors.Is(err, ErrInvalidPacket) {
				t.Fatalf("DecodeDataPacket(%d bytes) err = %v, want ErrInvalidPacket", n, err)
			}
		}
		// Arbitrary raw bytes: any error must be ErrInvalidPacket, and any success must round-trip.
		rtx, rpl, rerr := DecodeDataPacket(payload)
		if rerr != nil {
			if !errors.Is(rerr, ErrInvalidPacket) {
				t.Fatalf("DecodeDataPacket arbitrary bytes error = %v", rerr)
			}
			return
		}
		if !bytes.Equal(EncodeDataPacket(rtx, rpl), payload) {
			t.Fatal("arbitrary DataPacket re-encode mismatch")
		}
	})
}

// FuzzStartDataRoundTrip exercises EncodeStartData/DecodeStartData with arbitrary 64-bit lengths
// including CIPA Clause 2.3.9 unknown length 0xFFFFFFFFFFFFFFFF and non-canonical high bits.
func FuzzStartDataRoundTrip(f *testing.F) {
	f.Add(uint32(1), uint64(0))
	f.Add(uint32(2), ^uint64(0)) // 0xFFFFFFFFFFFFFFFF unknown total length (CIPA 2.3.9)
	f.Add(uint32(3), uint64(0x8000000000000000))
	f.Add(uint32(0xFFFFFFFF), uint64(1<<32+12345))

	f.Fuzz(func(t *testing.T, txID uint32, total uint64) {
		enc := EncodeStartData(txID, total)
		dTx, dTotal, err := DecodeStartData(enc)
		if err != nil {
			t.Fatalf("DecodeStartData failed on encoded body: %v", err)
		}
		if dTx != txID || dTotal != total {
			t.Fatalf("StartData mismatch: got (%d, %d), want (%d, %d)", dTx, dTotal, txID, total)
		}
		if !bytes.Equal(EncodeStartData(dTx, dTotal), enc) {
			t.Fatal("re-encoded StartData bytes differ")
		}

		// Fixed small buffer checks all non-12 lengths fail with ErrInvalidPacket without panicking.
		probe := make([]byte, 14)
		for i := range probe {
			probe[i] = byte(total >> (i % 8 * 8))
		}
		for n := 0; n <= len(probe); n++ {
			_, _, derr := DecodeStartData(probe[:n])
			if n == 12 {
				if derr != nil {
					t.Fatalf("12-byte StartData rejected: %v", derr)
				}
			} else if !errors.Is(derr, ErrInvalidPacket) {
				t.Fatalf("StartData length %d err = %v, want ErrInvalidPacket", n, derr)
			}
		}
	})
}
