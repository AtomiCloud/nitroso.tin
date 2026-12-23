package buyer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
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
	nobody      atomic.Bool  // zinc reports recipients 0 (no alert user set)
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
			n := 1
			if h.nobody.Load() {
				n = 0
			}
			_, _ = fmt.Fprintf(w, `{"recipients":%d}`, n)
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
		buyerCfg:  config.BuyerConfig{ParkRetries: 2, WalletLowHoldMinutes: 60},
		releaseFn: func(_, _ string) error { return nil },
	}
}

func refuse(t *testing.T, c *Client) {
	t.Helper()
	if err := c.revert(context.Background(), revertId(t), latest, original); err != nil {
		t.Fatalf("revert must never error, got %v", err)
	}
	c.alertWG.Wait() // the owner alert runs in the background
}

func TestFirstRefusalEmailsOnce(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	refuse(t, c)
	if got := h.alerts.Load(); got != 1 {
		t.Fatalf("first refusal: %d alerts, want 1", got)
	}
	if v, _ := h.mr.Get(walletlow.NotifiedKey); v != "sent" {
		t.Errorf("after a 200 the episode must be marked sent, got %q", v)
	}
	if ttl := h.mr.TTL(walletlow.NotifiedKey); ttl != time.Hour {
		t.Errorf("sent TTL = %v, want the 60-minute episode", ttl)
	}
	for i := 0; i < 5; i++ {
		refuse(t, c)
	}
	if got := h.alerts.Load(); got != 1 {
		t.Errorf("more refusals in the same episode: %d alerts, want still 1", got)
	}
}

// today's outage: ~1,352 refusals (one every ~11 s) over hours with a few paid
// tickets in between. A paid ticket touches nothing in tin, so it is just a gap
// in the refusals; the episode must give ONE mail.
func TestLongOutageWithSporadicPaidTicketsIsOneMail(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	for i := 0; i < 8*60/5; i++ { // 8 h, a refusal every 5 min (gaps = paid tickets)
		refuse(t, c)
		h.mr.FastForward(5 * time.Minute)
	}
	if got := h.alerts.Load(); got != 1 {
		t.Errorf("8 h of refusals: %d alerts, want exactly 1", got)
	}
}

func TestQuietHourThenRefusalIsANewEpisode(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	refuse(t, c)
	h.mr.FastForward(61 * time.Minute)
	refuse(t, c)
	if got := h.alerts.Load(); got != 2 {
		t.Errorf("a refusal after 61 quiet minutes: %d alerts, want 2", got)
	}
}

func TestShortQuietStretchIsNotANewEpisode(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	refuse(t, c)
	h.mr.FastForward(59 * time.Minute)
	refuse(t, c)
	if got := h.alerts.Load(); got != 1 {
		t.Errorf("a refusal after 59 quiet minutes: %d alerts, want still 1", got)
	}
	// that refusal extended the episode: 59 more quiet minutes is still the same one
	h.mr.FastForward(59 * time.Minute)
	refuse(t, c)
	if got := h.alerts.Load(); got != 1 {
		t.Errorf("episode must be extended by every refusal: %d alerts, want still 1", got)
	}
}

// a pod killed mid-call leaves the claim and no 200: retried after 5 minutes
func TestKilledCallIsRetriedAfterFiveMinutes(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	if won, err := walletlow.ClaimNotify(context.Background(), c.mainRedis.Client); err != nil || !won {
		t.Fatalf("setup claim = %v, %v", won, err)
	}
	refuse(t, c)
	if got := h.alerts.Load(); got != 0 {
		t.Fatalf("inside the claim window: %d alerts, want 0", got)
	}
	h.mr.FastForward(walletlow.NotifyRetry + time.Second)
	refuse(t, c)
	if got := h.alerts.Load(); got != 1 {
		t.Errorf("after the claim lapsed: %d alerts, want a retry", got)
	}
}

