package ktmblimit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/rs/zerolog"
)

// fakeApi is a KTMB with a limit that running calls and holds share
type fakeApi struct {
	mu             sync.Mutex
	limit          int
	running, calls int
	most           int
	inCall         int
	together       int // most Reserve calls at the same time
	held           map[string]bool
	say            string // answers this text after sayAfter calls
	sayAfter       int
	failCancels    int
}

func (f *fakeApi) ReserveContext(_ context.Context, _, _, _, _ string) (res ktmb.GenericRes[ktmb.ReserveRes], err error) {
	f.mu.Lock()
	f.calls++
	f.inCall++
	f.together = max(f.together, f.inCall)
	defer func() { f.mu.Lock(); f.inCall--; f.mu.Unlock() }()
	id := fmt.Sprint(f.calls)
	if f.say != "" && f.calls > f.sayAfter {
		f.mu.Unlock()
		if f.say == "timeout" {
			return res, errors.New("timeout")
		}
		if f.say == "429" {
			return res, &ktmb.HttpStatusError{StatusCode: 429}
		}
		res.Messages = []string{f.say}
		return res, nil
	}
	if f.running+len(f.held) >= f.limit {
		f.mu.Unlock()
		time.Sleep(time.Millisecond)
		res.Messages = []string{fmt.Sprintf("You have exceeded maximum booking session. Please complete your pending bookings. (%d)", f.limit)}
		return res, nil
	}
	f.running++
	f.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	f.mu.Lock()
	f.running--
	f.held[id] = true
	f.most = max(f.most, len(f.held))
	f.mu.Unlock()
	res.Status, res.Data.BookingData = true, id
	return res, nil
}

func (f *fakeApi) CancelContext(_ context.Context, _, hold string) (res ktmb.GenericRes[*interface{}], err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCancels > 0 {
		f.failCancels--
		return res, errors.New("down")
	}
	res.Status = f.held[hold]
	delete(f.held, hold)
	return res, nil
}

func run(f *fakeApi, test func(*Check) error) (string, error) {
	f.held = map[string]bool{}
	var out bytes.Buffer
	log := zerolog.New(zerolog.SyncWriter(&out))
	c := New(f, Train{}, Pauses{time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond}, &log)
	err := test(c)
	return out.String(), err
}

func TestLimit(t *testing.T) {
	for _, limit := range []int{2, 3, 5, 100} {
		f := &fakeApi{limit: limit}
		out, err := run(f, func(c *Check) error { return c.Limit(context.Background()) })
		if limit > 2 && err != nil {
			t.Errorf("limit %d: %v", limit, err)
		}
		if len(f.held) != 0 {
			t.Errorf("limit %d: %d holds left", limit, len(f.held))
		}
		if f.most > MaxHolds {
			t.Errorf("limit %d: held %d seats at once", limit, f.most)
		}
		if limit < 100 && !strings.Contains(out, fmt.Sprintf(`"holdsBefore":%d,"answer":"limit(%d)"`, limit, limit)) {
			t.Errorf("limit %d is not in the log: %s", limit, out)
		}
	}
}

func TestHoldsNeverSendsTwoCallsAtOnce(t *testing.T) {
	f := &fakeApi{limit: 3}
	out, err := run(f, func(c *Check) error { return c.Holds(context.Background()) })
	if err != nil || len(f.held) != 0 || f.together != 1 || f.calls != 5 {
		t.Errorf("err %v, %d holds left, %d calls at once, %d calls", err, len(f.held), f.together, f.calls)
	}
	if !strings.Contains(out, `"holdsBefore":3,"answer":"limit(3)"`) || !strings.Contains(out, "b after a cancel") {
		t.Errorf("log: %s", out)
	}
}

func TestBurstStopsWhenKtmbGivesTooManyHolds(t *testing.T) {
	f := &fakeApi{limit: 30}
	_, err := run(f, func(c *Check) error { return c.Burst(context.Background(), 3, 20) })
	if !errors.Is(err, ErrStop) || len(f.held) != 0 || f.calls > 40 {
		t.Errorf("err %v, %d holds left, %d calls", err, len(f.held), f.calls)
	}
}

