package taskrunner_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashep/go-app/taskrunner"
	"github.com/ashep/go-app/testlogger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunner_Run(main *testing.T) {
	main.Parallel()

	setUp := func(t *testing.T) (*taskrunner.Runner, *runnableMock, *testlogger.Logger) {
		l := testlogger.New(t)
		tr := taskrunner.New(taskrunner.WithLogger(l.Logger()))
		rm := &runnableMock{
			onRun: func(ctx context.Context) error {
				<-ctx.Done()
				return nil
			},
			l: l,
		}

		return tr, rm, l
	}

	main.Run("RunnerStopsAfterCtxCancel", func(t *testing.T) {
		t.Parallel()

		tr, mock, _ := setUp(t)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		tr.Wait(ctx)

		err := tr.Run("task-A", mock)
		assert.EqualError(t, err, "task runner stopped")
	})

	main.Run("TaskAlreadyRun", func(t *testing.T) {
		t.Parallel()

		tr, mock, _ := setUp(t)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		require.NoError(t, tr.Run("task-A", mock))
		require.EqualError(t, tr.Run("task-A", mock), "task-A is already running")

		cancel()
		tr.Wait(ctx)
	})

	main.Run("RunAndWait", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			tr, _, l := setUp(t)

			// This task exits immediately after ctx cancellation
			mockA := &runnableMock{
				onRun: func(ctx context.Context) error {
					<-ctx.Done()
					return nil
				},
				l: l,
			}

			// This task keeps working longer than DefaultShutdownTimeout
			mockB := &runnableMock{
				onRun: func(ctx context.Context) error {
					<-ctx.Done()
					time.Sleep(taskrunner.DefaultShutdownTimeout + time.Second)
					return nil
				},
				l: l,
			}

			// This task exits with error, and not restarted
			mockC := &runnableMock{
				onRun: func(ctx context.Context) error {
					return assert.AnError
				},
				l: l,
			}

			// This task exits with error for the first run
			mockDStartTimes := &atomic.Int64{}
			mockD := &runnableMock{
				onRun: func(ctx context.Context) error {
					if mockDStartTimes.Add(1) == 1 {
						return assert.AnError
					}
					<-ctx.Done()
					return nil
				},
				l: l,
			}

			require.NoError(t, tr.Run("task-A", mockA))
			require.NoError(t, tr.Run("task-B", mockB))
			require.NoError(t, tr.Run("task-C", mockC))
			require.NoError(t, tr.Run("task-D", mockD, taskrunner.WithRestart(time.Millisecond)))
			synctest.Wait()

			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond*10) // timeout to give task-D time to be restarted
			defer cancel()
			tr.Wait(ctx)

			time.Sleep(time.Second * 2) // wait while task B exits, to avoid synctest deadlock panic
			synctest.Wait()

			l.AssertContainsTimes(`{"level":"info","message":"task-A started"}`, 1)
			l.AssertContainsTimes(`{"level":"info","message":"task-A stopped"}`, 1)

			l.AssertContainsTimes(`{"level":"info","message":"task-B started"}`, 1)
			l.AssertContainsTimes(`{"level":"error","message":"task-B did not stop in time"}`, 1)

			l.AssertContainsTimes(`{"level":"info","message":"task-C started"}`, 1)
			l.AssertContainsTimes(`{"level":"error","error":"assert.AnError general error for testing","message":"task-C stopped with error"}`, 1)
			l.AssertContainsTimes(`{"level":"info","message":"task-C stopped"}`, 1)

			// Successfully restarted after first failure
			l.AssertContainsTimes(`{"level":"info","message":"task-D started"}`, 2)
			l.AssertContainsTimes(`{"level":"error","error":"assert.AnError general error for testing","message":"task-D stopped with error"}`, 1)
			l.AssertContainsTimes(`{"level":"warn","message":"restarting task-D"}`, 1)
			l.AssertContainsTimes(`{"level":"info","message":"task-D stopped"}`, 2)
		})
	})

	main.Run("NonDefaultShutdownTimeout", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			tr, mock, l := setUp(t)

			mock.onRun = func(ctx context.Context) error {
				<-ctx.Done()
				time.Sleep(taskrunner.DefaultShutdownTimeout)
				return nil
			}

			require.NoError(t, tr.Run("task-A", mock, taskrunner.WithShutdownTimeout(taskrunner.DefaultShutdownTimeout+time.Second)))
			synctest.Wait()

			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			tr.Wait(ctx)

			l.AssertContains(`{"level":"info","message":"task-A started"}`)
			l.AssertContains(`{"level":"info","message":"task-A stopped"}`)
			l.AssertNotContains(`did not stop in time`)
		})
	})

	main.Run("WaitRepeatedCallNotPanics", func(t *testing.T) {
		t.Parallel()

		tr, mock, _ := setUp(t)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		require.NoError(t, tr.Run("task-A", mock))
		cancel()

		wg := &sync.WaitGroup{}
		for range 100 {
			wg.Go(func() {
				tr.Wait(ctx)
			})
		}

		wg.Wait()
	})
}

type runnableMock struct {
	onRun func(ctx context.Context) error
	l     *testlogger.Logger

	started atomic.Bool
	exited  atomic.Bool
}

func (r *runnableMock) Run(ctx context.Context) error {
	r.started.Store(true)
	defer func() { r.exited.Store(true) }()
	return r.onRun(ctx)
}
