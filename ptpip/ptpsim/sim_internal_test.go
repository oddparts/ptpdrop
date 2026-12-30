package ptpsim

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/internal/wire"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestSendDataFramesSingleEndDataLayout(t *testing.T) {
	payload := make([]byte, 200*1024+17)
	for i := range payload {
		payload[i] = byte((i * 7) % 251)
	}
	var buf bytes.Buffer
	if err := sendDataFrames(&buf, 42, payload); err != nil {
		t.Fatalf("sendDataFrames: %v", err)
	}

	pt, body, err := wire.ReadPacket(&buf, 0)
	if err != nil || pt != wire.PktStartData {
		t.Fatalf("packet 1 type=%d err=%v, want StartData", pt, err)
	}
	txID, total, err := wire.DecodeStartData(body)
	if err != nil || txID != 42 || total != uint64(len(payload)) {
		t.Fatalf("StartData txID=%d total=%d err=%v", txID, total, err)
	}

	pt, body, err = wire.ReadPacket(&buf, 0)
	if err != nil || pt != wire.PktEndData {
		t.Fatalf("packet 2 type=%d err=%v, want EndData", pt, err)
	}
	dtx, got, err := wire.DecodeDataPacket(body)
	if err != nil || dtx != 42 || !bytes.Equal(got, payload) {
		t.Fatalf("EndData txID=%d len=%d mismatch err=%v", dtx, len(got), err)
	}
	if _, _, err := wire.ReadPacket(&buf, 0); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF after EndData, got %v", err)
	}
}

func TestSendDataFramesEmptyPayload(t *testing.T) {
	var buf bytes.Buffer
	if err := respond(&buf, 3, ptp.RespOK, nil, []byte{}); err != nil {
		t.Fatalf("respond empty: %v", err)
	}
	types := []uint32{}
	for buf.Len() > 0 {
		pt, _, err := wire.ReadPacket(&buf, 0)
		if err != nil {
			t.Fatalf("read response frame: %v", err)
		}
		types = append(types, pt)
	}
	want := []uint32{wire.PktStartData, wire.PktEndData, wire.PktOperationResponse}
	if len(types) != len(want) {
		t.Fatalf("frame types %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("frame types %v, want %v", types, want)
		}
	}
}

func TestObjectFormatCodesAndHandleFilters(t *testing.T) {
	s := New(Config{})
	defer func() { _ = s.Close() }()
	mt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	s.AddFile("DCIM/100CANON/IMG_0001.JPG", []byte("jpg"), mt)
	s.AddFile("DCIM/100CANON/IMG_0002.CR2", []byte("cr2"), mt)
	s.AddFile("DCIM/100CANON/MVI_0003.MP4", []byte("mp4"), mt)
	s.AddFile("TOP.JPG", []byte("top"), mt)

	s.mu.RLock()
	defer s.mu.RUnlock()

	for name, wantFmt := range map[string]uint16{
		"IMG_0001.JPG": 0x3801,
		"IMG_0002.CR2": 0xB103,
		"MVI_0003.MP4": 0x300B,
	} {
		var found *node
		for _, n := range s.nodes {
			if n.name == name {
				found = n
			}
		}
		if found == nil {
			t.Fatalf("node %s missing", name)
		}
		if got := s.objectFormatLocked(found); got != wantFmt {
			t.Fatalf("%s format = 0x%04x, want 0x%04x", name, got, wantFmt)
		}
		if info := s.objectInfoLocked(found); info.Format != wantFmt {
			t.Fatalf("ObjectInfo format = 0x%04x, want 0x%04x", info.Format, wantFmt)
		}
	}

	all := s.handlesLocked(0x00010001, 0, 0)
	if len(all) != len(s.nodes) {
		t.Fatalf("parent=0 returned %d handles, want all %d", len(all), len(s.nodes))
	}

	rootHandles := s.handlesLocked(0x00010001, 0, 0xFFFFFFFF)
	if len(rootHandles) != 2 {
		t.Fatalf("parent=0xFFFFFFFF returned %d handles, want 2 root entries", len(rootHandles))
	}
	for _, h := range rootHandles {
		if n := s.byHandle[h]; n.parentH != 0 {
			t.Fatalf("root query returned non-root handle %d (parent=%d)", h, n.parentH)
		}
	}

	folders := s.handlesLocked(0x00010001, uint32(ptp.FormatAssociation), 0)
	if len(folders) != 2 {
		t.Fatalf("format=0x3001 returned %d folder handles, want 2", len(folders))
	}

	jpgs := s.handlesLocked(0x00010001, 0x3801, 0)
	if len(jpgs) != 2 {
		t.Fatalf("format=0x3801 returned %d handles, want only the 2 JPG files", len(jpgs))
	}

	images := s.handlesLocked(0x00010001, 0xFFFFFFFF, 0)
	if len(images) != 3 {
		t.Fatalf("format=0xFFFFFFFF returned %d handles, want 3 image files (JPG/CR2)", len(images))
	}
}