func TestBurstGoesUpInSteps(t *testing.T) {
	f := &fakeApi{limit: 3}
	out, err := run(f, func(c *Check) error { return c.Burst(context.Background(), 2, 120) })
	if err != nil || len(f.held) != 0 {
		t.Fatalf("err %v, %d holds left", err, len(f.held))
	}
	if f.calls != 2*50+2*200+2*2*240 {
		t.Errorf("%d calls", f.calls)
	}
	first, second, last := strings.Index(out, `"calls":50`), strings.Index(out, `"calls":200`), strings.Index(out, `"calls":240`)
	if first < 0 || second < first || last < second {
		t.Errorf("wrong order: %s", out)
	}
	// too many holds in the first step: the bigger ones are never sent
	f = &fakeApi{limit: 4}
	_, err = run(f, func(c *Check) error { return c.Burst(context.Background(), 2, 120) })
	if !errors.Is(err, ErrStop) || len(f.held) != 0 || f.calls > 50 {
		t.Errorf("err %v, %d holds left, %d calls", err, len(f.held), f.calls)
	}
}

func TestBurst(t *testing.T) {
	f := &fakeApi{limit: 3}
	out, err := run(f, func(c *Check) error { return c.Burst(context.Background(), 2, 20) })
	if err != nil || len(f.held) != 0 {
		t.Fatalf("err %v, %d holds left", err, len(f.held))
	}
	if f.calls != 2*2*40 || strings.Count(out, `"calls":40`) != 4 || strings.Count(out, "hold1Ms") != 4 {
		t.Errorf("%d calls, log %s", f.calls, out)
	}
}

func TestItStopsAndGivesEverythingBack(t *testing.T) {
	tests := map[string]func(*Check) error{
		"limit": func(c *Check) error { return c.Limit(context.Background()) },
		"burst": func(c *Check) error { return c.Burst(context.Background(), 5, 20) },
	}
	for name, test := range tests {
		for _, say := range []string{"Service blocked", "timeout", "429", "Not enough seat for onward trip."} {
			f := &fakeApi{limit: 3, say: say, sayAfter: 2}
			out, err := run(f, test)
			if !errors.Is(err, ErrStop) || len(f.held) != 0 {
				t.Errorf("%s, %s: err %v, %d holds left", name, say, err, len(f.held))
			}
			if name == "burst" && f.calls > 40 {
				t.Errorf("%s: went on for %d calls", say, f.calls)
			}
			if say == "timeout" && !strings.Contains(out, "HOLDS MAY BE LEFT") {
				t.Errorf("%s: no warning about calls without an answer", name)
			}
		}
	}
}

func TestLastSeat(t *testing.T) {
	defer func(d time.Duration) { SeatWait = d }(SeatWait)
	SeatWait = 100 * time.Millisecond
	for name, tc := range map[string]struct {
		free   int64
		hidden bool // a cancelled seat never shows again
		rounds int
		err    string
	}{
		"three rounds":             {free: 1, rounds: 3},
		"two free seats":           {free: 2, err: "want exactly 1"},
		"the seat stays invisible": {free: 1, hidden: true, err: "did not come back"},
	} {
		f := &fakeApi{limit: 1}
		wasHeld := false
		seats := func(context.Context) (int64, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			wasHeld = wasHeld || len(f.held) > 0
			if tc.hidden && wasHeld {
				return 0, nil
			}
			return tc.free - int64(len(f.held)), nil
		}
		out, err := run(f, func(c *Check) error { return c.LastSeat(context.Background(), max(tc.rounds, 1), seats) })
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: err %v, want '%s'", name, err, tc.err)
		}
		if len(f.held) != 0 {
			t.Errorf("%s: %d holds left", name, len(f.held))
		}
		if n := strings.Count(out, `"weGotIt":true`); n != tc.rounds {
			t.Errorf("%s: got the seat %d times, want %d: %s", name, n, tc.rounds, out)
		}
	}
}

func TestAStopSignalGivesEverythingBack(t *testing.T) {
	f := &fakeApi{limit: 3, failCancels: 3}
	ctx, cancel := context.WithCancel(context.Background())
	_, err := run(f, func(c *Check) error {
		c.pauses.Between = time.Hour
		c.pauses.Step = time.Hour
		time.AfterFunc(20*time.Millisecond, cancel)
		return c.Limit(ctx)
	})
	if !errors.Is(err, context.Canceled) || len(f.held) != 0 || f.calls == 0 {
		t.Errorf("err %v, %d holds left, %d calls", err, len(f.held), f.calls)
	}
}

func TestAHoldThatCannotBeGivenBackIsReported(t *testing.T) {
	f := &fakeApi{limit: 3, failCancels: 1 << 20}
	out, err := run(f, func(c *Check) error { return c.Limit(context.Background()) })
	if !errors.Is(err, ErrStop) || !strings.Contains(out, `"notGivenBack":3`) {
		t.Errorf("err %v, log %s", err, out)
	}
}
