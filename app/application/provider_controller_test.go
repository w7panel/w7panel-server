package application

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunControlManagerRetriesUntilReady(t *testing.T) {
	calls := 0
	runControlManager(context.Background(), func(context.Context) error {
		calls++
		if calls < 3 {
			return errors.New("CRD not ready")
		}
		return nil
	}, time.Millisecond, 2*time.Millisecond)
	if calls != 3 {
		t.Fatalf("start called %d times, want 3", calls)
	}
}

func TestRunControlManagerStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	runControlManager(ctx, func(context.Context) error {
		calls++
		cancel()
		return errors.New("stopping")
	}, time.Hour, time.Hour)
	if calls != 1 {
		t.Fatalf("start called %d times after cancellation, want 1", calls)
	}
}
