package ptp_test

import (
	"context"
	"io"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type w1pWatchTransporter struct {
	desc []byte
	val  []byte
}

func (f *w1pWatchTransporter) Exec(_ context.Context, op uint16, _ []uint32, _ []byte, dst io.Writer) ([]uint32, error) {
	switch op {
	case ptp.OpGetDevicePropDesc:
		if f.desc == nil {
			return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespDevicePropNotSupported}
		}
		_, _ = dst.Write(f.desc)
		return nil, nil
	case ptp.OpGetDevicePropValue:
		_, _ = dst.Write(f.val)
		return nil, nil
	default:
		return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespOperationNotSupported}
	}
}

func TestWatchPropertyStreamsMatchingChanges(t *testing.T) {
	// UINT16 DevicePropDesc form 0: code 0x5006, dt 0x0006, getset 1, default 100, current 200.
	desc := []byte{0x06, 0x50, 0x04, 0x00, 0x01, 0x64, 0x00, 0xC8, 0x00, 0x00}
	tr := &w1pWatchTransporter{desc: desc}
	cli := ptp.NewClient(tr)
	src := make(chan ptp.Event, 16)
	hub := ptp.NewEventHubChan(src)
	defer hub.Close()
	defer close(src)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates, err := ptp.WatchProperty(ctx, cli, hub, 0x5006, 8)
	if err != nil {
		t.Fatalf("WatchProperty: %v", err)
	}

	select {
	case u := <-updates:
		if u.Err != nil || u.Value.Type != ptp.DataTypeUINT16 {
			t.Fatalf("initial update = %+v", u)
		}
		if got, _ := u.Value.Uint64(); got != 200 {
			t.Fatalf("initial value = %d, want 200", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial update")
	}

	// Unrelated property change must not emit an update.
	src <- ptp.Event{Code: ptp.EventDevicePropChanged, Params: []uint32{0x5001}}
	select {
	case u := <-updates:
		t.Fatalf("unexpected update for unrelated property: %+v", u)
	case <-time.After(80 * time.Millisecond):
	}

	// Matching property change emits refreshed value (update raw current bytes in desc).
	desc[7] = 0x2C
	desc[8] = 0x01 // 300
	src <- ptp.Event{Code: ptp.EventDevicePropChanged, Params: []uint32{0x5006}}
	select {
	case u := <-updates:
		if u.Err != nil {
			t.Fatalf("change update error: %v", u.Err)
		}
		if got, _ := u.Value.Uint64(); got != 300 {
			t.Fatalf("updated value = %d, want 300", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for changed update")
	}

	// Canceling context closes output channel.
	cancel()
	select {
	case _, ok := <-updates:
		if ok {
			t.Fatal("channel still open after context cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("channel not closed after context cancel")
	}
}

func TestWatchPropertyMatchesFullWidthEventParam(t *testing.T) {
	const code uint32 = 0x02000010
	tr := &w1pWatchTransporter{desc: []byte{0x10, 0x00, 0x04, 0x00, 0x01, 0x64, 0x00, 0xC8, 0x00, 0x00}}
	cli := ptp.NewClient(tr)
	src := make(chan ptp.Event, 4)
	hub := ptp.NewEventHubChan(src)
	defer hub.Close()
	defer close(src)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates, err := ptp.WatchProperty(ctx, cli, hub, code, 4)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-updates:
	case <-time.After(2 * time.Second):
		t.Fatal("initial update timed out")
	}
	src <- ptp.Event{Code: ptp.EventDevicePropChanged, Params: []uint32{0x00000010}}
	select {
	case u := <-updates:
		t.Fatalf("truncated code matched event: %+v", u)
	case <-time.After(80 * time.Millisecond):
	}
	tr.desc[7] = 0x2C
	tr.desc[8] = 0x01
	src <- ptp.Event{Code: ptp.EventDevicePropChanged, Params: []uint32{code}}
	select {
	case u := <-updates:
		if u.Err != nil || u.Value.Uint != 300 {
			t.Fatalf("full-width update = %+v", u)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("matching full-width event timed out")
	}
}

func TestWatchPropertyInitialErrorAndHubClose(t *testing.T) {
	cli := ptp.NewClient(&w1pWatchTransporter{})
	hub := ptp.NewEventHubChan(make(chan ptp.Event))
	defer hub.Close()
	if _, err := ptp.WatchProperty(context.Background(), cli, hub, 0x5006, 4); err == nil {
		t.Fatal("expected error for unsupported property")
	}

	desc := []byte{0x06, 0x50, 0x04, 0x00, 0x01, 0x64, 0x00, 0xC8, 0x00, 0x00}
	tr := &w1pWatchTransporter{desc: desc}
	src := make(chan ptp.Event, 4)
	hub2 := ptp.NewEventHubChan(src)
	updates, err := ptp.WatchProperty(context.Background(), ptp.NewClient(tr), hub2, 0x5006, 4)
	if err != nil {
		t.Fatalf("WatchProperty: %v", err)
	}
	close(src) // closing source closes hub subscriptions, closing updates.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-updates:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("channel did not close when hub closed")
		}
	}
}
