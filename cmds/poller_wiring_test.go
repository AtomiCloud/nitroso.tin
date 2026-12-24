package cmds

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/lib/pool"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// a test-only key, built from pieces so no secret scanner mistakes it for a real one
var wiringKey = strings.Repeat("0123", 8)

type wiring struct {
	state *State
	main  *miniredis.Miniredis
	live  *miniredis.Miniredis
}

func newWiring(t *testing.T, seal, skipDead bool) *wiring {
	t.Helper()
	l := zerolog.Nop()
	w := &wiring{main: miniredis.RunT(t), live: miniredis.RunT(t)}
	cfg := config.RootConfig{}
	cfg.Encryptor.Key = wiringKey
	cfg.Pool.Key = "ktmb:pool"
	cfg.Poller.SealSessions = seal
	cfg.Poller.SkipDeadSessions = skipDead
	w.state = &State{Config: cfg, Logger: &l}
	return w
}

func (w *wiring) redises() (*otelredis.OtelRedis, *otelredis.OtelRedis) {
	return &otelredis.OtelRedis{Client: redis.NewClient(&redis.Options{Addr: w.main.Addr()})},
		&otelredis.OtelRedis{Client: redis.NewClient(&redis.Options{Addr: w.live.Addr()})}
}

// seed puts two accounts in the pool and marks the first one's session dead in the live redis.
func (w *wiring) seed(t *testing.T) (deadID, aliveID string) {
	t.Helper()
	l := zerolog.Nop()
	enc := encryptor.NewSymEncryptor[string](wiringKey, &l)
	var ids []string
	for _, email := range []string{"a@example.test", "b@example.test"} {
		sealed, err := enc.Encrypt("token-of-" + email)
		if err != nil {
			t.Fatal(err)
		}
		w.main.HSet("ktmb:pool", email, sealed)
		a := pool.Account{ID: pool.AccountID(email), Fp: pool.SessionFp(sealed), Sealed: sealed}
		ids = append(ids, a.ID)
		if len(ids) == 1 {
			w.live.Set(pool.DeadKey(a), "x")
		}
	}
	return ids[0], ids[1]
}

func pickMany(t *testing.T, p *pool.Pool, n int) map[string]int {
	t.Helper()
	got := map[string]int{}
	for i := 0; i < n; i++ {
		a, err := p.PickAccount(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got[a.ID]++
	}
	return got
}

func TestSkipDeadSessionsIsBehindItsSwitch(t *testing.T) {
	on := newWiring(t, false, true)
	dead, alive := on.seed(t)
	m, l := on.redises()
	got := pickMany(t, newTokenPool(on.state, m, l), 40)
	if got[dead] != 0 || got[alive] != 40 {
		t.Fatalf("switch on: the dead account must be skipped, got %v", got)
	}

	off := newWiring(t, false, false)
	dead, _ = off.seed(t)
	m, l = off.redises()
	if got := pickMany(t, newTokenPool(off.state, m, l), 200); got[dead] == 0 {
		t.Fatalf("switch off (the default): nothing is skipped, got %v", got)
	}
}

func TestSealSessionsSwitchReachesTheJobCreator(t *testing.T) {
	for _, seal := range []bool{true, false} {
		w := newWiring(t, seal, false)
		w.seed(t)
		m, l := w.redises()
		p := newTokenPool(w.state, m, l)
		h := newHeliumJobCreator(w.state, nil, "pod", "uid", p)
		acct, err := p.PickAccount(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		s, err := h.PollSetting(acct, 10)
		if err != nil {
			t.Fatal(err)
		}
		if seal && (s.Token != "" || s.Sealed != acct.Sealed || s.Account != acct.ID) {
			t.Fatalf("switch on: sealed session and id, no token, got %+v", s)
		}
		if !seal && (!strings.HasPrefix(s.Token, "token-of-") || s.Sealed != "" || s.Account != "" || s.AccountFp != "") {
			t.Fatalf("switch off: the plain token only, got %+v", s)
		}
	}
}

// The poller never reads the enricher's or the buyer's settings (the placeholder email and contact
// number of a rewritten settings.yaml must not matter to it): whatever those hold, nothing of them
// reaches a pollee Job.
func TestPollerJobHoldsNothingOfEnricherOrBuyerSettings(t *testing.T) {
	w := newWiring(t, true, true)
	w.state.Config.Enricher.Email = "canary-enricher@example.invalid"
	w.state.Config.Enricher.Password = "canary-enricher-password"
	w.state.Config.Buyer.ContactNumber = "canary-contact"
	w.seed(t)
	m, l := w.redises()
	p := newTokenPool(w.state, m, l)
	h := newHeliumJobCreator(w.state, nil, "pod", "uid", p)
	acct, err := p.PickAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s, err := h.PollSetting(acct, 10)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, canary := range []string{"canary-enricher", "canary-contact"} {
		if strings.Contains(string(b), canary) {
			t.Fatalf("the poller used %q", canary)
		}
	}
}