func TestZincErrorsNeverCrashAndRetryAtMostEvery5Minutes(t *testing.T) {
	for _, status := range []int32{http.StatusInternalServerError, http.StatusNotFound} {
		h := &alertHarness{}
		h.alertStatus.Store(status)
		c := h.client(t)
		refuse(t, c)
		if h.mr.Exists(walletlow.NotifiedKey) {
			t.Fatalf("status %d: a failed alert must give the claim back", status)
		}
		// zinc is back, but the retry throttle holds for 5 minutes
		h.alertStatus.Store(http.StatusOK)
		refuse(t, c)
		if got := h.alerts.Load(); got != 1 {
			t.Fatalf("status %d inside the 5-minute window: %d alerts, want only the failed one", status, got)
		}
		h.mr.FastForward(walletlow.NotifyRetry + time.Second)
		refuse(t, c)
		if got := h.alerts.Load(); got != 2 {
			t.Fatalf("status %d after 5 minutes: %d alerts, want a retry", status, got)
		}
		refuse(t, c)
		if got := h.alerts.Load(); got != 2 {
			t.Errorf("status %d after the retry worked: %d alerts, want no more", status, got)
		}
	}
}

// zinc answers 200 recipients 0 when no alert user is set: nobody was told
func TestRecipientsZeroIsNotTold(t *testing.T) {
	h := &alertHarness{}
	h.nobody.Store(true)
	c := h.client(t)
	refuse(t, c)
	if v, _ := h.mr.Get(walletlow.NotifiedKey); v == "sent" {
		t.Error("recipients 0 must not mark the episode as told")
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
	if h.alerts.Load() != 0 {
		t.Error("without redis there is no episode state, so no alert")
	}
}

// the alert call blocks for 30 s: revert() (and so the next queue item) must not wait
func TestRevertReturnsPromptlyWhileTheAlertCallBlocks(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1.0/Ops/ktmb-wallet-low" {
			select {
			case <-release:
			case <-time.After(30 * time.Second):
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"recipients":1}`))
	}))
	h := &alertHarness{}
	c := h.client(t)
	zc, _ := zinc.NewClient(srv.URL)
	c.zinc = zc
	t.Cleanup(func() { close(release); c.alertWG.Wait(); srv.Close() })

	start := time.Now()
	if err := c.revert(context.Background(), revertId(t), latest, original); err != nil {
		t.Fatalf("revert must never error, got %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("revert waited %v for the alert call, want < 1s", d)
	}
}

// a panic in the alert path never reaches revert() or kills the process
func TestAlertPanicNeverReachesRevert(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	// a request editor that panics only on the alert call
	zc, _ := zinc.NewClient(c.zinc.Server, zinc.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
		if strings.HasSuffix(req.URL.Path, "/Ops/ktmb-wallet-low") {
			panic("boom in the alert path")
		}
		return nil
	}))
	c.zinc = zc
	if err := c.revert(context.Background(), revertId(t), latest, original); err != nil {
		t.Fatalf("revert must never error, got %v", err)
	}
	c.alertWG.Wait()
}

// the alert outlives the message: a cancelled message context must not abort it
func TestAlertSurvivesACancelledMessageContext(t *testing.T) {
	h := &alertHarness{}
	c := h.client(t)
	ctx, cancel := context.WithCancel(context.Background())
	c.notifyWalletLowAsync(ctx)
	cancel()
	c.alertWG.Wait()
	if got := h.alerts.Load(); got != 1 {
		t.Errorf("alerts = %d, want 1 even though the message context was cancelled", got)
	}
}

func TestZincErrorNeverReachesRevertResult(t *testing.T) {
	h := &alertHarness{}
	h.alertStatus.Store(http.StatusInternalServerError)
	c := h.client(t)
	if err := c.revert(context.Background(), revertId(t), latest, original); err != nil {
		t.Fatalf("revert must never error on a zinc 500, got %v", err)
	}
	c.alertWG.Wait()
}

// 50 refusals while zinc hangs: ONE goroutine, ONE zinc call
func TestOnlyOneAlertInFlightWhileZincHangs(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1.0/Ops/ktmb-wallet-low" {
			calls.Add(1)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"recipients":1}`))
	}))
	h := &alertHarness{}
	c := h.client(t)
	zc, _ := zinc.NewClient(srv.URL)
	c.zinc = zc
	t.Cleanup(func() { close(release); c.alertWG.Wait(); srv.Close() })

	waitNoAlertGoroutines(t)
	for i := 0; i < 50; i++ {
		if err := c.revert(context.Background(), revertId(t), latest, original); err != nil {
			t.Fatal(err)
		}
	}
	// give the one alert time to reach zinc
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("zinc alert calls = %d, want exactly 1", got)
	}
	// exactly one alert goroutine exists (count them in a full stack dump)
	if n := alertGoroutines(); n != 1 {
		t.Errorf("alert goroutines = %d, want exactly 1", n)
	}
}

