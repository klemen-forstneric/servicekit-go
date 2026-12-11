package lifecycle_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/klemen-forstneric/servicekit-go/lifecycle"
)

type spyLogger struct {
	mu     sync.Mutex
	infos  []string
	errors []error
}

func (l *spyLogger) Info(_ context.Context, msg string, _ ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.infos = append(l.infos, msg)
}

func (l *spyLogger) Error(_ context.Context, _ string, err error, _ ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, err)
}

func TestRunner_DrainsInLIFOOrderWithLiveWorkContext(t *testing.T) {
	var (
		mu     sync.Mutex
		events []string
	)
	record := func(e string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}

	relayStarted := make(chan struct{})
	relayStop := make(chan struct{})
	httpStarted := make(chan struct{})
	httpStop := make(chan struct{})

	logger := &spyLogger{}
	r := lifecycle.New(logger)

	r.Add(lifecycle.Task{
		Name: "mongo",
		Stop: func(context.Context) error { record("mongo:stop"); return nil },
	})
	r.Add(lifecycle.Task{
		Name: "redis",
		Stop: func(context.Context) error { record("redis:stop"); return nil },
	})
	r.Add(lifecycle.Task{
		Name: "pulsar",
		Stop: func(context.Context) error { record("pulsar:stop"); return nil },
	})
	r.Add(lifecycle.Task{
		Name: "relay",
		Run: func(ctx context.Context) error {
			close(relayStarted)
			<-relayStop
			// Work context must still be alive while draining the final batch.
			assert.NoError(t, ctx.Err())
			time.Sleep(15 * time.Millisecond)
			record("relay:done")
			return nil
		},
		Stop: func(context.Context) error {
			record("relay:stop")
			close(relayStop)
			return nil
		},
	})
	r.Add(lifecycle.Task{
		Name: "subscriber",
		Stop: func(context.Context) error {
			record("subscriber:stop")
			return nil
		},
	})
	r.Add(lifecycle.Task{
		Name: "http",
		Run: func(ctx context.Context) error {
			close(httpStarted)
			<-httpStop
			assert.NoError(t, ctx.Err())
			time.Sleep(15 * time.Millisecond)
			record("http:done")
			return nil
		},
		Stop: func(context.Context) error {
			record("http:stop")
			close(httpStop)
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- r.Run(ctx)
	}()

	<-relayStarted
	<-httpStarted
	cancel()

	require.NoError(t, <-errCh)
	assert.Equal(t, []string{
		"http:stop",
		"http:done",
		"subscriber:stop",
		"relay:stop",
		"relay:done",
		"pulsar:stop",
		"redis:stop",
		"mongo:stop",
	}, events)
	assert.Empty(t, logger.errors)
}

func TestRunner_CancelsContextOnlyRunTaskInLIFOOrder(t *testing.T) {
	var (
		mu     sync.Mutex
		events []string
	)
	record := func(e string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}

	workerStarted := make(chan struct{})

	r := lifecycle.New(nil)
	r.Add(lifecycle.Task{
		Name: "db",
		Stop: func(context.Context) error { record("db:stop"); return nil },
	})
	r.Add(lifecycle.Task{
		Name: "worker",
		Run: func(ctx context.Context) error {
			close(workerStarted)
			<-ctx.Done()
			record("worker:done")
			return nil
		},
	})
	r.Add(lifecycle.Task{
		Name: "ingress",
		Stop: func(context.Context) error {
			record("ingress:stop")
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- r.Run(ctx) }()

	<-workerStarted
	cancel()

	require.NoError(t, <-errCh)
	assert.Equal(t, []string{"ingress:stop", "worker:done", "db:stop"}, events)
}

func TestRunner_EarlyRunErrorTriggersFullDrainAndReturnsError(t *testing.T) {
	bindErr := errors.New("address already in use")

	var (
		mu     sync.Mutex
		events []string
	)
	record := func(e string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}

	relayStop := make(chan struct{})

	r := lifecycle.New(nil)
	r.Add(lifecycle.Task{
		Name: "mongo",
		Stop: func(context.Context) error { record("mongo:stop"); return nil },
	})
	r.Add(lifecycle.Task{
		Name: "relay",
		Run: func(ctx context.Context) error {
			<-relayStop
			record("relay:done")
			return nil
		},
		Stop: func(context.Context) error {
			record("relay:stop")
			close(relayStop)
			return nil
		},
	})
	r.Add(lifecycle.Task{
		Name: "http",
		Run: func(context.Context) error {
			return bindErr
		},
		Stop: func(context.Context) error {
			record("http:stop")
			return nil
		},
	})

	err := r.Run(context.Background())
	require.ErrorIs(t, err, bindErr)
	assert.Equal(t, []string{"http:stop", "relay:stop", "relay:done", "mongo:stop"}, events)
}

func TestRunner_StopErrorDoesNotAbortRemainingDrains(t *testing.T) {
	redisErr := errors.New("redis close failed")

	var (
		mu     sync.Mutex
		events []string
	)
	record := func(e string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}

	logger := &spyLogger{}
	r := lifecycle.New(logger)
	r.Add(lifecycle.Task{
		Name: "mongo",
		Stop: func(context.Context) error { record("mongo:stop"); return nil },
	})
	r.Add(lifecycle.Task{
		Name: "redis",
		Stop: func(context.Context) error { record("redis:stop"); return redisErr },
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := r.Run(ctx)
	require.ErrorIs(t, err, redisErr)
	assert.Equal(t, []string{"redis:stop", "mongo:stop"}, events)
	assert.Len(t, logger.errors, 1)
}
