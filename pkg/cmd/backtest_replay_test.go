package cmd

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	asserts "github.com/stretchr/testify/assert"
)

// replayUntilDone replays until its context is done, counting the klines,
// the way RunExchangeSources checks its context between events.
func replayUntilDone(replayed, stopped *atomic.Int64) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		defer stopped.Store(1)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			replayed.Add(1)
			time.Sleep(time.Millisecond)
		}
	}
}

func TestReplayUntilSignal_SignalStopsTheReplay(t *testing.T) {
	var replayed, stopped atomic.Int64
	signal := make(chan struct{})

	done := make(chan error, 1)
	go func() {
		done <- replayUntilSignal(context.Background(),
			replayUntilDone(&replayed, &stopped),
			func(ctx context.Context) {
				select {
				case <-signal:
				case <-ctx.Done():
				}
			},
		)
	}()

	asserts.Eventually(t, func() bool { return replayed.Load() > 0 }, time.Second, time.Millisecond)
	close(signal)

	select {
	case err := <-done:
		asserts.NoError(t, err, "a signal ends the run early, which is not an error")
	case <-time.After(time.Second):
		t.Fatal("the replay was not stopped by the signal")
	}

	asserts.Equal(t, int64(1), stopped.Load(), "returns only once the replay has returned")

	n := replayed.Load()
	time.Sleep(20 * time.Millisecond)
	asserts.Equal(t, n, replayed.Load(), "nothing is replayed after it returns")
}

func TestReplayUntilSignal_ReplayFinishes(t *testing.T) {
	err := replayUntilSignal(context.Background(),
		func(ctx context.Context) error { return nil },
		func(ctx context.Context) { <-ctx.Done() },
	)
	asserts.NoError(t, err)
}

func TestReplayUntilSignal_ReplayFails(t *testing.T) {
	feedErr := errors.New("backtest: market data feed failed")
	err := replayUntilSignal(context.Background(),
		func(ctx context.Context) error { return feedErr },
		func(ctx context.Context) { <-ctx.Done() },
	)
	asserts.ErrorIs(t, err, feedErr, "a feed error fails the run")
}
