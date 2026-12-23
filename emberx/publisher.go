package emberx

import (
	"context"
	"fmt"
	"time"

	"github.com/klemen-forstneric/ember"

	"github.com/klemen-forstneric/servicekit-go/errorsx"
)

var ErrPublishUnavailable = errorsx.New("publish_unavailable", "emberx: publish unavailable")

// publisher
type publisher interface {
	Publish(ctx context.Context, events ...ember.Event) error
}

// TimeoutPublisher
type TimeoutPublisher struct {
	pub     publisher
	timeout time.Duration
}

func NewTimeoutPublisher(pub publisher, timeout time.Duration) *TimeoutPublisher {
	return &TimeoutPublisher{
		pub:     pub,
		timeout: timeout,
	}
}

func (p *TimeoutPublisher) Publish(ctx context.Context, events ...ember.Event) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.timeout)
	defer cancel()

	if err := p.pub.Publish(ctx, events...); err != nil {
		return fmt.Errorf("%w: %w", ErrPublishUnavailable, err)
	}
	return nil
}
