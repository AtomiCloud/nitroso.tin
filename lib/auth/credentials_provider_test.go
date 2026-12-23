package auth

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"
)

// the buy loop and the background owner alert share one provider: hammer it from
// two goroutines while the token keeps expiring (run with -race)
func TestProviderIsRaceFreeAcrossGoroutines(t *testing.T) {
	var mu sync.Mutex
	n := 0
	d := &DescopeM2MCredentialProvider{exchange: func(context.Context) (string, int64, error) {
		mu.Lock()
		n++
		mu.Unlock()
		// already expired, so every call refreshes
		return "tok", time.Now().Add(-time.Second).Unix(), nil
	}}
	edit := d.RequestEditor()
	var wg sync.WaitGroup
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				req, _ := http.NewRequest(http.MethodGet, "http://x", nil)
				if err := edit(context.Background(), req); err != nil {
					t.Error(err)
					return
				}
				if req.Header.Get("Authorization") != "Bearer tok" {
					t.Errorf("bad header %q", req.Header.Get("Authorization"))
					return
				}
			}
		}()
	}
	wg.Wait()
	// every call saw an expired token and refreshed: 2 goroutines x 200 calls
	mu.Lock()
	defer mu.Unlock()
	if n != 400 {
		t.Errorf("exchanges = %d, want 400 (an expired token must never be reused)", n)
	}
}

func TestProviderCachesAValidToken(t *testing.T) {
	calls := 0
	d := &DescopeM2MCredentialProvider{exchange: func(context.Context) (string, int64, error) {
		calls++
		return "tok", time.Now().Add(time.Hour).Unix(), nil
	}}
	for i := 0; i < 5; i++ {
		if _, err := d.getToken(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Errorf("exchanges = %d, want 1 (a valid token is cached)", calls)
	}
}

// a hung exchange (the alert) must never block another caller that holds a valid token path
func TestHungExchangeDoesNotBlockTheLock(t *testing.T) {
	hang := make(chan struct{})
	started := make(chan struct{})
	d := &DescopeM2MCredentialProvider{exchange: func(ctx context.Context) (string, int64, error) {
		close(started)
		<-hang
		return "slow", time.Now().Add(time.Hour).Unix(), nil
	}}
	go func() { _, _ = d.getToken(context.Background()) }()
	<-started
	// another caller with a fresh token in the cache must not wait for the hung exchange
	tok, exp := "fresh", time.Now().Add(time.Hour).Unix()
	d.mu.Lock()
	d.token, d.expiration = &tok, &exp
	d.mu.Unlock()
	done := make(chan string, 1)
	go func() { v, _ := d.getToken(context.Background()); done <- v }()
	select {
	case v := <-done:
		if v != "fresh" {
			t.Errorf("token = %q", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("getToken blocked behind a hung exchange: the lock is held across the exchange")
	}
	close(hang)
}
