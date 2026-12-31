package ptp

import (
	"context"
	"errors"
)

// PropUpdate delivers either a new property Value or the error encountered reading it.
type PropUpdate struct {
	Value Value
	Err   error
}

// WatchProperty streams DevicePropChanged (0x4006) updates for code, subscribing
// before the initial read. Bodies may emit 0x4006 only for external changes. Closes on ctx/hub close.
func WatchProperty(ctx context.Context, c *Client, hub *EventHub, code uint16, buf int) (<-chan PropUpdate, error) {
	if c == nil || hub == nil {
		return nil, errors.New("ptp: WatchProperty requires non-nil client and hub")
	}
	if buf < 4 {
		buf = 4
	}
	sub := hub.Subscribe(buf)
	initial, err := c.GetProp(ctx, code)
	if err != nil {
		sub.Close()
		return nil, err
	}

	out := make(chan PropUpdate, buf)
	go func() {
		defer close(out)
		defer sub.Close()
		lastDropped := uint64(0)
		send := func(u PropUpdate) bool {
			select {
			case out <- u:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if !send(PropUpdate{Value: initial}) {
			return
		}
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-sub.C:
				if !ok {
					return
				}
				dropped := sub.Dropped()
				resync := dropped > lastDropped || ev.Dropped > 0
				lastDropped = dropped
				match := len(ev.Params) > 0 && ev.Params[0] == uint32(code)
				if ev.Code != EventDevicePropChanged || (!match && !resync) {
					continue
				}
				v, err := c.GetProp(ctx, code)
				if !send(PropUpdate{Value: v, Err: err}) {
					return
				}
			}
		}
	}()
	return out, nil
}
