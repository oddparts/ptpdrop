package ptp_test

import (
	"context"
	"io"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestCaptureOnceCorrelation(t *testing.T) {
	events := make(chan ptp.Event, 8)
	h := ptp.NewEventHubChan(events)
	defer h.Close()
	f := &w3Transport{exec: func(_ context.Context, op uint16, _ []uint32, _ []byte, _ io.Writer) ([]uint32, error) {
		if op != ptp.OpInitiateCapture {
			t.Fatal(op)
		}
		events <- ptp.Event{Code: ptp.EventCaptureComplete, Params: []uint32{999}}
		events <- ptp.Event{Code: ptp.EventObjectAdded, Params: []uint32{42}}
		events <- ptp.Event{Code: ptp.EventCaptureComplete, Params: []uint32{1}}
		return nil, nil
	}}
	result, err := ptp.CaptureOnce(context.Background(), ptp.NewClient(f), ptp.CaptureOptions{Hub: h, Timeout: time.Second, ObjectAddedGrace: time.Millisecond})
	if err != nil || len(result.Handles) != 1 || result.Handles[0] != 42 {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestOpenCaptureTerminateOnce(t *testing.T) {
	events := make(chan ptp.Event, 4)
	hub := ptp.NewEventHubChan(events)
	defer hub.Close()
	terminates := 0
	f := &w3Transport{exec: func(_ context.Context, op uint16, params []uint32, _ []byte, _ io.Writer) ([]uint32, error) {
		switch op {
		case ptp.OpInitiateOpenCapture:
			events <- ptp.Event{Code: ptp.EventObjectAdded, Params: []uint32{19}}
		case ptp.OpTerminateOpenCapture:
			terminates++
			if params[0] != 1 {
				t.Fatal(params)
			}
			return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespCaptureAlreadyTerminated}
		default:
			t.Fatal(op)
		}
		return nil, nil
	}}
	s, err := ptp.NewClient(f).OpenCapture(context.Background(), 0, 0, hub, ptp.WithOpenCaptureSettleTime(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Terminate(context.Background())
	if err != nil || len(first) != 1 || first[0] != 19 {
		t.Fatalf("%v %v", first, err)
	}
	second, err := s.Terminate(context.Background())
	if err != nil || len(second) != 1 || terminates != 1 {
		t.Fatalf("%v %v calls=%d", second, err, terminates)
	}
}
