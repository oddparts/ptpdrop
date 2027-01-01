package canon_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"testing"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func geTestRecord(typ uint32, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.LittleEndian.PutUint32(out, uint32(len(out)))
	binary.LittleEndian.PutUint32(out[4:], typ)
	copy(out[8:], payload)
	return out
}

func geTestWord(word uint32) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out, word)
	return out
}

func geTestBatch(records ...[]byte) []byte {
	var out []byte
	for _, record := range records {
		out = append(out, record...)
	}
	return append(out, geTestRecord(0, nil)...)
}

type geTestTransport struct {
	mu     sync.Mutex
	calls  int
	op     uint16
	params []uint32
	out    []byte
	exec   func(context.Context, int, io.Writer) error
}

func (f *geTestTransport) Exec(ctx context.Context, op uint16, params []uint32, out []byte, dst io.Writer) ([]uint32, error) {
	f.mu.Lock()
	f.calls++
	call := f.calls
	f.op = op
	f.params = append([]uint32(nil), params...)
	f.out = append([]byte(nil), out...)
	f.mu.Unlock()
	if f.exec != nil {
		return nil, f.exec(ctx, call, dst)
	}
	return nil, nil
}

func TestParseEOSEvents(t *testing.T) {
	object := geTestRecord(canon.EOSEventObjectAddedEx, append(geTestWord(0x34), []byte("a.jpg\x00")...))
	prop := geTestRecord(canon.EOSEventPropValueChanged, append(geTestWord(0xd101), geTestWord(7)...))
	unknown := geTestRecord(0xC1FE, []byte{1, 2, 3})
	batch := geTestBatch(object, prop, unknown)
	records, err := canon.ParseEOSEvents(batch)
	if err != nil || len(records) != 3 {
		t.Fatalf("parse records: %v, %v", records, err)
	}
	for i, expected := range [][]byte{object, prop, unknown} {
		wire, marshalErr := records[i].MarshalBinary()
		if marshalErr != nil || !bytes.Equal(wire, expected) {
			t.Fatalf("record %d: wire %x, error %v", i, wire, marshalErr)
		}
		if records[i].Size != uint32(len(expected)) || !bytes.Equal(records[i].Payload, expected[8:]) {
			t.Fatalf("record %d: unexpected fields %+v", i, records[i])
		}
	}
	for _, idle := range [][]byte{nil, geTestBatch(), append(geTestBatch(), 0, 0, 0, 0)} {
		got, parseErr := canon.ParseEOSEvents(idle)
		if parseErr != nil || len(got) != 0 {
			t.Fatalf("idle %x: %v, %v", idle, got, parseErr)
		}
	}
	batch[8] = 0xff
	if records[0].Payload[0] == 0xff {
		t.Fatal("record payload aliases input")
	}
}

func TestParseEOSEventsInvalid(t *testing.T) {
	batch := geTestBatch(geTestRecord(canon.EOSEventInfoCheckComplete, geTestWord(1)))
	for i := 1; i < len(batch); i++ {
		if _, err := canon.ParseEOSEvents(batch[:i]); err == nil {
			t.Errorf("truncation at %d accepted", i)
		}
	}
	invalid := [][]byte{
		geTestWord(0), geTestRecord(0, geTestWord(1)), append(geTestBatch(), 1),
		append(geTestBatch(), 0, 0, 0, 1), append(geTestBatch(), geTestBatch()...),
	}
	for _, size := range []uint32{0, 1, 0xffffffff} {
		header := make([]byte, 8)
		binary.LittleEndian.PutUint32(header, size)
		binary.LittleEndian.PutUint32(header[4:], canon.EOSEventObjectAddedEx)
		invalid = append(invalid, header)
	}
	for _, input := range invalid {
		if _, err := canon.ParseEOSEvents(input); err == nil {
			t.Errorf("malformed %x accepted", input)
		}
	}
	if _, err := (canon.EOSEventRecord{Type: 3, Size: 9}).MarshalBinary(); err == nil {
		t.Fatal("accepted inconsistent record size")
	}
}

func FuzzParseEOSEvents(f *testing.F) {
	f.Add(geTestBatch(geTestRecord(canon.EOSEventObjectAddedEx, geTestWord(3))))
	f.Add(geTestBatch())
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 1, 2, 3, 4})
	f.Fuzz(func(t *testing.T, data []byte) {
		records, err := canon.ParseEOSEvents(data)
		if err != nil {
			return
		}
		var reencoded []byte
		for _, record := range records {
			wire, marshalErr := record.MarshalBinary()
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			reencoded = append(reencoded, wire...)
		}
		reencoded = append(reencoded, geTestRecord(0, nil)...)
		again, parseErr := canon.ParseEOSEvents(reencoded)
		if parseErr != nil || len(records) != len(again) {
			t.Fatalf("round trip: %v %v", again, parseErr)
		}
		for i, record := range records {
			if record.Type != again[i].Type || record.Size != again[i].Size || !bytes.Equal(record.Payload, again[i].Payload) {
				t.Fatalf("round trip record %d: %+v vs %+v", i, record, again[i])
			}
		}
	})
}

func TestEOSGetEvent(t *testing.T) {
	batch := geTestBatch(geTestRecord(canon.EOSEventObjectAddedEx, geTestWord(41)))
	fake := &geTestTransport{exec: func(_ context.Context, _ int, dst io.Writer) error {
		_, err := dst.Write(batch)
		return err
	}}
	eos := canon.NewSession(ptp.NewClient(fake), canon.ProfileUSB).EOS()
	records, err := eos.GetEvent(context.Background())
	if err != nil || len(records) != 1 || !bytes.Equal(records[0].Payload, geTestWord(41)) {
		t.Fatalf("GetEvent: %v, %v", records, err)
	}
	fake.mu.Lock()
	if fake.calls != 1 || fake.op != canon.OpGetEvent || len(fake.params) != 0 || len(fake.out) != 0 {
		t.Errorf("unexpected command: calls=%d op=%x params=%v out=%v", fake.calls, fake.op, fake.params, fake.out)
	}
	fake.mu.Unlock()
	fake.exec = func(context.Context, int, io.Writer) error { return &ptpip.ResponseError{Code: 0x200F} }
	_, err = eos.GetEvent(context.Background())
	if !ptpip.IsResponseCode(err, 0x200F) {
		t.Fatalf("lost response code: %v", err)
	}
	var response *ptpip.ResponseError
	if !errors.As(err, &response) {
		t.Fatalf("lost response error type: %v", err)
	}
}
