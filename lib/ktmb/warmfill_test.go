package ktmb

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// newPoolServer answers after delay and counts the connections it was asked to open.
func newPoolServer(t *testing.T, delay time.Duration) (*httptest.Server, *atomic.Int32) {
	opened := &atomic.Int32{}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			time.Sleep(100 * time.Millisecond)
		} else {
			time.Sleep(delay)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			opened.Add(1)
		}
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s, opened
}

func newWarmer(s *httptest.Server, size int) *warmer {
	logger := zerolog.Nop()
	client := newHTTPClient(nil, nil, size)
	client.Transport.(*http.Transport).TLSClientConfig = s.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	return &warmer{client: client, urls: []string{s.URL + "/"}, size: size, fill: true, logger: &logger}
}

// A quick answer must not let one connection serve two of the warming requests:
// the pool would then hold fewer connections than a burst has calls.
func TestABurstFindsAWarmConnectionForEachCall(t *testing.T) {
	s, opened := newPoolServer(t, 3*time.Millisecond)
	w := newWarmer(s, 50)
	w.warm(context.Background(), fillAtStart)
	w.warm(context.Background(), fillAgain) // the refresh must not lose any either
	time.Sleep(50 * time.Millisecond)       // the last connections go back to the pool
	before := opened.Load()

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := w.client.Get(s.URL + "/slow")
			if err != nil {
				t.Error(err)
				return
			}
			_ = res.Body.Close()
		}()
	}
	wg.Wait()
	if got := opened.Load() - before; got != 0 {
		t.Errorf("a burst of 50 had to open %d connections (the pool had opened %d)", got, before)
	}
}

// The pool is full when the start goes on, not some time later.
func TestThePoolIsFullBeforeTheReserverStarts(t *testing.T) {
	s, opened := newPoolServer(t, 3*time.Millisecond)
	logger := zerolog.Nop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startWarmPool(ctx, newWarmer(s, 50).client, newDNSCache(&logger), s.URL, s.URL, WarmConfig{PoolSize: 50, Fill: true}, &logger)
	if got := opened.Load(); got != 50 {
		t.Errorf("%d of 50 connections are open when the start goes on", got)
	}
}

// A KTMB that takes connections but never answers, or that is not there, must not
// keep a pod from starting.
func TestADeadKtmbHoldsTheStartUpOnlyBriefly(t *testing.T) {
	logger := zerolog.Nop()
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = gone.Close()
	for name, tc := range map[string]struct {
		addr string
		max  time.Duration
	}{
		"never answers": {silent.Addr().String(), startLimit + 2*time.Second},
		"not there":     {gone.Addr().String(), time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			url := "https://" + tc.addr
			start := time.Now()
			startWarmPool(ctx, newHTTPClient(nil, nil, 5), newDNSCache(&logger), url, url, WarmConfig{PoolSize: 5, Fill: true}, &logger)
			if took := time.Since(start); took > tc.max {
				t.Errorf("the start took %v", took)
			}
		})
	}
}
