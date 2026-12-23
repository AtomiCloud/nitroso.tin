// Package ktmblimit measures KTMB's booking session limit on a test account. It holds
// seats on one nearly empty train for some seconds and always gives them back.
package ktmblimit

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/rs/zerolog"
)

type Api interface {
	ReserveContext(ctx context.Context, userData, appInformation, searchData, tripData string) (ktmb.GenericRes[ktmb.ReserveRes], error)
	CancelContext(ctx context.Context, userData, bookingData string) (ktmb.GenericRes[*interface{}], error)
}

type Train struct{ UserData, AppInfo, SearchData, TripData string }

// Pauses, shorter in the tests
type Pauses struct{ Step, Between, Round, Retry time.Duration }

var RealPauses = Pauses{Step: 2 * time.Second, Between: 15 * time.Second, Round: time.Minute, Retry: 500 * time.Millisecond}

// MaxHolds: no test ever holds more seats than this one after the other
const MaxHolds = 8

// ErrStop: KTMB said something we do not know, or did not take a seat back
var ErrStop = errors.New("stopped")

type Check struct {
	api    Api
	train  Train
	pauses Pauses
	log    *zerolog.Logger

	mu    sync.Mutex
	holds []string
	// unclear counts Reserve calls without an answer: they may have left a hold we cannot cancel
	unclear int
}

func New(api Api, train Train, pauses Pauses, log *zerolog.Logger) *Check {
	return &Check{api: api, train: train, pauses: pauses, log: log}
}

type answer struct {
	kind string // held, limit(N), full, unknown, error
	took time.Duration
	at   time.Time
}

func (a answer) limited() bool { return strings.HasPrefix(a.kind, "limit") }

var limitText = regexp.MustCompile(`exceeded maximum booking session.*\((\d+)\)`)

func (c *Check) reserve(ctx context.Context) answer {
	start := time.Now()
	// not cut off by a stop: an answer we do not wait for could be a hold we cannot cancel
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	res, err := c.api.ReserveContext(cctx, c.train.UserData, c.train.AppInfo, c.train.SearchData, c.train.TripData)
	a := answer{took: time.Since(start), at: time.Now()}
	text := strings.Join(res.Messages, " | ")
	var refused *ktmb.HttpStatusError
	switch m := limitText.FindStringSubmatch(text); {
	case errors.As(err, &refused):
		a.kind = "unknown" // 403, 429, 5xx: KTMB does not want this
		c.log.Error().Int("httpStatus", refused.StatusCode).Msg("Reserve refused")
	case err != nil:
		a.kind = "error"
		c.mu.Lock()
		c.unclear++
		c.mu.Unlock()
		c.log.Error().Err(err).Msg("Reserve without an answer")
	case res.Status && res.Data.BookingData != "":
		a.kind = "held"
		c.mu.Lock()
		c.holds = append(c.holds, res.Data.BookingData)
		c.mu.Unlock()
	case m != nil:
		a.kind = "limit(" + m[1] + ")"
	case strings.Contains(text, "Not enough seat"):
		a.kind = "full"
	default:
		a.kind = "unknown"
		c.log.Error().Str("text", text).Msg("Reserve: a text we do not know")
	}
	return a
}

func (c *Check) Held() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.holds)
}

// cancelOne gives the oldest hold back
func (c *Check) cancelOne(ctx context.Context) error {
	c.mu.Lock()
	if len(c.holds) == 0 {
		c.mu.Unlock()
		return nil
	}
	hold := c.holds[0]
	c.mu.Unlock()
	return c.cancelHold(ctx, hold)
}

func (c *Check) cancelHold(ctx context.Context, hold string) error {
	var last error
	for try := 0; try < 5; try++ {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		res, err := c.api.CancelContext(cctx, c.train.UserData, hold)
		cancel()
		if err == nil && res.Status {
			c.mu.Lock()
			c.holds = slices.DeleteFunc(c.holds, func(h string) bool { return h == hold })
			c.mu.Unlock()
			return nil
		}
		if last = err; err == nil {
			last = fmt.Errorf("KTMB said: %v", res.Messages)
		}
		time.Sleep(c.pauses.Retry)
	}
	return fmt.Errorf("%w: a hold could not be given back: %v", ErrStop, last)
}

