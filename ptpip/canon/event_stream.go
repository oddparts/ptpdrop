package canon

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// EventStreamOption configures an EOS event poller before Start.
type EventStreamOption func(*eventStreamOptions)

type eventStreamOptions struct {
	interval time.Duration
	buffer   int
}

// WithEventPollInterval sets the delay between polls, clamped to at least 10ms.
func WithEventPollInterval(d time.Duration) EventStreamOption {
	return func(o *eventStreamOptions) { o.interval = max(d, 10*time.Millisecond) }
}

// WithEventBufferSize sets each output buffer capacity, clamped to at least four.
func WithEventBufferSize(n int) EventStreamOption {
	return func(o *eventStreamOptions) { o.buffer = max(n, 4) }
}

// EventStream polls GetEvent only; it never enables remote or event mode for callers.
// The pump owns output closure; failed polls or malformed data end the stream.
type EventStream struct {
	cli            *ptp.Client
	options        eventStreamOptions
	records        chan EOSEventRecord
	events         chan ptp.Event
	done           chan struct{}
	mu             sync.Mutex
	started        bool
	closed         bool
	cancel         context.CancelFunc
	droppedRecords atomic.Uint64
	droppedEvents  atomic.Uint64
}

var _ ptp.EventSource = (*EventStream)(nil)

// NewEventStream constructs an idle poller; Start begins camera I/O.
func NewEventStream(c *ptp.Client, opts ...EventStreamOption) *EventStream {
	config := eventStreamOptions{interval: 200 * time.Millisecond, buffer: 64}
	for _, opt := range opts {
		opt(&config)
	}
	return &EventStream{
		cli: c, options: config, records: make(chan EOSEventRecord, config.buffer),
		events: make(chan ptp.Event, config.buffer), done: make(chan struct{}),
	}
}

// EventStream constructs a poller on this EOS handle without starting it.
func (e *EOS) EventStream(opts ...EventStreamOption) *EventStream {
	return NewEventStream(e.cli, opts...)
}

// Start starts one pump bound to ctx; subsequent calls do nothing, including after Close.
func (s *EventStream) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.closed {
		return
	}
	s.started = true
	pumpCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	go s.pump(pumpCtx)
}

// Close requests shutdown; it is safe before Start and concurrently with consumers.
func (s *EventStream) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	} else {
		close(s.records)
		close(s.events)
		close(s.done)
	}
}

// Done closes after the pump and its output channels have closed.
func (s *EventStream) Done() <-chan struct{} { return s.done }

// Records includes unmapped EOS records; full buffers discard records.
func (s *EventStream) Records() <-chan EOSEventRecord { return s.records }

// Events contains only mapped PIMA-compatible events.
func (s *EventStream) Events() <-chan ptp.Event { return s.events }

// DroppedRecords counts records discarded because the record buffer was full.
func (s *EventStream) DroppedRecords() uint64 { return s.droppedRecords.Load() }

// DroppedEvents counts mapped events discarded because the event buffer was full.
func (s *EventStream) DroppedEvents() uint64 { return s.droppedEvents.Load() }

func (s *EventStream) pump(ctx context.Context) {
	defer func() {
		close(s.records)
		close(s.events)
		close(s.done)
	}()
	defer s.cancel()
	eos := &EOS{cli: s.cli}
	var pending uint64
	for {
		if ctx.Err() != nil {
			return
		}
		records, err := eos.GetEvent(ctx)
		if err != nil {
			return
		}
		for _, rec := range records {
			if ctx.Err() != nil {
				return
			}
			select {
			case s.records <- rec:
			default:
				s.droppedRecords.Add(1)
			}
			if ev, ok := MapEOSEvent(rec); ok {
				ev.Dropped = pending
				select {
				case s.events <- ev:
					pending = 0
				default:
					pending++
					s.droppedEvents.Add(1)
				}
			}
		}
		timer := time.NewTimer(s.options.interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
