package pool

import (
	"context"
	"strings"
	"testing"

	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// a test-only key, built from pieces so no secret scanner mistakes it for a real one
var testKey = strings.Repeat("0123", 8)

type harness struct {
	t    *testing.T
	main *miniredis.Miniredis
	live *miniredis.Miniredis
	pool *Pool
	enc  encryptor.Encryptor[string]
}

// newHarness builds a pool over an in-memory "main" redis (the hash) and an in-memory "live"
// redis (the dead-session markers). No real redis, no KTMB.
func newHarness(t *testing.T, health bool) *harness {
	t.Helper()
	l := zerolog.Nop()
	h := &harness{t: t, main: miniredis.RunT(t), live: miniredis.RunT(t)}
	h.enc = encryptor.NewSymEncryptor[string](testKey, &l)
	mainR := &otelredis.OtelRedis{Client: redis.NewClient(&redis.Options{Addr: h.main.Addr()})}
	p := New(nil, mainR, &l, "ktmb:pool", h.enc, nil)
	if health {
		p.WithHealth(&otelredis.OtelRedis{Client: redis.NewClient(&redis.Options{Addr: h.live.Addr()})})
	}
	h.pool = &p
	return h
}

// add puts an account in the pool the way the loginer does: field = email, value = sealed token.
func (h *harness) add(email, token string) Account {
	h.t.Helper()
	sealed, err := h.enc.Encrypt(token)
	if err != nil {
		h.t.Fatal(err)
	}
	h.main.HSet("ktmb:pool", email, sealed)
	return Account{ID: AccountID(email), Fp: SessionFp(sealed), Sealed: sealed}
}

func (h *harness) markDead(a Account) { h.live.Set(DeadKey(a), "2026-12-24T00:00:00Z") }

// picks calls PickAccount n times, walking the index through every healthy account.
func (h *harness) picks(n int) map[string]int {
	h.t.Helper()
	got := map[string]int{}
	i := 0
	h.pool.intn = func(m int) int { i++; return i % m }
	for k := 0; k < n; k++ {
		a, err := h.pool.PickAccount(context.Background())
		if err != nil {
			h.t.Fatal(err)
		}
		got[a.ID]++
	}
	return got
}

func TestAccountCarriesNoEmailAndNoPlainToken(t *testing.T) {
	h := newHarness(t, false)
	a := h.add("pool-one@example.test", "plain-token-one")
	got, err := h.pool.PickAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != a {
		t.Fatalf("got %+v want %+v", got, a)
	}
	if len(got.ID) != 12 || len(got.Fp) != 8 {
		t.Fatalf("id and fingerprint are short hashes, got %q %q", got.ID, got.Fp)
	}
	all := got.ID + got.Fp + got.Sealed
	for _, secret := range []string{"pool-one@example.test", "plain-token-one", testKey} {
		if strings.Contains(all, secret) {
			t.Fatalf("account leaks %q", secret)
		}
	}
	// the sealed text opens with the key, as helium will do
	if tok, err := h.pool.Open(got); err != nil || tok != "plain-token-one" {
		t.Fatalf("Open gave %q %v", tok, err)
	}
}

func TestEmptyPoolIsAnError(t *testing.T) {
	h := newHarness(t, true)
	if _, err := h.pool.PickAccount(context.Background()); err == nil {
		t.Fatal("an empty pool must be an error")
	}
}

func TestDeadSessionsAreSkipped(t *testing.T) {
	h := newHarness(t, true)
	a := h.add("a@example.test", "tok-a")
	b := h.add("b@example.test", "tok-b")
	c := h.add("c@example.test", "tok-c")
	h.markDead(b)

	got := h.picks(30)
	if got[b.ID] != 0 {
		t.Fatalf("dead account was picked %d times", got[b.ID])
	}
	if got[a.ID] == 0 || got[c.ID] == 0 {
		t.Fatalf("both healthy accounts must be used, got %v", got)
	}
}

func TestMarkOfAnOldSessionDoesNotHideTheNewLogin(t *testing.T) {
	h := newHarness(t, true)
	a := h.add("a@example.test", "tok-a")
	other := h.add("b@example.test", "tok-b")
	h.markDead(a)
	if got := h.picks(10); got[a.ID] != 0 {
		t.Fatalf("the dead session was picked: %v", got)
	}
	// the owner logs the account in again: a new session, so a new fingerprint
	fresh := h.add("a@example.test", "tok-a-new")
	if fresh.ID != a.ID || fresh.Fp == a.Fp {
		t.Fatalf("a new session keeps the id and changes the fingerprint")
	}
	got := h.picks(10)
	if got[fresh.ID] == 0 || got[other.ID] == 0 {
		t.Fatalf("the re-logged account is picked again at once, got %v", got)
	}
}

func TestAllDeadStillPicksOne(t *testing.T) {
	h := newHarness(t, true)
	a := h.add("a@example.test", "tok-a")
	b := h.add("b@example.test", "tok-b")
	h.markDead(a)
	h.markDead(b)
	got := h.picks(10)
	if got[a.ID]+got[b.ID] != 10 {
		t.Fatalf("polling goes on with a wrong mark, got %v", got)
	}
}

func TestUnreadableMarkersMeanEveryAccountIsHealthy(t *testing.T) {
	h := newHarness(t, true)
	a := h.add("a@example.test", "tok-a")
	h.markDead(a)
	h.live.Close() // the live redis goes away
	got, err := h.pool.PickAccount(context.Background())
	if err != nil || got.ID != a.ID {
		t.Fatalf("a failing health check must not stop the picks: %+v %v", got, err)
	}
}

func TestNoHealthCheckPicksEveryone(t *testing.T) {
	h := newHarness(t, false)
	a := h.add("a@example.test", "tok-a")
	h.markDead(a) // nobody reads the markers
	if got := h.picks(3); got[a.ID] != 3 {
		t.Fatalf("got %v", got)
	}
}

func TestPickKeepsGivingThePlainTokenForTheOldWay(t *testing.T) {
	h := newHarness(t, true)
	h.add("a@example.test", "tok-a")
	tok, err := h.pool.Pick(context.Background())
	if err != nil || tok != "tok-a" {
		t.Fatalf("got %q %v", tok, err)
	}
}
