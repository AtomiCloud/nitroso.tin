package buyer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/lib/walletlow"
	"github.com/AtomiCloud/nitroso-tin/lib/zinc"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// alertHarness is a buyer Client wired to a fake zinc (revert + the owner
// alert endpoint) and an in-memory redis.
type alertHarness struct {
	alerts      atomic.Int32
	alertStatus atomic.Int32 // answer of the alert endpoint
	mr          *miniredis.Miniredis
}

func (h *alertHarness) client(t *testing.T) *Client {
	t.Helper()
	if h.alertStatus.Load() == 0 {
		h.alertStatus.Store(http.StatusOK)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1.0/Ops/ktmb-wallet-low":
			h.alerts.Add(1)
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			if _, ok := b["firstRefusalAt"]; !ok {
				t.Errorf("alert body must carry firstRefusalAt, got %v", b)
			}
			w.WriteHeader(int(h.alertStatus.Load()))
			_, _ = w.Write([]byte(`{"recipients":2}`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusOK) // revert
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected zinc call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	zc, err := zinc.NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	h.mr = miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: h.mr.Addr()})
	l := zerolog.Nop()
	return &Client{
		zinc:      zc,
		logger:    &l,
		mainRedis: &otelredis.OtelRedis{Client: rc},
		buyerCfg:  config.BuyerConfig{ParkRetries: 2, WalletLowHoldMinutes: 30},
		releaseFn: func(_, _ string) error { return nil },
	}
}

func refuse(t *testing.T, c *Client) {
	t.Helper()
	if err := c.revert(context.Background(), revertId(t), latest, original); err != nil {
		t.Fatalf("revert must never error, got %v", err)
	}
}

func TestFirstRefusalEmailsOwnersOnce(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	refuse(t, c)
	if got := h.alerts.Load(); got != 1 {
		t.Fatalf("first refusal: %d alerts, want 1", got)
	}
	if !h.mr.Exists(walletlow.NotifiedKey) {
		t.Error("the episode must be marked notified")
	}
	if ttl := h.mr.TTL(walletlow.NotifiedKey); ttl != walletlow.NotifiedTTL {
		t.Errorf("notified TTL = %v, want the 7-day safety net", ttl)
	}
	for i := 0; i < 5; i++ {
		refuse(t, c)
	}
	if got := h.alerts.Load(); got != 1 {
		t.Errorf("more refusals in the same episode: %d alerts, want still 1", got)
	}
}

func TestSuccessThenRefusalNotifiesAgain(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	refuse(t, c)
	c.rearmWalletAlert(context.Background()) // a Pay worked
	if h.mr.Exists(walletlow.NotifiedKey) {
		t.Fatal("a working Pay must re-arm the alert")
	}
	refuse(t, c)
	if got := h.alerts.Load(); got != 2 {
		t.Errorf("refusal after a working Pay: %d alerts, want 2", got)
	}
}

func TestZincFailureRetriesLaterAtMostEvery5Minutes(t *testing.T) {
	h := &alertHarness{}
	h.alertStatus.Store(http.StatusInternalServerError)
	c := h.client(t)
	refuse(t, c)
	if h.mr.Exists(walletlow.NotifiedKey) {
		t.Fatal("a failed alert must give the claim back")
	}
	// zinc is back, but the retry throttle holds for 5 minutes
	h.alertStatus.Store(http.StatusOK)
	refuse(t, c)
	if got := h.alerts.Load(); got != 1 {
		t.Fatalf("inside the 5-minute window: %d alerts, want only the failed one", got)
	}
	h.mr.FastForward(walletlow.NotifyRetry + time.Second)
	refuse(t, c)
	if got := h.alerts.Load(); got != 2 {
		t.Fatalf("after 5 minutes: %d alerts, want a retry", got)
	}
	if !h.mr.Exists(walletlow.NotifiedKey) {
		t.Error("the retry worked, the episode must be marked notified")
	}
	refuse(t, c)
	if got := h.alerts.Load(); got != 2 {
		t.Errorf("after the retry worked: %d alerts, want no more", got)
	}
}

func TestAlertTimeoutNeverStallsTheRefusal(t *testing.T) {
	old := walletAlertTimeout
	walletAlertTimeout = 50 * time.Millisecond
	t.Cleanup(func() { walletAlertTimeout = old })
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1.0/Ops/ktmb-wallet-low" {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	defer close(release)
	h := &alertHarness{}
	c := h.client(t)
	zc, _ := zinc.NewClient(srv.URL)
	c.zinc = zc
	start := time.Now()
	refuse(t, c)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("a hung zinc stalled the refusal for %v", d)
	}
	if h.mr.Exists(walletlow.NotifiedKey) {
		t.Error("a timed-out alert must give the claim back")
	}
}

func TestNoRedisNeverPanicsOrCallsZinc(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	c.mainRedis = nil
	c.notifyWalletLow(context.Background())
	c.rearmWalletAlert(context.Background())
	if h.alerts.Load() != 0 {
		t.Error("without redis there is no episode state, so no alert")
	}
}

func TestSuccessfulPayPathOnlyDeletesKeys(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	// no episode open: re-arming is a no-op that never calls zinc
	c.rearmWalletAlert(context.Background())
	if h.alerts.Load() != 0 {
		t.Error("a working Pay must never email anyone")
	}
}
