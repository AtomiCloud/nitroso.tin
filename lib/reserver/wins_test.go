package reserver

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/enricher"
	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/AtomiCloud/nitroso-tin/system/telemetry"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

const (
	testDir  = "JToW"
	testDate = "04-01-2027"
	testTime = "07:30:00"
	testSlot = "JToW:04-01-2027:07:30:00"
	tries    = 10 // parallel tries per seat in these tests
)

// fakeKtmb hands out `seats` holds; every other Reserve is refused after a pause,
// like a KTMB that is busy with the first ones.
type fakeKtmb struct {
	*httptest.Server
	mu         sync.Mutex
	seats      int
	refuseAll  time.Duration
	reserves   int
	held       []string
	cancelled  []string
	failCancel bool
	onCancel   func() // runs before a cancel is answered
}

func newFakeKtmb(t *testing.T, seats int) *fakeKtmb {
	f := &fakeKtmb{seats: seats, refuseAll: 60 * time.Millisecond}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			BookingData string `json:"bookingData"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.HasSuffix(r.URL.Path, "/Cancel") {
			if f.onCancel != nil {
				f.onCancel()
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.failCancel {
				_, _ = w.Write([]byte(`{"status":false,"messages":["try later"]}`))
				return
			}
			f.cancelled = append(f.cancelled, body.BookingData)
			_, _ = w.Write([]byte(`{"status":true}`))
			return
		}
		f.mu.Lock()
		f.reserves++
		if len(f.held) < f.seats {
			hold := "hold-" + string(rune('a'+len(f.held)))
			f.held = append(f.held, hold)
			f.mu.Unlock()
			_, _ = w.Write([]byte(`{"status":true,"data":{"bookingData":"` + hold + `"}}`))
			return
		}
		f.mu.Unlock()
		time.Sleep(f.refuseAll)
		_, _ = w.Write([]byte(`{"status":false,"messages":["You have exceeded maximum booking session. Please complete your pending bookings. (3)"]}`))
	}))
	t.Cleanup(f.Server.Close)
	return f
}

func (f *fakeKtmb) counts() (reserves, held, cancelled int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reserves, len(f.held), len(f.cancelled)
}

type rig struct {
	client *Client
	diffs  chan Diff
	counts chan Count
	wins   *Wins
}

func demandOf(n int) Count { return Count{testDir: {testDate: {testTime: n}}} }

// startReserver runs the real loop of one reserver; shared = with the new engine
func startReserver(t *testing.T, k *fakeKtmb, mr *miniredis.Miniredis, demand int, shared bool) *rig {
	t.Helper()
	return startReserverWith(t, k, mr, demand, shared, config.ReserverConfig{StopAfterWin: true})
}

func startReserverWith(t *testing.T, k *fakeKtmb, mr *miniredis.Miniredis, demand int, shared bool, engine config.ReserverConfig) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	logger := zerolog.New(&reserverLog)
	rds := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rds.Close() })
	r := &rig{diffs: make(chan Diff), counts: make(chan Count)}
	logins := make(chan LoginStore)
	noon := time.FixedZone("noon", (12-time.Now().UTC().Hour())*3600) // never in KTMB's maintenance hour
	r.client = New(ktmb.New(k.URL, k.URL, "sig", &logger, nil, ktmb.WarmConfig{}), &logger,
		&otelredis.OtelRedis{Client: rds}, &otelredis.OtelRedis{Client: rds},
		encryptor.NewSymEncryptor[ReserveDto]("12345678901234567890123456789012", &logger),
		config.ReserverConfig{NormalConcurrency: tries, NormalAttempts: 3}, config.StreamConfig{Reserver: "reserver"},
		"app", &telemetry.OtelConfigurator{}, "test", noon, logins, r.counts, r.diffs)
	listeners := mr.PubSubNumSub(winsEvents)[winsEvents]
	if shared {
		r.wins = NewWins(rds, &logger)
		t.Cleanup(func() { _ = r.wins.Close() })
		if err := r.client.WithWins(r.wins, engine); err != nil {
			t.Fatal(err)
		}
		go r.wins.Listen(ctx)
	}
	go func() { _ = r.client.Start(ctx) }()
	find := enricher.FindStore{testDir: {testDate: {testTime: {SearchData: "s", TripData: "t"}}}}
	logins <- LoginStore{UserData: "user", Find: find}
	r.counts <- demandOf(demand)
	if shared {
		eventually(t, "the reserver listens", func() bool { return mr.PubSubNumSub(winsEvents)[winsEvents] > listeners })
	}
	return r
}

func (r *rig) freed(seats int) {
	r.diffs <- Diff{Direction: testDir, Date: testDate, Time: strings.TrimSuffix(testTime, ":00"), Delta: DiffData{Count: seats, Delta: seats}}
}

func (r *rig) reserve() error {
	return r.client.reserve(context.Background(), r.client.arm(time.Now()), testDir, testDate, testTime, "user", "s", "t")
}

// demand sends a new count and returns once the reserver uses it
func (r *rig) demand(n int) {
	r.counts <- demandOf(n)
	r.counts <- demandOf(n) // taken only after the first one is done
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting until %s", what)
}

// settled waits until KTMB has had no new call for longer than one try takes
func settled(t *testing.T, k *fakeKtmb) {
	t.Helper()
	last, since := -1, time.Now()
	eventually(t, "the tries end", func() bool {
		if n, _, _ := k.counts(); n != last {
			last, since = n, time.Now()
		}
		return time.Since(since) > 400*time.Millisecond
	})
}

func queued(mr *miniredis.Miniredis) int {
	items, _ := mr.List("reserver")
	return len(items)
}

func TestAWinStopsTheTriesOfEveryPod(t *testing.T) {
	for name, tc := range map[string]struct {
		shared   bool
		min, max int
	}{
		// 1 win + 9 stopped after their first try; the other pod never hears of it: 10 x 3
		"old: the other pod tries on": {shared: false, min: 3*tries + 1, max: 6 * tries},
		// 20, plus a few when a busy machine is slow to answer. Never fewer: the first burst stays whole
		"new: only the first burst is sent": {shared: true, min: tries + 1, max: 3 * tries},
	} {
		t.Run(name, func(t *testing.T) {
			mr, k := miniredis.RunT(t), newFakeKtmb(t, 1)
			a, b := startReserver(t, k, mr, 1, tc.shared), startReserver(t, k, mr, 1, tc.shared)

			a.freed(1)
			b.freed(1)
			eventually(t, "a seat is held", func() bool { _, held, _ := k.counts(); return held == 1 })
			settled(t, k)

			reserves, _, cancelled := k.counts()
			if reserves < tc.min || reserves > tc.max {
				t.Errorf("KTMB got %d Reserve calls, want %d to %d", reserves, tc.min, tc.max)
			}
			if queued(mr) != 1 || cancelled != 0 {
				t.Errorf("want the one seat with the buyer and none given back, got %d queued, %d cancelled", queued(mr), cancelled)
			}
		})
	}
}

// The control group of the experiment: stopAfterWin is on, but this pod runs the old engine.
func TestAnOldPodInTheExperimentWorksAsToday(t *testing.T) {
	mr, k := miniredis.RunT(t), newFakeKtmb(t, 1)
	r := startReserverWith(t, k, mr, 1, true,
		config.ReserverConfig{Group: "r-0", StopAfterWin: true, Experiment: config.ExperimentConfig{NewPods: []string{"r-6"}}})
	// another pod has won the only needed seat
	if !NewWins(redis.NewClient(&redis.Options{Addr: mr.Addr()}), r.client.logger).AddIfNeeded(context.Background(), testSlot, "other", 1) {
		t.Fatal("the first win counts as spare")
	}
	eventually(t, "the pod knows of the win", func() bool { return r.wins.Open(context.Background(), testSlot) == 1 })
	if r.client.enough(context.Background(), armOld, testDir, testDate, testTime) {
		t.Error("the old engine stops after a win")
	}
	if err := r.reserve(); err != nil {
		t.Fatal(err)
	}
	if _, _, cancelled := k.counts(); cancelled != 0 {
		t.Error("the old engine gave a seat back")
	}
}

// The burst before the first win is the same in both engines.
func TestTheFirstBurstIsWholeInBothEngines(t *testing.T) {
	for _, shared := range []bool{false, true} {
		mr, k := miniredis.RunT(t), newFakeKtmb(t, 0)
		r := startReserver(t, k, mr, 1, shared)
		r.freed(1)
		settled(t, k)
		if reserves, _, _ := k.counts(); reserves != 3*tries {
			t.Errorf("new engine %v: %d Reserve calls without a win, want %d", shared, reserves, 3*tries)
		}
	}
}

// A second seat change within 600 ms is skipped by the old engine only.
func TestTheNewEngineSkipsNoSeatChange(t *testing.T) {
	for shared, want := range map[bool]int{false: 3 * tries, true: 6 * tries} {
		mr, k := miniredis.RunT(t), newFakeKtmb(t, 0)
		r := startReserver(t, k, mr, 1, shared)
		r.freed(1)
		r.freed(1)
		settled(t, k)
		if reserves, _, _ := k.counts(); reserves != want {
			t.Errorf("new engine %v: %d Reserve calls, want %d", shared, reserves, want)
		}
	}
}

func TestASeatTooManyIsGivenBackAtOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		shared                    bool
		demand, seats             int
		failCancel                bool
		wantQueued, wantCancelled int
	}{
		"new: 1 needed, 2 won":                     {shared: true, demand: 1, seats: 2, wantQueued: 1, wantCancelled: 1},
		"new: 2 needed, 2 won":                     {shared: true, demand: 2, seats: 2, wantQueued: 2, wantCancelled: 0},
		"new: 2 needed, 4 won":                     {shared: true, demand: 2, seats: 4, wantQueued: 2, wantCancelled: 2},
		"new: KTMB refuses the cancel, buyer does": {shared: true, demand: 1, seats: 2, failCancel: true, wantQueued: 2, wantCancelled: 0},
		"old: the buyer gives it back":             {shared: false, demand: 1, seats: 2, wantQueued: 2, wantCancelled: 0},
	} {
		t.Run(name, func(t *testing.T) {
			mr, k := miniredis.RunT(t), newFakeKtmb(t, 0)
			k.failCancel = tc.failCancel
			r := startReserver(t, k, mr, tc.demand, tc.shared)
			k.mu.Lock()
			k.seats = tc.seats
			k.mu.Unlock()

			// the wins land at the same moment, after every try was already sent
			var wg sync.WaitGroup
			for i := 0; i < tc.seats; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_ = r.reserve()
				}()
			}
			wg.Wait()

			_, _, cancelled := k.counts()
			if queued(mr) != tc.wantQueued || cancelled != tc.wantCancelled {
				t.Errorf("got %d queued, %d given back; want %d and %d", queued(mr), cancelled, tc.wantQueued, tc.wantCancelled)
			}
		})
	}
}

// The dangerous mistake is to give back a seat a customer still needs. Whatever goes
// wrong, the seat for a booking that needs one is kept.
func TestANeededSeatIsAlwaysKept(t *testing.T) {
	for name, tc := range map[string]struct {
		demand int
		before func(t *testing.T, mr *miniredis.Miniredis, k *fakeKtmb, r *rig)
	}{
		"the first of two seats was bought": {demand: 2, before: func(t *testing.T, _ *miniredis.Miniredis, _ *fakeKtmb, r *rig) {
			_ = r.reserve()
			r.demand(1)
		}},
		"one booking is bought and another one made between two counts": {demand: 1, before: func(t *testing.T, _ *miniredis.Miniredis, _ *fakeKtmb, r *rig) {
			_ = r.reserve()
			r.demand(1)
		}},
		"the first win never reached the queue": {demand: 1, before: func(t *testing.T, _ *miniredis.Miniredis, _ *fakeKtmb, r *rig) {
			broken := miniredis.RunT(t)
			broken.SetError("down")
			good := r.client.streamRedis
			r.client.streamRedis = &otelredis.OtelRedis{Client: redis.NewClient(&redis.Options{Addr: broken.Addr(), MaxRetries: -1})}
			if err := r.reserve(); err == nil {
				t.Error("the push must fail in this case")
			}
			r.client.streamRedis = good
		}},
		"a spare seat is still being cancelled": {demand: 1, before: func(t *testing.T, _ *miniredis.Miniredis, k *fakeKtmb, r *rig) {
			_ = r.reserve()
			started, release := make(chan struct{}), make(chan struct{})
			k.onCancel = func() { close(started); <-release }
			go func() { _ = r.reserve() }()
			t.Cleanup(func() { close(release) })
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("the spare seat was not given back")
			}
			r.demand(2)
		}},
		"KTMB cancels a spare seat but the answer is lost": {demand: 1, before: func(t *testing.T, _ *miniredis.Miniredis, k *fakeKtmb, r *rig) {
			_ = r.reserve()
			k.onCancel = func() { panic(http.ErrAbortHandler) }
			_ = r.reserve()
			r.demand(2)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			mr, k := miniredis.RunT(t), newFakeKtmb(t, 9)
			r := startReserver(t, k, mr, tc.demand, true)
			tc.before(t, mr, k, r)
			before := queued(mr)

			if err := r.reserve(); err != nil {
				t.Errorf("a needed seat was not kept: %v", err)
			}
			if queued(mr) != before+1 {
				t.Errorf("the needed seat is not with the buyer")
			}
		})
	}
}

func TestTheConnectTimeIsLogged(t *testing.T) {
	mr := miniredis.RunT(t)
	log := func(addr string) string {
		var out bytes.Buffer
		logger := zerolog.New(&out)
		c := redis.NewClient(&redis.Options{Addr: addr})
		defer c.Close()
		LogConnectTime(context.Background(), c, &logger)
		return out.String()
	}
	if got := log(mr.Addr()); !strings.Contains(got, "\"ms\":[") || !strings.Contains(got, "\"limitMs\":100") {
		t.Errorf("log: %s", got)
	}
	addr := mr.Addr()
	mr.Close()
	if got := log(addr); !strings.Contains(got, "no answer") || strings.Contains(got, addr) {
		t.Errorf("log without a server: %s", got)
	}
}

func TestWins(t *testing.T) {
	ctx, logger := context.Background(), zerolog.Nop()
	setup := func(t *testing.T) (*miniredis.Miniredis, *Wins) {
		mr := miniredis.RunT(t)
		w := NewWins(redis.NewClient(&redis.Options{Addr: mr.Addr()}), &logger)
		t.Cleanup(func() { _ = w.Close() })
		return mr, w
	}
	open := func(w *Wins) int {
		time.Sleep(2 * winsReadFresh) // past the shared lookup
		return w.Open(ctx, testSlot)
	}

	t.Run("a win counts once, until the next demand or a Drop", func(t *testing.T) {
		_, w := setup(t)
		for _, id := range []string{"a", "a", "b", "c"} {
			w.AddIfNeeded(ctx, testSlot, id, 9)
		}
		w.Drop(ctx, testSlot, "c")
		if n := open(w); n != 2 {
			t.Errorf("Open = %d, want 2", n)
		}
		time.Sleep(2 * time.Millisecond) // the clock counts whole ms
		w.NewDemand()
		if n := w.Open(ctx, testSlot); n != 0 {
			t.Errorf("after a new demand: Open = %d, want 0", n)
		}
		if !w.AddIfNeeded(ctx, testSlot, "d", 1) {
			t.Error("after a new demand the seat is needed")
		}
	})
	t.Run("of many wins at once exactly the needed ones are kept, a spare is never listed", func(t *testing.T) {
		mr, w := setup(t)
		var kept atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				if w.AddIfNeeded(ctx, testSlot, id, 3) {
					kept.Add(1)
				}
			}(string(rune('a' + i)))
		}
		wg.Wait()
		listed, _ := mr.ZMembers(winsPrefix + testSlot)
		if n := kept.Load(); len(listed) != 3 || n < 3 {
			t.Errorf("%d kept, %d listed; want 3 and 3", n, len(listed))
		} else if n > 3 && w.downUntil.Load() == 0 { // a very busy machine may hit the time limit, and then a seat is kept
			t.Errorf("%d kept, want 3", n)
		}
	})
	t.Run("a win of a pod that died stops counting", func(t *testing.T) {
		mr, w := setup(t)
		w.AddIfNeeded(ctx, testSlot, "a", 9)
		if _, err := mr.ZAdd(winsPrefix+testSlot, float64(time.Now().Add(-winTTL-time.Second).UnixMilli()), winID("a")); err != nil {
			t.Fatal(err)
		}
		if n := open(w); n != 0 || !w.AddIfNeeded(ctx, testSlot, "b", 1) {
			t.Errorf("Open = %d, want 0 and the next seat needed", n)
		}
	})
	t.Run("no lookup for a train without a win", func(t *testing.T) {
		mr, w := setup(t)
		if n := w.Open(ctx, testSlot); n != 0 || mr.CommandCount() != 0 {
			t.Errorf("Open = %d with %d Redis commands, want 0 and 0", n, mr.CommandCount())
		}
	})
	t.Run("without Redis it behaves as before", func(t *testing.T) {
		mr, w := setup(t)
		w.AddIfNeeded(ctx, testSlot, "a", 9)
		mr.Close()
		if n := open(w); n != 0 {
			t.Errorf("Open = %d, want 0", n)
		}
		for _, state := range []string{"in the pause after a failed call", "when the call itself fails"} {
			if !w.AddIfNeeded(ctx, testSlot, "b", 1) {
				t.Errorf("%s no seat may look spare", state)
			}
			w.downUntil.Store(0)
		}
	})
	t.Run("a Redis that hangs costs one short wait, not one per try", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0") // accepts, never answers
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		for name, tlsConfig := range map[string]*tls.Config{"plain": nil, "TLS": {InsecureSkipVerify: true}} {
			w := NewWins(redis.NewClient(&redis.Options{Addr: ln.Addr().String(), TLSConfig: tlsConfig}), &logger)
			w.watch(testSlot)
			start := time.Now()
			for i := 0; i < 50; i++ {
				w.Open(ctx, testSlot)
				w.AddIfNeeded(ctx, testSlot, "a", 9)
			}
			if d := time.Since(start); d > 5*winsTimeout {
				t.Errorf("%s: 100 calls took %v", name, d)
			}
		}
	})
}
