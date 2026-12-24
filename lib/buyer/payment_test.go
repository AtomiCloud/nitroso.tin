package buyer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib"
	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/lib/zinc"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// The whole buy, against a fake KTMB and a fake zinc over real HTTP: what
// happens to the booking when KTMB's answer gets lost at each step.

const (
	stepStart    = "GetBookingForUpdate"
	stepSet      = "UpdatePassenger"
	stepPay      = "UpdatePayment"
	stepComplete = "Summary"
	stepPrint    = "PrintTicketPdf"
	stepCancel   = "Cancel"
)

var stampedAt = time.Date(2026, 12, 23, 3, 0, 0, 123456000, time.UTC)

type buyHarness struct {
	mu     sync.Mutex
	events []string
	// what KTMB does at a step: "lost" (connection drops), "garbage" (200 with
	// an unreadable body), "500", "refused" (Status=false); default = success
	ktmb map[string]string
	// zinc's answers to Booking/paying, in order; the last one repeats. 0 = the connection drops
	paying []int
	paid   int
	redis  *redis.Client
	encr   encryptor.Encryptor[lib.RecoverDto]
}

func (h *buyHarness) record(e string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, e)
}

func drop(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		conn.Close()
	}
}

func (h *buyHarness) serveKtmb(w http.ResponseWriter, r *http.Request) {
	step := path.Base(r.URL.Path)
	h.record("ktmb " + step)
	switch h.ktmb[step] {
	case "lost":
		drop(w)
		return
	case "garbage":
		_, _ = w.Write([]byte("<html>busy</html>"))
		return
	case "500":
		w.WriteHeader(http.StatusInternalServerError)
		return
	case "refused":
		_, _ = w.Write([]byte(`{"status":false,"messages":["no"]}`))
		return
	case "poor":
		_, _ = w.Write([]byte(`{"status":false,"messages":["KTM Wallet balance is insufficient."]}`))
		return
	}
	data := map[string]string{
		stepStart:    `{"bookingData":"bd1","userData":"ud1","passengers":[{"passengerData":"pd"}]}`,
		stepSet:      `{"bookingData":"bd2","userData":"ud2","paymentAmount":5}`,
		stepPay:      `{"bookingData":"bd3"}`,
		stepComplete: `{"userData":"ud3","booking":{"bookingNo":"KB1","trips":[{"tickets":[{"ticketNo":"KT1"}]}]}}`,
		stepCancel:   `null`,
	}
	if step == stepPrint {
		_, _ = w.Write([]byte("%PDF-1.4"))
		return
	}
	_, _ = fmt.Fprintf(w, `{"status":true,"data":%s}`, data[step])
}

func (h *buyHarness) serveZinc(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/api/v1.0/")
	booking := func(extra string) {
		_, _ = fmt.Fprintf(w, `{"id":%q,"passenger":{"fullName":"Test Passenger","gender":"M","passportExpiry":"2035-01-01","passportNumber":"P0000000"}%s}`, revertBookingId, extra)
	}
	switch {
	case strings.HasPrefix(p, "Booking/reserve/"):
		booking("")
	case strings.HasPrefix(p, "Booking/paying/"):
		h.mu.Lock()
		status := h.paying[min(h.paid, len(h.paying)-1)]
		h.paid++
		h.mu.Unlock()
		h.record("paying")
		switch status {
		case 0:
			drop(w)
		case http.StatusOK:
			booking(`,"paymentStartedAt":"` + stampedAt.Format(time.RFC3339Nano) + `"`)
		default:
			w.WriteHeader(status)
		}
	case strings.HasPrefix(p, "Ops/"):
		_, _ = w.Write([]byte(`{"recipients":1}`))
	default: // buying, recovering, revert, complete
		h.record(strings.Split(p, "/")[1])
		booking("")
	}
}

