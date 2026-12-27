package taskrunner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

const (
	DefaultShutdownTimeout = 5 * time.Second
)

type Runnable interface {
	Run(context.Context) error
}

type task struct {
	ctx      context.Context
	cancel   context.CancelFunc
	stop     chan struct{}
	name     string
	runnable Runnable
	cfg      taskCfg
}

type Runner struct {
	mux       sync.Mutex
	once      sync.Once
	taskNames map[string]struct{}
	tasks     []*task
	stop      chan struct{}
	l         zerolog.Logger
}

func New(opt ...RunnerOption) *Runner {
	cfg := &runnerCfg{
		l: zerolog.Nop(),
	}
	for _, o := range opt {
		o(cfg)
	}

	return &Runner{
		tasks:     make([]*task, 0),
		taskNames: make(map[string]struct{}),
		stop:      make(chan struct{}),
		l:         cfg.l,
	}
}

func (tr *Runner) Run(name string, r Runnable, opts ...TaskOption) error {
	tr.mux.Lock()
	defer tr.mux.Unlock()

	select {
	case <-tr.stop:
		return errors.New("task runner stopped")
	default:
	}

	if _, ok := tr.taskNames[name]; ok {
		return fmt.Errorf("%s is already running", name)
	}

	cfg := taskCfg{
		shutdownTimeout: DefaultShutdownTimeout,
	}
	for _, o := range opts {
		o(&cfg)
	}

	tCtx, tCancel := context.WithCancel(context.Background())
	tsk := &task{
		ctx:      tCtx,
		cancel:   tCancel,
		stop:     make(chan struct{}),
		name:     name,
		runnable: r,
		cfg:      cfg,
	}

	tr.taskNames[name] = struct{}{}
	tr.tasks = append(tr.tasks, tsk)
	tr.l.Info().Msgf("%s started", name)

	go func() {
		defer func() {
			defer tsk.cancel()

			if p := recover(); p != nil {
				tr.l.Error().Err(fmt.Errorf("%v", p)).Msgf("%s panicked", name)
			}

			tr.l.Info().Msgf("%s stopped", name)

			// Remove task handle from task map
			tr.mux.Lock()
			delete(tr.taskNames, name)
			newTasks := make([]*task, 0, len(tr.tasks)-1)
			for _, t := range tr.tasks {
				if t.name != name {
					newTasks = append(newTasks, t)
				}
			}
			tr.tasks = newTasks
			tr.mux.Unlock()

			close(tsk.stop)

			if cfg.restart > 0 {
				select {
				case <-tr.stop:
					return
				case <-time.After(cfg.restart):
					tr.l.Warn().Msgf("restarting %s", name)
					if err := tr.Run(name, r, opts...); err != nil {
						tr.l.Error().Err(err).Msgf("%s restart failed", name)
					}
				}
			}
		}()

		if err := r.Run(tsk.ctx); err != nil && !errors.Is(err, context.Canceled) {
			tr.l.Error().Err(err).Msgf("%s stopped with error", name)
		}
	}()

	return nil
}

// Wait waits for ctx is done and then calls Shutdown on each non-exited runnable.
func (tr *Runner) Wait(ctx context.Context) {
	<-ctx.Done()

	// Make sure no more tasks can be started
	tr.once.Do(func() {
		close(tr.stop)
	})

	tr.mux.Lock()
	tasks := make([]*task, len(tr.tasks))
	copy(tasks, tr.tasks)
	tr.mux.Unlock()

	for _, tsk := range slices.Backward(tasks) {
		tsk.cancel()
		waitCtx, waitCancel := context.WithTimeout(context.Background(), tsk.cfg.shutdownTimeout)

	loop:
		for {
			select {
			case <-waitCtx.Done():
				tr.l.Error().Msgf("%s did not stop in time", tsk.name)
				break loop
			case <-tsk.stop:
				found := false
				tr.mux.Lock()
				for name := range tr.taskNames {
					if name == tsk.name {
						found = true
					}
				}
				tr.mux.Unlock()
				if !found {
					break loop
				}
			}
		}

		waitCancel()
	}
}
