package ktmblimit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

const (
	// the burst of one reserver today
	burstCalls, burstTries = 50, 3
	pollPause              = 10 * time.Millisecond
)

// SeatWait is how long we wait for a seat to show up again after a cancel
var SeatWait = time.Minute

// LastSeat runs test C1 on a train with exactly one free seat: hold it, cancel, and
// measure when KTMB shows it again and when a burst holds it again. seats reads the free
// seats of the train.
func (c *Check) LastSeat(ctx context.Context, rounds int, seats func(context.Context) (int64, error)) (err error) {
	defer func() { err = errors.Join(err, c.CancelAll(ctx)) }()
	for round := 1; round <= rounds; round++ {
		if round > 1 {
			if err := c.sleep(ctx, c.pauses.Round); err != nil {
				return err
			}
		}
		if n, err := seats(ctx); err != nil || n != 1 {
			return errors.Join(fmt.Errorf("%w: the train has %d free seats, want exactly 1", ErrStop, n), err)
		}
		if a := c.reserve(ctx); a.kind != "held" {
			return fmt.Errorf("%w: could not hold the seat, answer '%s'", ErrStop, a.kind)
		}
		gone, err := c.waitSeats(ctx, seats, func(n int64) bool { return n == 0 })
		if err != nil {
			return errors.Join(fmt.Errorf("%w: our hold does not show in the free seats", ErrStop), err)
		}

		cancelSent := time.Now()
		canceled := make(chan error, 1)
		var answered time.Duration
		go func() { e := c.cancelOne(ctx); answered = time.Since(cancelSent); canceled <- e }()
		back, waitErr := c.waitSeats(ctx, seats, func(n int64) bool { return n > 0 })
		if err := <-canceled; err != nil {
			return err
		}
		if waitErr != nil {
			c.log.Warn().Str("test", "last seat").Int("round", round).Dur("cancelAnsweredMs", answered).Dur("waited", SeatWait).Msg("RESULT the seat did not come back")
			return errors.Join(fmt.Errorf("%w: the seat did not come back", ErrStop), waitErr)
		}

		burstStart := time.Now()
		answers := c.reserverBurst(ctx)
		line := c.log.Info().Str("test", "last seat").Int("round", round).
			Int64("holdToZeroMs", gone.Milliseconds()).
			Int64("cancelAnsweredMs", answered.Milliseconds()).
			Int64("cancelToSeatShownMs", burstStart.Sub(cancelSent).Milliseconds()).
			Int64("seenAfterMs", back.Milliseconds()).
			Any("answers", count(answers))
		held := slices.IndexFunc(answers, func(a answer) bool { return a.kind == "held" })
		if held >= 0 {
			line = line.Int64("burstToHeldMs", answers[held].at.Sub(burstStart).Milliseconds()).Int64("cancelToHeldMs", answers[held].at.Sub(cancelSent).Milliseconds())
		}
		line.Bool("weGotIt", held >= 0).Msg("RESULT")
		if kinds := count(answers); kinds["unknown"] > 0 || kinds["error"] > len(answers)/20 {
			return fmt.Errorf("%w: answers %v", ErrStop, kinds)
		}
		if held < 0 {
			return fmt.Errorf("%w: somebody else has the seat now", ErrStop)
		}
		if err := c.CancelAll(ctx); err != nil {
			return err
		}
		if _, err := c.waitSeats(ctx, seats, func(n int64) bool { return n > 0 }); err != nil {
			return errors.Join(fmt.Errorf("%w: the seat did not come back at the end of round %d (or somebody took it at once)", ErrStop, round), err)
		}
	}
	return nil
}

// waitSeats polls like a poller until ok says yes. It returns how long that took.
func (c *Check) waitSeats(ctx context.Context, seats func(context.Context) (int64, error), ok func(int64) bool) (time.Duration, error) {
	start := time.Now()
	failed := 0
	for time.Since(start) < SeatWait {
		n, err := seats(ctx)
		if err == nil && ok(n) {
			return time.Since(start), nil
		}
		if failed++; err == nil {
			failed = 0
		}
		if failed > 10 {
			return 0, err
		}
		if err := c.sleep(ctx, pollPause); err != nil {
			return 0, err
		}
	}
	return 0, fmt.Errorf("nothing after %v", SeatWait)
}

// reserverBurst is the burst of one reserver: every caller tries up to three times, and
// stops when one of them has the seat. The answers are in the order they came.
func (c *Check) reserverBurst(ctx context.Context) []answer {
	var mu sync.Mutex
	var wg sync.WaitGroup
	var answers []answer
	won := make(chan struct{})
	var once sync.Once
	for i := 0; i < burstCalls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for try := 0; try < burstTries; try++ {
				select {
				case <-won:
					return
				default:
				}
				a := c.reserve(ctx)
				mu.Lock()
				answers = append(answers, a)
				mu.Unlock()
				if a.kind == "held" {
					once.Do(func() { close(won) })
					return
				}
			}
		}()
	}
	wg.Wait()
	return answers
}