func (h *buyHarness) buy(t *testing.T) error {
	t.Helper()
	withFastBackoff(t)
	if h.paying == nil {
		h.paying = []int{http.StatusOK}
	}
	ks := httptest.NewServer(http.HandlerFunc(h.serveKtmb))
	t.Cleanup(ks.Close)
	zs := httptest.NewServer(http.HandlerFunc(h.serveZinc))
	t.Cleanup(zs.Close)
	zc, err := zinc.NewClient(zs.URL)
	if err != nil {
		t.Fatal(err)
	}
	l := zerolog.Nop()
	h.redis = redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	h.encr = encryptor.NewSymEncryptor[lib.RecoverDto]("0123456789abcdef0123456789abcdef", &l)
	b := NewBuyer(ktmb.New(ks.URL, ks.URL, "sig", &l, nil, ktmb.WarmConfig{}), &l, "+6500000000", 0,
		[]string{"duplicated passport"}, []string{"wallet balance is insufficient"})
	c := &Client{
		buyer: &b, zinc: zc, logger: &l, recoverEncr: h.encr, mainRedis: &otelredis.OtelRedis{Client: h.redis},
		buyerCfg:     config.BuyerConfig{ParkRetries: 1, CompleteRetries: 1, WalletLowHoldMinutes: 30},
		recovererCfg: config.RecovererConfig{QueueName: "recover"},
	}
	t.Cleanup(c.alertWG.Wait)
	return c.buy(context.Background(), "JToW", "01-01-2027", "08:30:00", "ud", "bd")
}

// parked returns the queued recover items
func (h *buyHarness) parked(t *testing.T) []lib.RecoverDto {
	t.Helper()
	vals, err := h.redis.LRange(context.Background(), "recover", 0, -1).Result()
	if err != nil {
		t.Fatal(err)
	}
	var out []lib.RecoverDto
	for _, v := range vals {
		var m otelredis.OtelRedisMessage
		if err := json.Unmarshal([]byte(v), &m); err != nil {
			t.Fatal(err)
		}
		dto, err := h.encr.DecryptAny(m.Message.(string))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, dto)
	}
	return out
}

func (h *buyHarness) seen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.events...)
}

func (h *buyHarness) count(event string) int {
	n := 0
	for _, e := range h.seen() {
		if e == event {
			n++
		}
	}
	return n
}

var toPay = []string{"buying", "ktmb " + stepStart, "ktmb " + stepSet, "paying", "ktmb " + stepPay}

func wantEvents(t *testing.T, h *buyHarness, want ...string) {
	t.Helper()
	if got := h.seen(); !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %v\nwant %v", got, want)
	}
}

func TestBuyStampsRightBeforePayAndCompletes(t *testing.T) {
	h := &buyHarness{}
	if err := h.buy(t); err != nil {
		t.Fatal(err)
	}
	wantEvents(t, h, append(toPay, "ktmb "+stepComplete, "ktmb "+stepPrint, "complete")...)
	if p := h.parked(t); len(p) != 0 {
		t.Fatalf("nothing to recover, got %d items", len(p))
	}
}

// before the payment starts no money moved: no stamp, no parking, so the reverter may have the booking
func TestLostAnswerBeforePayIsAPlainFailure(t *testing.T) {
	for _, step := range []string{stepStart, stepSet} {
		t.Run(step, func(t *testing.T) {
			h := &buyHarness{ktmb: map[string]string{step: "lost"}}
			if err := h.buy(t); err == nil {
				t.Fatal("expected the failure to be reported")
			}
			if h.count("paying") != 0 || h.count("recovering") != 0 || len(h.parked(t)) != 0 {
				t.Fatalf("nothing was paid, got events %v", h.seen())
			}
		})
	}
}

func TestLostAnswerFromPayOnParksTheBookingAndKeepsTheHold(t *testing.T) {
	for _, tc := range []struct {
		step, how string
		confirmed bool
		bookingNo string
	}{
		{stepPay, "lost", false, ""},
		{stepPay, "garbage", false, ""},
		{stepPay, "500", false, ""},
		{stepComplete, "lost", true, ""},
		{stepComplete, "garbage", true, ""},
		{stepComplete, "500", true, ""},
		{stepComplete, "refused", true, ""},
		{stepPrint, "lost", true, "KB1"},
	} {
		t.Run(tc.step+" "+tc.how, func(t *testing.T) {
			h := &buyHarness{ktmb: map[string]string{tc.step: tc.how}}
			if err := h.buy(t); err != nil {
				t.Fatalf("a parked booking is handled, not an error: %v", err)
			}
			if h.count("recovering") != 1 || h.count("ktmb "+stepCancel) != 0 || h.count("revert") != 0 {
				t.Fatalf("want: parked, never released, never reverted; got %v", h.seen())
			}
			if h.count("ktmb "+tc.step) != 1 {
				t.Fatal("a step with a lost answer must never be sent twice")
			}
			p := h.parked(t)
			if len(p) != 1 {
				t.Fatalf("want 1 recover item, got %d", len(p))
			}
			d := p[0]
			if d.PaymentConfirmed != tc.confirmed || d.BookingNo != tc.bookingNo || !d.PaymentStamped {
				t.Fatalf("confirmed=%t bookingNo=%q stamped=%t", d.PaymentConfirmed, d.BookingNo, d.PaymentStamped)
			}
			if d.PaymentStartedAt == nil || !d.PaymentStartedAt.Equal(stampedAt) {
				t.Fatalf("must carry zinc's own payment start, got %v", d.PaymentStartedAt)
			}
		})
	}
}

