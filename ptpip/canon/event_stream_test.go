package canon_test

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

var _ ptp.EventSource = (*canon.EventStream)(nil)

func geTestWait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream")
	}
}

func TestEventStreamMappedAndRaw(t *testing.T) {
	batch := geTestBatch(
		geTestRecord(canon.EOSEventObjectAddedEx, geTestWord(41)),
		geTestRecord(canon.EOSEventRequestObjectTransfer, geTestWord(42)),
		geTestRecord(canon.EOSEventPropValueChanged, geTestWord(43)),
	)
	fake := &geTestTransport{exec: func(ctx context.Context, call int, dst io.Writer) error {
		if call == 1 {
			_, err := dst.Write(batch)
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	stream := canon.NewSession(ptp.NewClient(fake), canon.ProfileUSB).EOS().EventStream(canon.WithEventPollInterval(time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream.Start(ctx)
	defer stream.Close()
	for _, typ := range []uint32{canon.EOSEventObjectAddedEx, canon.EOSEventRequestObjectTransfer, canon.EOSEventPropValueChanged} {
		select {
		case rec := <-stream.Records():
			if rec.Type != typ {
				t.Fatalf("record type %x, want %x", rec.Type, typ)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for record")
		}
	}
	cache := ptp.NewObjectCache()
	cache.Put(41, ptp.ObjectInfo{})
	for i, code := range []uint16{ptp.EventObjectAdded, ptp.EventRequestObjectTransfer} {
		select {
		case ev := <-stream.Events():
			if ev.Code != code || ev.TransactionID != 0 || ev.Dropped != 0 || len(ev.Params) != 1 || ev.Params[0] != uint32(41+i) {
				t.Fatalf("mapped event: %+v", ev)
			}
			cache.ApplyEvent(ev)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for event")
		}
	}
	if _, ok := cache.Get(41); !ok || cache.Generation() != 1 {
		t.Fatal("added event should change handle enumeration without evicting cached entries")
	}
	if _, ok := canon.MapEOSEvent(canon.EOSEventRecord{Type: canon.EOSEventPropValueChanged, Payload: geTestWord(43)}); ok {
		t.Fatal("EOS property value unexpectedly mapped")
	}
	if _, ok := canon.MapEOSEvent(canon.EOSEventRecord{Type: canon.EOSEventObjectAddedEx}); ok {
		t.Fatal("object without handle unexpectedly mapped")
	}
	cancel()
	geTestWait(t, stream.Done())
}

func TestEventStreamDrops(t *testing.T) {
	var records [][]byte
	for i := uint32(0); i < 20; i++ {
		records = append(records, geTestRecord(canon.EOSEventObjectAddedEx, geTestWord(i+1)))
	}
	firstDone := make(chan struct{})
	secondDone := make(chan struct{})
	var secondOnce sync.Once
	release := make(chan struct{})
	fake := &geTestTransport{exec: func(ctx context.Context, call int, dst io.Writer) error {
		switch call {
		case 1:
			_, err := dst.Write(geTestBatch(records...))
			return err
		case 2:
			close(firstDone)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err := dst.Write(geTestBatch(geTestRecord(canon.EOSEventObjectAddedEx, geTestWord(99))))
			return err
		default:
			secondOnce.Do(func() { close(secondDone) })
			<-ctx.Done()
			return ctx.Err()
		}
	}}
	stream := canon.NewEventStream(ptp.NewClient(fake), canon.WithEventBufferSize(1), canon.WithEventPollInterval(time.Millisecond))
	stream.Start(context.Background())
	geTestWait(t, firstDone)
	if stream.DroppedEvents() != 16 || stream.DroppedRecords() != 16 {
		t.Fatalf("drop counts: events=%d records=%d", stream.DroppedEvents(), stream.DroppedRecords())
	}
	for range 4 {
		select {
		case <-stream.Events():
		case <-time.After(2 * time.Second):
			t.Fatal("timed out draining events")
		}
	}
	close(release)
	geTestWait(t, secondDone)
	select {
	case ev := <-stream.Events():
		if ev.Dropped != 16 || len(ev.Params) != 1 || ev.Params[0] != 99 {
			t.Fatalf("pending event loss missing: %+v", ev)
		}
		cache := ptp.NewObjectCache()
		cache.Put(1, ptp.ObjectInfo{})
		cache.ApplyEvent(ev)
		if cache.Len() != 0 {
			t.Fatal("dropped event did not invalidate cache")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for post-drop event")
	}
	stream.Close()
	geTestWait(t, stream.Done())
}

func TestEventStreamLifecycle(t *testing.T) {
	fake := &geTestTransport{exec: func(ctx context.Context, _ int, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	before := canon.NewEventStream(ptp.NewClient(fake))
	before.Close()
	before.Start(context.Background())
	before.Close()
	geTestWait(t, before.Done())
	if _, ok := <-before.Records(); ok {
		t.Fatal("record channel open after Close")
	}
	if _, ok := <-before.Events(); ok {
		t.Fatal("event channel open after Close")
	}
	stream := canon.NewEventStream(ptp.NewClient(fake))
	ctx, cancel := context.WithCancel(context.Background())
	stream.Start(ctx)
	stream.Start(context.Background())
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() { defer wg.Done(); stream.Close() }()
	}
	ended := make(chan struct{})
	go func() { wg.Wait(); close(ended) }()
	geTestWait(t, ended)
	geTestWait(t, stream.Done())
	cancel()
	stream.Close()
	if _, ok := <-stream.Records(); ok {
		t.Fatal("record channel open after shutdown")
	}
	cancelled := canon.NewEventStream(ptp.NewClient(fake))
	stopCtx, stop := context.WithCancel(context.Background())
	cancelled.Start(stopCtx)
	stop()
	geTestWait(t, cancelled.Done())
}
