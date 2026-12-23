package reserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// Wins is the shared list of seats the reservers just won, per train. The new
// engine uses it to stop the tries of every pod once each booking has a seat, and
// to give a spare seat back to KTMB at once.
//
// A win counts in a reserver only until that reserver gets its next demand
// message, whatever changed in it: the new demand may no longer hold the booking
// that got this seat. So the buyer does not have to report anything.
//
// The rule behind it: count too little rather than too much. Too little is one
// try too many, and the buyer gives the extra seat back, as before. Too much
// could give back a seat that a customer still needs.
type Wins struct {
	rds    *redis.Client
	logger *zerolog.Logger

	mu sync.Mutex
	// trains with a win in the last winTTL. Any other train is never looked up, so
	// the first burst for a freed seat costs no Redis call.
	trains map[string]*trainWins
	// demandAt is when this reserver got its last demand (unix ms)
	demandAt atomic.Int64
	// downUntil: after a failed call nobody asks again for a moment (unix ms)
	downUntil atomic.Int64
}

// trainWins has its own lock: a slow lookup for one train never delays another
type trainWins struct {
	mu     sync.Mutex
	until  time.Time
	readAt time.Time
	open   int
}

const (
	winsPrefix = "reserver:wins:"
	winsEvents = "reserver:wins"
	// winTTL outlives every try of a burst; it also ends the count of a win whose pod died
	winTTL = 20 * time.Second
	// winsTimeout bounds every call: a slow Redis must never hold back a try
	winsTimeout = 100 * time.Millisecond
	// winsPause is how long everybody goes on without the list after a failed call
	winsPause = time.Second
	// winsReadFresh lets the many tries of one burst share a lookup
	winsReadFresh = 20 * time.Millisecond
)

// addWinScript counts the open wins and lists the new one only when it is needed, in one
// step: a spare seat is never on the list, not even for a moment. 0 = spare.
var addWinScript = redis.NewScript(`
if redis.call('ZCOUNT', KEYS[1], '(' .. ARGV[1], '+inf') >= tonumber(ARGV[2]) then
  return 0
end
redis.call('ZADD', KEYS[1], ARGV[3], ARGV[4])
redis.call('PEXPIRE', KEYS[1], ARGV[5])
redis.call('PUBLISH', ARGV[6], ARGV[7])
return 1`)

// NewWins opens its own connection to the server of base, with short time
// limits: the shared client waits seconds for a Redis that hangs.
func NewWins(base *redis.Client, logger *zerolog.Logger) *Wins {
	o := *base.Options()
	o.DialTimeout, o.ReadTimeout, o.WriteTimeout, o.PoolTimeout = winsTimeout, winsTimeout, winsTimeout, winsTimeout
	o.ContextTimeoutEnabled = true
	o.MaxRetries = -1
	o.Dialer = nil // the one of base keeps the long limit, and a TLS connect listens only to that
	return &Wins{rds: redis.NewClient(&o), logger: logger, trains: map[string]*trainWins{}}
}

// LogConnectTime logs how long a new connection to the main Redis takes: connect, TLS,
// login and one PING, three times. The new engine allows winsTimeout for that, so the
// numbers must be known before it is turned on.
func LogConnectTime(ctx context.Context, base *redis.Client, logger *zerolog.Logger) {
	ms := make([]float64, 0, 3)
	for i := 0; i < 3; i++ {
		o := *base.Options()
		o.Dialer, o.PoolSize, o.MinIdleConns, o.MaxRetries = nil, 1, 0, -1
		o.DialTimeout, o.ReadTimeout, o.WriteTimeout = 5*time.Second, 5*time.Second, 5*time.Second
		c := redis.NewClient(&o)
		start := time.Now()
		err := c.Ping(ctx).Err()
		took := time.Since(start)
		_ = c.Close()
		if err != nil {
			// not the error itself: it can name the server
			logger.Warn().Int64("ms", took.Milliseconds()).Msg("Main Redis connect time: no answer")
			return
		}
		ms = append(ms, float64(took.Microseconds())/1000)
	}
	logger.Info().Floats64("ms", ms).Int64("limitMs", winsTimeout.Milliseconds()).Msg("Main Redis connect time")
}

