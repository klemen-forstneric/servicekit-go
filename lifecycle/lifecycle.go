// Package lifecycle runs a service's background loops and drains registered
// tasks in LIFO (reverse registration) order on SIGINT/SIGTERM, context
// cancellation, or early exit of any task.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

// Func is a lifecycle hook executed with a context (a blocking Run loop or a
// shutdown Stop callback).
type Func func(ctx context.Context) error

// Task is a managed unit in a Runner.
//
// Register tasks in startup dependency order (clients first, then background
// relays/workers, consumers, and finally HTTP servers). On shutdown, Runner
// drains tasks in LIFO order: for each task it invokes Stop (if non-nil) — or
// cancels the task's context if Stop is nil — and waits for Run (if non-nil) to
// return before moving to the next task.
type Task struct {
	Name string
	Run  Func
	Stop Func
}

// Logger reports lifecycle transitions and stop errors. Satisfied by
// servicekit-go/log.Logger and ember.LoggerCtx.
type Logger interface {
	Info(ctx context.Context, msg string, kvs ...any)
	Error(ctx context.Context, msg string, err error, kvs ...any)
}

// Runner coordinates startup and ordered LIFO shutdown of Tasks.
type Runner struct {
	logger Logger
	tasks  []Task
}

// New creates a Runner. logger may be nil to disable logging.
func New(logger Logger) *Runner {
	return &Runner{logger: logger}
}

// Add registers t to be run (if t.Run != nil) and stopped in LIFO order on
// shutdown.
func (r *Runner) Add(t Task) {
	r.tasks = append(r.tasks, t)
}

// Run starts all tasks with a non-nil Run func, blocks until SIGINT/SIGTERM,
// ctx cancellation, or any task's Run returns, then drains all tasks in LIFO
// order.
//
// Each task's Run receives a child context that stays alive while downstream
// tasks registered after it finish draining (e.g. an outbox relay keeps its
// live context while HTTP and Pulsar subscribers drain).
func (r *Runner) Run(ctx context.Context) error {
	sigCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	triggerCtx, triggerShutdown := context.WithCancel(sigCtx)
	defer triggerShutdown()

	workCtx, cancelWork := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelWork()

	type running struct {
		done   chan struct{}
		cancel context.CancelFunc
		err    error
	}

	active := make([]*running, len(r.tasks))

	for i, t := range r.tasks {
		if t.Run == nil {
			continue
		}
		taskCtx, cancelTask := context.WithCancel(workCtx)
		slot := &running{
			done:   make(chan struct{}),
			cancel: cancelTask,
		}
		active[i] = slot

		go func(t Task, slot *running) {
			defer close(slot.done)
			if err := t.Run(taskCtx); err != nil {
				slot.err = fmt.Errorf("%s: %w", t.Name, err)
			}
			triggerShutdown()
		}(t, slot)
	}

	<-triggerCtx.Done()

	stopCtx := context.WithoutCancel(ctx)
	if r.logger != nil {
		r.logger.Info(stopCtx, "shutting down")
	}

	var errs []error
	for i := len(r.tasks) - 1; i >= 0; i-- {
		t := r.tasks[i]
		slot := active[i]

		if t.Stop != nil {
			if err := t.Stop(stopCtx); err != nil {
				if r.logger != nil {
					r.logger.Error(stopCtx, "shutdown step failed", err, "task", t.Name)
				}
				errs = append(errs, fmt.Errorf("stop %s: %w", t.Name, err))
			}
		} else if slot != nil {
			slot.cancel()
		}

		if slot != nil {
			<-slot.done
			slot.cancel()
			if slot.err != nil {
				if r.logger != nil {
					r.logger.Error(stopCtx, "task exited with error", slot.err, "task", t.Name)
				}
				errs = append(errs, slot.err)
			}
		}
	}

	return errors.Join(errs...)
}
