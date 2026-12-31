package ptp

import (
	"context"
	"sync"
	"sync/atomic"

	"oddparts.dev/ptpdrop/ptpip"
)

// Event is a transport-neutral camera event. Dropped counts events lost before this event at a source boundary.
type Event struct {
	Code          uint16
	TransactionID uint32
	Params        []uint32
	Dropped       uint64
}

// Name returns the standard event name or its hexadecimal code.
func (e Event) Name() string { return EventCodeName(e.Code) }

// EventSource supplies normalized events; reading its channel consumes those events.
type EventSource interface{ Events() <-chan Event }

// ChanSource adapts a normalized event channel to an EventSource.
type ChanSource struct{ Ch <-chan Event }

// Events returns the adapted channel.
func (s ChanSource) Events() <-chan Event { return s.Ch }

// WrapChannel converts a typed source channel, closing the output when input closes.
func WrapChannel[T any](ch <-chan T, convert func(T) Event) <-chan Event {
	out := make(chan Event, 16)
	go func() {
		defer close(out)
		for e := range ch {
			out <- convert(e)
		}
	}()
	return out
}

// WrapPTPIPEvents converts native PTP/IP event envelopes.
func WrapPTPIPEvents(ch <-chan ptpip.Event) <-chan Event {
	return WrapChannel(ch, func(e ptpip.Event) Event {
		return Event{Code: e.Code, TransactionID: e.TransactionID, Params: e.Params}
	})
}

// EventHub broadcasts events without letting slow subscribers stall its source.
type EventHub struct {
	mu     sync.RWMutex
	subs   map[*Subscription]struct{}
	done   chan struct{}
	once   sync.Once
	closed bool
}

// Subscription owns a buffered event channel; Dropped counts its lost broadcasts.
type Subscription struct {
	C       <-chan Event
	ch      chan Event
	hub     *EventHub
	once    sync.Once
	dropped atomic.Uint64
	pending uint64
}

// Dropped returns the number of broadcasts discarded because this subscription was full.
func (s *Subscription) Dropped() uint64 { return s.dropped.Load() }

// Close unsubscribes and closes C; it is safe to call repeatedly.
func (s *Subscription) Close() {
	s.once.Do(func() {
		s.hub.mu.Lock()
		defer s.hub.mu.Unlock()
		if _, ok := s.hub.subs[s]; ok {
			delete(s.hub.subs, s)
			close(s.ch)
		}
	})
}

// NewEventHub starts a pump that owns the source channel until Close or source EOF.
func NewEventHub(src EventSource) *EventHub {
	h := &EventHub{subs: make(map[*Subscription]struct{}), done: make(chan struct{})}
	go func() {
		defer h.Close()
		for {
			select {
			case <-h.done:
				return
			case ev, ok := <-src.Events():
				if !ok {
					return
				}
				h.mu.RLock()
				for s := range h.subs {
					copyEv := ev
					copyEv.Params = append([]uint32(nil), ev.Params...)
					copyEv.Dropped += s.pending
					select {
					case s.ch <- copyEv:
						s.pending = 0
					default:
						s.pending++
						s.dropped.Add(1)
					}
				}
				h.mu.RUnlock()
			}
		}
	}()
	return h
}

// NewEventHubChan adapts a channel to a fan-out hub.
func NewEventHubChan(ch <-chan Event) *EventHub { return NewEventHub(ChanSource{Ch: ch}) }

// Subscribe creates a subscription with at least 16 buffered slots.
func (h *EventHub) Subscribe(buf int) *Subscription {
	s := &Subscription{hub: h, ch: make(chan Event, max(buf, 16))}
	s.C = s.ch
	h.mu.Lock()
	if h.closed {
		close(s.ch)
	} else {
		h.subs[s] = struct{}{}
	}
	h.mu.Unlock()
	return s
}

// Close stops the pump and closes all subscriptions, including when the source stays open.
func (h *EventHub) Close() {
	h.once.Do(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.closed = true
		close(h.done)
		for s := range h.subs {
			delete(h.subs, s)
			close(s.ch)
		}
	})
}

// Watch filters events until ctx ends or the hub closes.
func (h *EventHub) Watch(ctx context.Context, codes ...uint16) <-chan Event {
	out := make(chan Event, 16)
	s := h.Subscribe(16)
	go func() {
		defer close(out)
		defer s.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-s.C:
				if !ok {
					return
				}
				for _, code := range codes {
					if ev.Code == code {
						select {
						case out <- ev:
						case <-ctx.Done():
						}
						break
					}
				}
			}
		}
	}()
	return out
}