// CancelAll gives every hold back at the same time, also after a stop signal. A silent
// KTMB costs about 50 s at most.
func (c *Check) CancelAll(ctx context.Context) error {
	c.mu.Lock()
	holds := slices.Clone(c.holds)
	c.mu.Unlock()
	failures := make([]error, len(holds))
	var wg sync.WaitGroup
	for i, hold := range holds {
		wg.Add(1)
		go func(i int, hold string) { defer wg.Done(); failures[i] = c.cancelHold(ctx, hold) }(i, hold)
	}
	wg.Wait()
	failed := errors.Join(failures...)
	if left, unclear := c.Held(), c.unclearCalls(); left > 0 || unclear > 0 {
		c.log.Error().Int("notGivenBack", left).Int("callsWithoutAnswer", unclear).Msg("HOLDS MAY BE LEFT at KTMB, they end by themselves after some minutes")
	}
	return failed
}

func (c *Check) unclearCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unclear
}

func (c *Check) sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// bad ends the test at the first answer that is not a hold, the limit or a full train
func bad(answers ...answer) error {
	for _, a := range answers {
		if a.kind == "unknown" || a.kind == "error" || a.kind == "full" {
			return fmt.Errorf("%w: answer '%s'", ErrStop, a.kind)
		}
	}
	return nil
}

func (c *Check) parallel(ctx context.Context, n int) []answer {
	answers := make([]answer, n)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Add(1)
		go func(i int) { defer wg.Done(); answers[i] = c.reserve(ctx) }(i)
	}
	wg.Wait()
	return answers
}

func count(answers []answer) map[string]int {
	kinds := map[string]int{}
	for _, a := range answers {
		kinds[a.kind]++
	}
	return kinds
}

// Holds is test A alone: one hold after the other until KTMB refuses, then one back and
// again. Never two calls at the same time.
func (c *Check) Holds(ctx context.Context) error { return c.limit(ctx, false) }

// Limit is test A, then calls at the same time, then test A again. Its log lines are the result.
func (c *Check) Limit(ctx context.Context) error { return c.limit(ctx, true) }

func (c *Check) limit(ctx context.Context, atOnce bool) (err error) {
	defer func() { err = errors.Join(err, c.CancelAll(ctx)) }()
	for round := 1; round <= 2; round++ {
		// a) one hold after the other
		for {
			before := c.Held()
			a := c.reserve(ctx)
			c.log.Info().Str("test", "a one by one").Int("round", round).Int("holdsBefore", before).Str("answer", a.kind).Dur("tookMs", a.took).Msg("RESULT")
			if err := bad(a); err != nil {
				return err
			}
			if a.limited() || c.Held() >= MaxHolds {
				break
			}
			if err := c.sleep(ctx, c.pauses.Step); err != nil {
				return err
			}
		}
		if round == 2 || c.Held() >= MaxHolds {
			break
		}
		// b) one hold back: when does the next Reserve work?
		if err := c.cancelOne(ctx); err != nil {
			return err
		}
		freed := time.Now()
		for try := 1; try <= 20; try++ {
			a := c.reserve(ctx)
			c.log.Info().Str("test", "b after a cancel").Int("try", try).Str("answer", a.kind).Dur("sinceCancelMs", time.Since(freed)).Msg("RESULT")
			if err := bad(a); err != nil {
				return err
			}
			if !a.limited() {
				break
			}
			if err := c.sleep(ctx, c.pauses.Retry); err != nil {
				return err
			}
		}
		if err := c.CancelAll(ctx); err != nil {
			return err
		}
		if !atOnce {
			return nil
		}
		// c) no hold, n calls at once; d) k holds and n calls at once
		for _, t := range [][2]int{{0, 2}, {0, 3}, {0, 4}, {0, 5}, {0, 6}, {1, 1}, {1, 2}, {1, 3}, {2, 1}, {2, 2}, {2, 3}} {
			if err := c.sleep(ctx, c.pauses.Between); err != nil {
				return err
			}
			for c.Held() < t[0] {
				if a := c.reserve(ctx); a.kind != "held" {
					return fmt.Errorf("%w: no hold to start with, answer '%s'", ErrStop, a.kind)
				}
				if err := c.sleep(ctx, c.pauses.Step); err != nil {
					return err
				}
			}
			answers := c.parallel(ctx, t[1])
			c.log.Info().Str("test", "c/d at once").Int("holdsBefore", t[0]).Int("calls", t[1]).Any("answers", count(answers)).Msg("RESULT")
			if err := errors.Join(bad(answers...), c.CancelAll(ctx)); err != nil {
				return err
			}
		}
		if err := c.sleep(ctx, c.pauses.Between); err != nil {
			return err
		}
	}
	return nil
}