// the alert finishes within the shutdown grace: Shutdown waits, then it is done
func TestShutdownWaitsForTheInFlightAlert(t *testing.T) {
	var started, finished atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1.0/Ops/ktmb-wallet-low" {
			started.Store(true)
			time.Sleep(200 * time.Millisecond)
			finished.Store(true)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"recipients":1}`))
	}))
	defer srv.Close()
	h := &alertHarness{}
	c := h.client(t)
	zc, _ := zinc.NewClient(srv.URL)
	c.zinc = zc
	c.notifyWalletLowAsync(context.Background())
	for !started.Load() {
		time.Sleep(time.Millisecond)
	}
	c.Shutdown(5 * time.Second)
	if !finished.Load() {
		t.Error("Shutdown returned before the in-flight alert finished")
	}
	if v, _ := h.mr.Get(walletlow.NotifiedKey); v != "sent" {
		t.Errorf("the alert that was waited for must complete and mark the episode, got %q", v)
	}
}

// a hung alert is cancelled after the grace: Shutdown returns, nothing leaks, no more alerts start
func TestShutdownCancelsAHungAlertAndStopsNewOnes(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1.0/Ops/ktmb-wallet-low" {
			calls.Add(1)
			_, _ = io.ReadAll(r.Body) // the server only notices a closed connection once the body is read
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	h := &alertHarness{}
	c := h.client(t)
	zc, _ := zinc.NewClient(srv.URL)
	c.zinc = zc
	c.notifyWalletLowAsync(context.Background())
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	c.Shutdown(100 * time.Millisecond)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Shutdown took %v on a hung alert, want about the grace", d)
	}
	h.mr.FlushAll()                              // fresh episode state: only the closed flag can stop another alert
	c.notifyWalletLowAsync(context.Background()) // after Shutdown: skipped
	c.alertWG.Wait()
	if got := calls.Load(); got != 1 {
		t.Errorf("zinc calls = %d, want 1 (no alert after Shutdown)", got)
	}
	if h.mr.Exists(walletlow.NotifiedKey) {
		if v, _ := h.mr.Get(walletlow.NotifiedKey); v == "sent" {
			t.Error("a cancelled alert must not mark the episode as told")
		}
	}
}

// pile-up needs a slow Redis: with the main Redis hung, 50 triggers must still be ONE goroutine
func TestHungRedisFiftyTriggersIsOneGoroutine(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var conns []net.Conn
	var cmu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			cmu.Lock()
			conns = append(conns, c) // accept, never answer
			cmu.Unlock()
		}
	}()
	h := &alertHarness{}
	c := h.client(t)
	rc := redis.NewClient(&redis.Options{Addr: ln.Addr().String(), ReadTimeout: 300 * time.Millisecond, WriteTimeout: 300 * time.Millisecond, DialTimeout: 300 * time.Millisecond, MaxRetries: -1})
	c.mainRedis = &otelredis.OtelRedis{Client: rc}
	t.Cleanup(func() {
		c.alertWG.Wait()
		ln.Close()
		cmu.Lock()
		for _, cn := range conns {
			cn.Close()
		}
		cmu.Unlock()
	})

	waitNoAlertGoroutines(t)
	for i := 0; i < 50; i++ {
		c.notifyWalletLowAsync(context.Background())
	}
	if n := alertGoroutines(); n != 1 {
		t.Errorf("alert goroutines = %d with a hung Redis, want exactly 1", n)
	}
}

// alertGoroutines counts live alert goroutines in a full stack dump
func alertGoroutines() int {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	return strings.Count(string(buf), "notifyWalletLowAsync.func1")
}

// waitNoAlertGoroutines waits (bounded) for alerts left by earlier tests to finish exiting
func waitNoAlertGoroutines(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for alertGoroutines() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := alertGoroutines(); n > 0 {
		t.Fatalf("%d alert goroutines from an earlier test are still alive", n)
	}
}
