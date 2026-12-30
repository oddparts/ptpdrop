package ptpip_test

import (
	"context"
	"testing"
	"time"

	oddparts "oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func TestExportedProtocolConstantsMatchCIPA(t *testing.T) {
	vals := []uint32{
		oddparts.PacketInitCommandRequest,
		oddparts.PacketInitCommandAck,
		oddparts.PacketInitEventRequest,
		oddparts.PacketInitEventAck,
		oddparts.PacketInitFail,
		oddparts.PacketOperationRequest,
		oddparts.PacketOperationResponse,
		oddparts.PacketEvent,
		oddparts.PacketStartData,
		oddparts.PacketData,
		oddparts.PacketCancel,
		oddparts.PacketEndData,
		oddparts.PacketProbeRequest,
		oddparts.PacketProbeResponse,
	}
	for i, v := range vals {
		if int(v) != i+1 {
			t.Fatalf("packet constant %d has value %d", i, v)
		}
	}
	if oddparts.ProtocolVersion1_0 != 0x00010000 {
		t.Fatalf("ProtocolVersion1_0 = %x", oddparts.ProtocolVersion1_0)
	}
	if oddparts.DataPhaseNoDataOrIn != 1 || oddparts.DataPhaseDataOut != 2 || oddparts.DataPhaseUnknown != 3 {
		t.Fatal("DataPhase constants wrong")
	}
	if oddparts.FailRejectedInitiator != 1 || oddparts.FailBusy != 2 || oddparts.FailUnspecified != 3 {
		t.Fatal("FailReason constants wrong")
	}
	if oddparts.DefaultPort != 15740 || oddparts.UnknownDataLength != ^uint64(0) {
		t.Fatal("DefaultPort or UnknownDataLength wrong")
	}
	_ = oddparts.DataPhaseDataOut
	_ = oddparts.FailBusy
}

func TestConnGUIDAndPublicProbeAgainstSimulator(t *testing.T) {
	sim := ptpsim.New(ptpsim.Config{Model: "Canon EOS 6D Mark II", Serial: "API1"})
	addr, err := sim.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sim.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g := oddparts.GUIDFromPairs(0x7766554433221100, 0x0000000000009988)
	conn, err := oddparts.Dial(ctx, addr, oddparts.WithGUID(g), oddparts.WithFriendlyName("oddparts-test"))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if conn.GUID() != g {
		t.Fatalf("GUID() = %s, want %s", conn.GUID(), g)
	}
	if conn.SessionID() == 0 {
		t.Fatal("SessionID() should be non-zero")
	}
	if err := conn.Probe(ctx); err != nil {
		t.Fatalf("Probe: %v", err)
	}
}