// KTMB said no, in words we do not know: the stamp keeps the booking off sale
// until the recoverer has looked
func TestUnknownPayRefusalStaysStampedAndIsNotReverted(t *testing.T) {
	h := &buyHarness{ktmb: map[string]string{stepPay: "refused"}}
	if err := h.buy(t); err == nil {
		t.Fatal("expected the refusal to be reported")
	}
	wantEvents(t, h, toPay...)
}

func TestWalletLowStillReleasesAndReverts(t *testing.T) {
	h := &buyHarness{ktmb: map[string]string{stepPay: "poor"}}
	if err := h.buy(t); err != nil {
		t.Fatal(err)
	}
	wantEvents(t, h, append(toPay, "ktmb "+stepCancel, "revert")...)
}

func TestNoPaymentWithoutZincsYes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		zinc  []int
		calls int
	}{
		{"zinc down", []int{500}, startPaymentAttempts},
		{"zinc unreachable", []int{0}, startPaymentAttempts},
		{"booking no longer Buying", []int{400}, 1},
		{"not allowed", []int{403}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &buyHarness{paying: tc.zinc}
			err := h.buy(t)
			var notPaid *NotPaidError
			if !errors.As(err, &notPaid) {
				t.Fatalf("want NotPaidError, got %v", err)
			}
			if h.count("ktmb "+stepPay) != 0 {
				t.Fatal("must not pay")
			}
			if h.count("ktmb "+stepCancel) != 1 || h.count("paying") != tc.calls || len(h.parked(t)) != 0 {
				t.Fatalf("want %d asks and one release, got %v", tc.calls, h.seen())
			}
		})
	}
}

// a gateway answers 404 while zinc restarts: that is no "old zinc", and the
// booking must get its stamp
func TestAPassing404IsRetriedNotPaidWithoutAStamp(t *testing.T) {
	h := &buyHarness{paying: []int{404, 404, 200}, ktmb: map[string]string{stepPay: "lost"}}
	if err := h.buy(t); err != nil {
		t.Fatal(err)
	}
	if p := h.parked(t); len(p) != 1 || !p[0].PaymentStamped {
		t.Fatalf("want a stamped item, got %d items", len(p))
	}
	h = &buyHarness{paying: []int{404, 500, 404}}
	var notPaid *NotPaidError
	if err := h.buy(t); !errors.As(err, &notPaid) {
		t.Fatalf("want NotPaidError, got %v", err)
	}
}

func TestPaymentStartIsRetried(t *testing.T) {
	h := &buyHarness{paying: []int{0, 503, 200}}
	if err := h.buy(t); err != nil {
		t.Fatal(err)
	}
	if h.count("paying") != 3 || h.count("ktmb "+stepPay) != 1 || h.count("complete") != 1 {
		t.Fatalf("got %v", h.seen())
	}
}

// deployed before zinc has the route: sales go on, and a lost answer is still parked
func TestOldZincWithoutTheRouteStillSells(t *testing.T) {
	h := &buyHarness{paying: []int{404}}
	if err := h.buy(t); err != nil {
		t.Fatal(err)
	}
	if h.count("paying") != startPaymentAttempts || h.count("ktmb "+stepPay) != 1 || h.count("complete") != 1 {
		t.Fatalf("got %v", h.seen())
	}

	h = &buyHarness{paying: []int{404}, ktmb: map[string]string{stepPay: "lost"}}
	if err := h.buy(t); err != nil {
		t.Fatal(err)
	}
	p := h.parked(t)
	if len(p) != 1 || p[0].PaymentStamped || p[0].PaymentStartedAt == nil {
		t.Fatalf("want one item with tin's own time, got %+v", len(p))
	}
}