func (w *Wins) Close() error { return w.rds.Close() }

func slotKey(direction, date, t string) string { return fmt.Sprintf("%s:%s:%s", direction, date, t) }

// winID is a stable id for a hold that does not reveal its KTMB token
func winID(bookingData string) string {
	sum := sha256.Sum256([]byte(bookingData))
	return hex.EncodeToString(sum[:16])
}

func bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), winsTimeout)
}

// failed logs a failed call and makes everybody go on without the list for a moment
func (w *Wins) failed(ctx context.Context, err error, slot, what string) {
	w.downUntil.Store(time.Now().Add(winsPause).UnixMilli())
	w.logger.Warn().Ctx(ctx).Err(err).Str("slot", slot).Msg("Shared wins: " + what + ", going on without the list")
}

func (w *Wins) down() bool { return time.Now().UnixMilli() < w.downUntil.Load() }

// since is the moment after which a win counts
func (w *Wins) since(now time.Time) int64 {
	return max(w.demandAt.Load(), now.Add(-winTTL).UnixMilli())
}

// AddIfNeeded lists a new win, unless the open wins already cover the demand. Only
// then it returns false: the seat is spare. When Redis cannot answer, the seat
// counts as needed.
func (w *Wins) AddIfNeeded(ctx context.Context, slot, bookingData string, demand int) bool {
	if w.down() {
		return true
	}
	cctx, cancel := bounded(ctx)
	defer cancel()
	now := time.Now()
	needed, err := addWinScript.Run(cctx, w.rds, []string{winsPrefix + slot},
		w.since(now), demand, now.UnixMilli(), winID(bookingData), winTTL.Milliseconds(), winsEvents, slot).Bool()
	if err != nil {
		w.failed(ctx, err, slot, "could not record a win")
		return true
	}
	w.watch(slot)
	return needed
}

// Drop takes a win off the list: its seat never reached the buyer
func (w *Wins) Drop(ctx context.Context, slot, bookingData string) {
	cctx, cancel := bounded(ctx)
	defer cancel()
	if err := w.rds.ZRem(cctx, winsPrefix+slot, winID(bookingData)).Err(); err != nil {
		w.failed(ctx, err, slot, "could not take a win off")
	}
}

// Open returns how many wins of the train still count against the demand
func (w *Wins) Open(ctx context.Context, slot string) int {
	w.mu.Lock()
	train := w.trains[slot]
	w.mu.Unlock()
	if train == nil || w.down() {
		return 0
	}
	train.mu.Lock()
	defer train.mu.Unlock()
	now := time.Now()
	if now.After(train.until) {
		return 0
	}
	if now.Sub(train.readAt) < winsReadFresh {
		return train.open
	}
	cctx, cancel := bounded(ctx)
	defer cancel()
	open, err := w.rds.ZCount(cctx, winsPrefix+slot, fmt.Sprintf("(%d", w.since(now)), "+inf").Result()
	if err != nil {
		w.failed(ctx, err, slot, "could not read them")
		open = 0
	}
	train.open, train.readAt = int(open), time.Now()
	return train.open
}

// NewDemand stops every win so far from counting in this reserver. Call it BEFORE
// the new demand is used.
func (w *Wins) NewDemand() {
	w.demandAt.Store(time.Now().UnixMilli())
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, train := range w.trains {
		train.mu.Lock()
		train.readAt = time.Time{}
		train.mu.Unlock()
	}
}

// Listen follows the wins of the other reservers until ctx ends
func (w *Wins) Listen(ctx context.Context) {
	sub := w.rds.Subscribe(ctx, winsEvents)
	defer sub.Close()
	messages := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case m, ok := <-messages:
			if !ok {
				return
			}
			w.watch(strings.TrimSpace(m.Payload))
		}
	}
}

// watch makes Open look the train up, for as long as a win can count
func (w *Wins) watch(slot string) {
	w.mu.Lock()
	train := w.trains[slot]
	if train == nil {
		train = &trainWins{}
		w.trains[slot] = train
	}
	w.mu.Unlock()
	train.mu.Lock()
	defer train.mu.Unlock()
	train.until, train.readAt = time.Now().Add(winTTL), time.Time{}
}
