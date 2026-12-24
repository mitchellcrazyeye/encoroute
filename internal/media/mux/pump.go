package mux

import (
	"context"
	"errors"

	"signalmedia.live/encoroute/internal/media/core"
)

// ErrStreamEnded is returned by Pump when the stream closes (e.g. a layout change); the
// caller should reconnect.
var ErrStreamEnded = errors.New("stream ended")

// Pump writes every unit from r until ctx ends, the stream ends or write fails.
func Pump(ctx context.Context, r *core.Reader, write func(*core.Unit) error) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.Done():
			return ErrStreamEnded
		case u := <-r.C():
			if err := write(u); err != nil {
				return err
			}
		}
	}
}