// BurstMaxHolds: as soon as a burst gives us more holds than this, we stop and look
const BurstMaxHolds = 3

// Burst runs test 2: two seats with 2 x n calls at once, or with n calls and n more after the
// first hold. It goes up to n in steps, one round each, and only goes on after a good step.
func (c *Check) Burst(ctx context.Context, rounds, n int) (err error) {
	defer func() { err = errors.Join(err, c.CancelAll(ctx)) }()
	for _, step := range []int{25, 100} {
		if step < n {
			if err := c.bursts(ctx, "step", 1, step); err != nil {
				return err
			}
		}
	}
	return c.bursts(ctx, "burst", rounds, n)
}

func (c *Check) bursts(ctx context.Context, name string, rounds, n int) error {
	for round := 1; round <= rounds; round++ {
		arms := []string{"all at once", "half, then half"}
		if rand.Intn(2) == 1 {
			slices.Reverse(arms)
		}
		for _, arm := range arms {
			if err := ctx.Err(); err != nil {
				return err
			}
			answers, start := c.burst(ctx, arm == "all at once", n)
			var held, refused []time.Duration
			for _, a := range answers {
				if a.kind == "held" {
					held = append(held, a.at.Sub(start))
				} else if a.limited() {
					refused = append(refused, a.took)
				}
			}
			slices.Sort(held)
			slices.Sort(refused)
			line := c.log.Info().Str("test", name).Int("round", round).Str("arm", arm).Int("calls", len(answers)).Any("answers", count(answers))
			for i, h := range held {
				line = line.Int64(fmt.Sprintf("hold%dMs", i+1), h.Milliseconds())
			}
			if len(refused) > 0 {
				line = line.Int64("refusalP50Ms", refused[len(refused)/2].Milliseconds()).Int64("refusalMaxMs", refused[len(refused)-1].Milliseconds())
			}
			line.Msg("RESULT")
			if len(held) > BurstMaxHolds {
				return fmt.Errorf("%w: KTMB gave us %d holds", ErrStop, len(held))
			}
			if err := bad(answers...); err != nil {
				return err
			}
			if err := c.CancelAll(ctx); err != nil {
				return err
			}
			if err := c.sleep(ctx, c.pauses.Round); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Check) burst(ctx context.Context, atOnce bool, n int) ([]answer, time.Time) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	var answers []answer
	var second sync.Once
	var send func(n int)
	send = func(n int) {
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a := c.reserve(ctx)
				if a.kind == "held" && !atOnce && ctx.Err() == nil {
					second.Do(func() { send(n) })
				}
				mu.Lock()
				answers = append(answers, a)
				mu.Unlock()
			}()
		}
	}
	start := time.Now()
	if atOnce {
		send(2 * n)
	} else {
		send(n)
	}
	wg.Wait()
	return answers, start
}
