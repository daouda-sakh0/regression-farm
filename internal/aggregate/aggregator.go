package aggregate

import (
	"context"
	"log"
	"time"
)

// Store is what the aggregator needs from the system of record.
type Store interface {
	TouchedRegressions(ctx context.Context, since time.Time) ([]string, error)
	RegressionEvents(ctx context.Context, regID string) (int, []Ev, error)
	UpsertProgress(ctx context.Context, regID string, total int, c Counts) error
}

// Aggregator recomputes regression_progress for every regression touched since its last
// tick. Each recompute folds the regression's whole event log, so it is idempotent and
// does not care about duplicates or arrival order. Lag widens the "since" window to cover
// events whose timestamp precedes their commit.
type Aggregator struct {
	St  Store
	Lag time.Duration

	last    time.Time
	LastRun time.Time
}

func (a *Aggregator) Tick(ctx context.Context) error {
	start := time.Now()
	since := time.Time{}
	if !a.last.IsZero() {
		since = a.last.Add(-a.Lag)
	}
	ids, err := a.St.TouchedRegressions(ctx, since)
	if err != nil {
		return err
	}
	for _, id := range ids {
		total, evs, err := a.St.RegressionEvents(ctx, id)
		if err != nil {
			return err
		}
		if err := a.St.UpsertProgress(ctx, id, total, Fold(total, evs)); err != nil {
			return err
		}
	}
	a.last, a.LastRun = start, time.Now()
	return nil
}

func (a *Aggregator) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := a.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("aggregate: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
