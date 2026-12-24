package recoverer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib"
	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/lib/zinc"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// Bookings whose KTMB payment has no clear answer. The rule under test: only a
// real answer moves one of them on, and "no ticket" is only an answer once
// KTMB's list had time to catch up and was read completely.

const pdfBody = "%PDF-1.4 ticket"

// paidBooking departs in the year 2099 so the real clock never passes it
func paidBooking(status string, startedAgo time.Duration) *zinc.BookingRes {
	b := checkBooking(status, nil)
	date := "03-07-2099"
	b.Principal.Date = &date
	if startedAgo > 0 {
		at := time.Now().Add(-startedAgo).UTC().Truncate(time.Microsecond)
		b.Principal.PaymentStartedAt = &at
	}
	return b
}

type scan struct {
	found []foundTicket
	err   error
}

func paymentClient(t *testing.T, stub *zincStub, s scan, prints map[string]string) *Client {
	t.Helper()
	c, closeSrv := conflictClient(t, stub)
	t.Cleanup(closeSrv)
	l := zerolog.Nop()
	c.encr = encryptor.NewSymEncryptor[lib.RecoverDto]("0123456789abcdef0123456789abcdef", &l)
	c.mainRedis = &otelredis.OtelRedis{Client: redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})}
	c.config = config.RecovererConfig{QueueName: "recover", MaxAttempts: 5, PaymentSettleMinutes: 10}
	c.walletLow = func(context.Context) bool { return false }
	c.scanAll = func(context.Context, time.Time, string, string) ([]foundTicket, error) { return s.found, s.err }
	c.printTicket = printer(prints)
	return c
}

func queueItems(t *testing.T, c *Client) []lib.RecoverDto {
	t.Helper()
	vals, err := c.mainRedis.LRange(context.Background(), "recover", 0, -1).Result()
	if err != nil {
		t.Fatal(err)
	}
	out := []lib.RecoverDto{}
	for _, v := range vals {
		var m otelredis.OtelRedisMessage
		if err := json.Unmarshal([]byte(v), &m); err != nil {
			t.Fatal(err)
		}
		dto, err := c.encr.DecryptAny(m.Message.(string))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, dto)
	}
	return out
}

// moves is every status change zinc was asked for
func moves(s *zincStub) map[string]int {
	out := map[string]int{}
	for k, v := range map[string][]string{"complete": s.completed, "duplicate": s.duplicated, "pending": s.recycled, "manual": s.parked} {
		if len(v) > 0 {
			out[k] = len(v)
		}
	}
	return out
}

func wantMoves(t *testing.T, s *zincStub, want string) {
	t.Helper()
	got := moves(s)
	if want == "" && len(got) == 0 {
		return
	}
	if len(got) != 1 || got[want] != 1 {
		t.Fatalf("want only %q once, got %v", want, got)
	}
}

func TestProcessUnclearPayment(t *testing.T) {
	ours := foundTicket{BookingNo: "K1", TicketNo: "T1"}
	other := holderRes(uuid.New(), "Completed", "K1")
	for _, tc := range []struct {
		name       string
		startedAgo time.Duration
		confirmed  bool
		scan       scan
		prints     map[string]string
		slot       []zinc.BookingPrincipalRes
		want       string
		wantErr    error // errAny = any error
	}{
		{"ticket found: attach it", 11 * time.Minute, false, scan{found: []foundTicket{ours}}, map[string]string{"K1": pdfBody}, nil, "complete", nil},
		{"ticket found early: attach it at once", time.Minute, false, scan{found: []foundTicket{ours}}, map[string]string{"K1": pdfBody}, nil, "complete", nil},
		{"no ticket: back on sale", 11 * time.Minute, false, scan{}, nil, nil, "pending", nil},
		{"no ticket yet: wait", 9 * time.Minute, false, scan{}, nil, nil, "", errPaymentTooRecent},
		{"payment accepted, no ticket: a human", 11 * time.Minute, true, scan{}, nil, nil, "manual", nil},
		{"payment accepted, no ticket yet: wait", 9 * time.Minute, true, scan{}, nil, nil, "", errPaymentTooRecent},
		{"scan failed: retry", 11 * time.Minute, false, scan{err: errors.New("empty list")}, nil, nil, "", errAny},
		{"only a cancelled ticket: back on sale", 11 * time.Minute, false, scan{found: []foundTicket{ours}}, map[string]string{"K1": ktmbCancelledBody}, nil, "pending", nil},
		{"only a cancelled ticket, early: wait", 9 * time.Minute, false, scan{found: []foundTicket{ours}}, map[string]string{"K1": ktmbCancelledBody}, nil, "", errPaymentTooRecent},
		{"only a cancelled ticket, partial scan: retry", 11 * time.Minute, false, scan{found: []foundTicket{ours}, err: errors.New("page 2 empty")}, map[string]string{"K1": ktmbCancelledBody}, nil, "", errAny},
		{"another booking's ticket: duplicate", 11 * time.Minute, false, scan{found: []foundTicket{ours}}, nil, []zinc.BookingPrincipalRes{other}, "duplicate", nil},
		{"another booking's ticket, partial scan: retry", 11 * time.Minute, false, scan{found: []foundTicket{ours}, err: errors.New("page 2 empty")}, nil, []zinc.BookingPrincipalRes{other}, "", errAny},
		{"another booking's ticket, early: wait", 9 * time.Minute, false, scan{found: []foundTicket{ours}}, nil, []zinc.BookingPrincipalRes{other}, "", errPaymentTooRecent},
		{"another booking's ticket, payment accepted: a human", 11 * time.Minute, true, scan{found: []foundTicket{ours}}, nil, []zinc.BookingPrincipalRes{other}, "manual", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &zincStub{t: t, bookingBody: paidBooking("Recovering", tc.startedAgo), searchBody: tc.slot}
			c := paymentClient(t, stub, tc.scan, tc.prints)
			dto := ReconstructDto(stub.bookingBody.Principal)
			dto.PaymentConfirmed = tc.confirmed

			err := c.ProcessItem(context.Background(), dto)

			if (err != nil) != (tc.wantErr != nil) || (err != nil && tc.wantErr != errAny && !errors.Is(err, tc.wantErr)) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			wantMoves(t, stub, tc.want)
		})
	}
}

var errAny = errors.New("any")

// a zinc that lost the stamp (rolled back) may still refuse on the
// duplicate-passport budget: never a Duplicate refund for an unclear payment
func TestUnclearPaymentNeverEndsAsDuplicateByBudget(t *testing.T) {
	stub := &zincStub{t: t, bookingBody: paidBooking("Recovering", 0), recycleStatus: http.StatusConflict}
	c := paymentClient(t, stub, scan{}, nil)
	dto := ReconstructDto(stub.bookingBody.Principal)
	at := time.Now().Add(-time.Hour)
	dto.PaymentStartedAt = &at

	if err := c.ProcessItem(context.Background(), dto); err != nil {
		t.Fatal(err)
	}
	if len(stub.duplicated) != 0 || len(stub.parked) != 1 {
		t.Fatalf("got %v", moves(stub))
	}
}

// without a payment the duplicate-passport rules stay as they were
func TestNoPaymentKeepsTheDuplicatePassportRules(t *testing.T) {
	stub := &zincStub{t: t, bookingBody: paidBooking("Recovering", 0), recycleStatus: http.StatusConflict}
	c := paymentClient(t, stub, scan{}, nil)
	if err := c.ProcessItem(context.Background(), ReconstructDto(stub.bookingBody.Principal)); err != nil {
		t.Fatal(err)
	}
	if len(stub.duplicated) != 1 {
		t.Fatalf("got %v", moves(stub))
	}
}

// An admin's force-revert (or a rolled-back zinc) removes the payment start while
// our item still waits. The item is the only record of that payment.
func TestItemOfABookingBackOnSale(t *testing.T) {
	k1 := scan{found: []foundTicket{{"K1", "T1"}}}
	live, dead := map[string]string{"K1": pdfBody}, map[string]string{"K1": ktmbCancelledBody}
	hour := time.Hour
	for _, tc := range []struct {
		name      string
		booking   *zinc.BookingRes
		numbers   bool
		confirmed bool
		startedAt time.Duration
		scan      scan
		prints    map[string]string
		want      string
		wantErr   error
	}{
		{"on sale, ticket numbers known: attach", paidBooking("Pending", 0), true, true, hour, scan{err: errors.New("must not scan")}, live, "complete", nil},
		{"new purchase, ticket numbers known: attach", paidBooking("Buying", 0), true, true, hour, scan{err: errors.New("must not scan")}, live, "complete", nil},
		{"on sale, ticket numbers known, print fails: keep trying", paidBooking("Pending", 0), true, true, hour, scan{}, nil, "", errAny},
		{"on sale, ticket found: attach", paidBooking("Pending", 0), false, false, hour, k1, live, "complete", nil},
		{"on sale, no ticket: nothing to do", paidBooking("Pending", 0), false, false, hour, scan{}, nil, "", nil},
		{"on sale, cancelled ticket: nothing to do", paidBooking("Pending", 0), false, false, hour, k1, dead, "", nil},
		{"on sale, no ticket yet: wait", paidBooking("Pending", 0), false, false, time.Minute, scan{}, nil, "", errPaymentTooRecent},
		{"on sale, payment accepted, no ticket: a human", paidBooking("Pending", 0), false, true, hour, scan{}, nil, "manual", nil},
		{"on sale, scan failed: retry", paidBooking("Pending", 0), false, false, hour, scan{err: errors.New("down")}, nil, "", errAny},
		{"new purchase, not paying yet: wait", paidBooking("Buying", 0), false, false, hour, k1, live, "", errNewerPurchase},
		{"new purchase with its own payment: wait", paidBooking("Buying", time.Minute), false, true, hour, k1, live, "", errNewerPurchase},
		{"on sale, its ticket was given back: nothing to do", paidBooking("Pending", 0), true, true, hour, scan{}, dead, "", nil},
		{"new purchase, the old ticket was given back: nothing to do", paidBooking("Buying", 0), true, true, hour, scan{}, dead, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &zincStub{t: t, bookingBody: tc.booking}
			c := paymentClient(t, stub, tc.scan, tc.prints)
			dto := ReconstructDto(paidBooking("Recovering", tc.startedAt).Principal)
			dto.PaymentConfirmed = tc.confirmed
			if tc.numbers {
				dto.BookingNo, dto.TicketNo = "K1", "T1"
			}

			err := c.ProcessItem(context.Background(), dto)

			if (err != nil) != (tc.wantErr != nil) || (err != nil && tc.wantErr != errAny && !errors.Is(err, tc.wantErr)) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			wantMoves(t, stub, tc.want)
			if len(stub.recovering) != 0 {
				t.Fatal("must never pull a newer purchase out of Buying")
			}
		})
	}
}

// the newer purchase is dead as well: waiting for it would never end, and the
// item on the queue keeps every other safety net away
func TestOldItemTakesOverADeadNewerPurchase(t *testing.T) {
	for _, tc := range []struct {
		name      string
		confirmed bool
		scan      scan
		want      string
	}{
		{"ticket there: attach", false, scan{found: []foundTicket{{"K1", "T1"}}}, "complete"},
		{"no ticket: back on sale", false, scan{}, "pending"},
		{"an accepted payment without a ticket: a human", true, scan{}, "manual"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &zincStub{t: t, bookingBody: paidBooking("Buying", 11*time.Minute)}
			c := paymentClient(t, stub, tc.scan, map[string]string{"K1": pdfBody})
			dto := ReconstructDto(paidBooking("Recovering", 3*time.Hour).Principal)
			dto.PaymentConfirmed = tc.confirmed
			c.push(context.Background(), dto)
			if _, err := c.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			wantMoves(t, stub, tc.want)
			if len(stub.recovering) != 1 || len(queueItems(t, c)) != 0 {
				t.Fatalf("want it settled in one cycle: recovering=%v", stub.recovering)
			}
		})
	}
}

// zinc refunds after any fresh "no ticket", so the plain admin check of a booking
// in manual intervention needs the same careful scan
func TestPlainCheckInManualInterventionUsesTheCarefulScan(t *testing.T) {
	stub := &zincStub{t: t, bookingBody: paidBooking("RequireManualIntervention", time.Hour)}
	c := paymentClient(t, stub, scan{err: errors.New("the list keeps moving")}, nil)
	wrongNo, calls := scanReturning(nil, nil)
	if res := c.CheckBooking(context.Background(), testBookingId, false, time.Now(), wrongNo); res.Status != CheckError || *calls != 0 {
		t.Fatalf("got %+v after %d plain scans", res, *calls)
	}
}

// refunded while the item waited: staff must hear about the ticket
func TestItemOfARefundedBookingAsksForACheck(t *testing.T) {
	for _, tc := range []struct {
		status string
		paid   time.Duration
		answer int
		asked  int
		fails  bool
	}{
		{"Cancelled", time.Hour, 0, 1, false},
		{"Refunded", time.Hour, 0, 1, false},
		{"Duplicate", time.Hour, 0, 1, false},
		{"Cancelled", 0, 0, 0, false},
		{"Completed", time.Hour, 0, 0, false},
		{"Cancelled", time.Hour, 403, 1, false},
		{"Cancelled", time.Hour, 502, 1, true},
	} {
		stub := &zincStub{t: t, bookingBody: paidBooking(tc.status, 0), checkStatus: tc.answer}
		c := paymentClient(t, stub, scan{}, nil)
		err := c.ProcessItem(context.Background(), ReconstructDto(paidBooking("Recovering", tc.paid).Principal))
		if (err != nil) != tc.fails || len(stub.checksAsked) != tc.asked {
			t.Fatalf("%+v: err=%v asked=%v", tc, err, stub.checksAsked)
		}
		wantMoves(t, stub, "")
	}
}

func TestRecheckRefunds(t *testing.T) {
	for status, fails := range map[int]bool{0: false, 404: false, 500: true} {
		stub := &zincStub{t: t, checkStatus: status}
		c := paymentClient(t, stub, scan{}, nil)
		if err := c.RecheckRefunds(context.Background()); (err != nil) != fails || stub.rechecks != 1 {
			t.Fatalf("status %d: err=%v calls=%d", status, err, stub.rechecks)
		}
	}
}

// an admin refunded without a check while we were looking
func TestTicketFoundWhileTheBookingIsRefundedIsReported(t *testing.T) {
	stub := &zincStub{t: t, bookingBody: paidBooking("RequireManualIntervention", time.Hour), completeStatus: 400}
	stub.onComplete = func() { stub.bookingBody = paidBooking("Cancelled", time.Hour) }
	c := paymentClient(t, stub, scan{found: []foundTicket{{"K1", "T1"}}}, map[string]string{"K1": pdfBody})
	res := c.CheckBooking(context.Background(), testBookingId, true, time.Now(), nil)
	if res.Status != CheckFound || res.KtmbBookingNo != "K1" || res.KtmbTicketNo != "T1" || res.ClaimedBy != nil {
		t.Fatalf("got %+v", res)
	}

	// not refunded: the ticket is still to be attached, so the cancel must wait
	stub = &zincStub{t: t, bookingBody: paidBooking("RequireManualIntervention", time.Hour), completeStatus: 500}
	c = paymentClient(t, stub, scan{found: []foundTicket{{"K1", "T1"}}}, map[string]string{"K1": pdfBody})
	if res := c.CheckBooking(context.Background(), testBookingId, true, time.Now(), nil); res.Status != CheckError {
		t.Fatalf("got %+v", res)
	}
}

// the buyer pod died after the stamp: nothing is on the queue, only zinc knows
func TestSettlePaymentsTakesOverFromADeadBuyer(t *testing.T) {
	for _, tc := range []struct {
		name       string
		startedAgo time.Duration
		scan       scan
		want       string
		takenOver  bool
	}{
		{"paid: attach the ticket", 11 * time.Minute, scan{found: []foundTicket{{"K1", "T1"}}}, "complete", true},
		{"not paid: back on sale", 11 * time.Minute, scan{}, "pending", true},
		{"may still be buying: leave it", 9 * time.Minute, scan{}, "", false},
		{"no payment started: the reverter's job", 0, scan{}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := paidBooking("Buying", tc.startedAgo)
			stub := &zincStub{t: t, bookingBody: b, byStatus: map[string][]zinc.BookingPrincipalRes{"Buying": {b.Principal}}}
			c := paymentClient(t, stub, tc.scan, map[string]string{"K1": pdfBody})
			handled := map[string]bool{}

			if err := c.SettlePayments(context.Background(), handled); err != nil {
				t.Fatal(err)
			}
			wantMoves(t, stub, tc.want)
			if (len(stub.recovering) == 1) != tc.takenOver || handled[testBookingId] != tc.takenOver {
				t.Fatalf("recovering=%v handled=%v", stub.recovering, handled)
			}
		})
	}
}

func TestSettlePaymentsLeavesQueuedAndHandledBookingsAlone(t *testing.T) {
	b := paidBooking("Buying", time.Hour)
	stub := &zincStub{t: t, bookingBody: b, byStatus: map[string][]zinc.BookingPrincipalRes{"Buying": {b.Principal}}}
	c := paymentClient(t, stub, scan{}, nil)

	if err := c.SettlePayments(context.Background(), map[string]bool{testBookingId: true}); err != nil {
		t.Fatal(err)
	}
	c.push(context.Background(), ReconstructDto(b.Principal))
	if err := c.SettlePayments(context.Background(), map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if len(moves(stub)) != 0 || len(stub.recovering) != 0 {
		t.Fatalf("its queue item knows more: %v", moves(stub))
	}
}

func TestSettlePaymentsFailureIsQueuedWithAnAttempt(t *testing.T) {
	b := paidBooking("Buying", time.Hour)
	stub := &zincStub{t: t, bookingBody: b, byStatus: map[string][]zinc.BookingPrincipalRes{"Buying": {b.Principal}}}
	c := paymentClient(t, stub, scan{err: errors.New("ktmb down")}, nil)

	if err := c.SettlePayments(context.Background(), map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if q := queueItems(t, c); len(q) != 1 || q[0].Attempts != 1 {
		t.Fatalf("want one queued item with 1 attempt, got %d", len(q))
	}
}

// waiting must never run into the "5 failures: a human" cap
func TestWaitingForTheTicketListUsesNoAttempt(t *testing.T) {
	stub := &zincStub{t: t, bookingBody: paidBooking("Recovering", time.Minute)}
	c := paymentClient(t, stub, scan{}, nil)
	dto := ReconstructDto(stub.bookingBody.Principal)
	dto.Attempts = 4
	dto.PaymentConfirmed = true
	c.push(context.Background(), dto)

	for i := 0; i < 3; i++ {
		if _, err := c.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	q := queueItems(t, c)
	if len(q) != 1 || q[0].Attempts != 4 || !q[0].PaymentConfirmed || !samePayment(q[0].PaymentStartedAt, dto.PaymentStartedAt) {
		t.Fatalf("the item must survive unchanged, got %d items", len(q))
	}
	wantMoves(t, stub, "")
}

// ---- KTMB checks that decide about money

func TestCheckForACancelAttachesALiveTicket(t *testing.T) {
	stub := &zincStub{t: t, bookingBody: paidBooking("RequireManualIntervention", time.Hour)}
	c := paymentClient(t, stub, scan{found: []foundTicket{{"K0", "T0"}, {"K1", "T1"}}},
		map[string]string{"K0": ktmbCancelledBody, "K1": pdfBody})

	res := c.CheckBooking(context.Background(), testBookingId, true, time.Now(), nil)

	if res.Status != CheckFound || res.KtmbBookingNo != "K1" || res.ClaimedBy == nil || res.ClaimedBy.String() != testBookingId {
		t.Fatalf("got %+v", res)
	}
	wantMoves(t, stub, "complete")
}

func TestCheckForACancelSaysNoTicketOnlyWhenSure(t *testing.T) {
	k1 := []foundTicket{{"K1", "T1"}}
	dead, live := map[string]string{"K1": ktmbCancelledBody}, map[string]string{"K1": pdfBody}
	held := func(status string) []zinc.BookingPrincipalRes {
		return []zinc.BookingPrincipalRes{holderRes(uuid.New(), status, "K1")}
	}
	for _, tc := range []struct {
		name   string
		scan   scan
		prints map[string]string
		slot   []zinc.BookingPrincipalRes
		want   string
	}{
		{"no ticket", scan{}, nil, nil, CheckNotFound},
		{"cancelled ticket", scan{found: k1}, dead, nil, CheckNotFound},
		{"another customer booking's ticket", scan{found: k1}, live, held("Completed"), CheckNotFound},
		{"scan failed", scan{err: errors.New("empty")}, nil, nil, CheckError},
		{"part of the list missing", scan{found: k1, err: errors.New("page 2 empty")}, dead, nil, CheckError},
		{"KTMB answers nonsense", scan{found: k1}, map[string]string{"K1": "<html>"}, nil, CheckError},
		{"live ticket of a booking still in flight", scan{found: k1}, live, held("Recovering"), CheckError},
		{"live ticket of a refunded booking", scan{found: k1}, live, held("Cancelled"), CheckError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &zincStub{t: t, bookingBody: paidBooking("RequireManualIntervention", time.Hour), searchBody: tc.slot}
			c := paymentClient(t, stub, tc.scan, tc.prints)
			res := c.CheckBooking(context.Background(), testBookingId, true, time.Now(), nil)
			if res.Status != tc.want {
				t.Fatalf("got %+v", res)
			}
			assertNoTransitions(t, stub)
		})
	}
}

// attach only counts for a booking still in manual intervention
func TestCheckNeverAttachesOtherwise(t *testing.T) {
	for _, tc := range []struct {
		status string
		attach bool
	}{{"RequireManualIntervention", false}, {"Recovering", true}, {"Buying", true}, {"Completed", true}, {"Cancelled", true}} {
		stub := &zincStub{t: t, bookingBody: paidBooking(tc.status, time.Hour)}
		c := paymentClient(t, stub, scan{found: []foundTicket{{"K1", "T1"}}}, map[string]string{"K1": pdfBody})
		single, _ := scanReturning(&foundTicket{BookingNo: "K1", TicketNo: "T1"}, nil)
		res := c.CheckBooking(context.Background(), testBookingId, tc.attach, time.Now(), single)
		if res.Status != CheckFound || res.ClaimedBy != nil {
			t.Fatalf("%s: got %+v", tc.status, res)
		}
		assertNoTransitions(t, stub)
	}
}

// "give this ticket back" must never point at a ticket that is already cancelled
func TestCheckOfARefundedBookingOnlyReportsALiveTicket(t *testing.T) {
	for _, status := range []string{"Cancelled", "Refunded", "Duplicate"} {
		stub := &zincStub{t: t, bookingBody: paidBooking(status, 0)}
		c := paymentClient(t, stub, scan{found: []foundTicket{{"K1", "T1"}}}, map[string]string{"K1": ktmbCancelledBody})
		if res := c.CheckBooking(context.Background(), testBookingId, false, time.Now(), nil); res.Status != CheckNotFound {
			t.Fatalf("%s: got %+v", status, res)
		}
		assertNoTransitions(t, stub)
	}
}

// zinc's queue payload
func TestCheckRequestReadsAttach(t *testing.T) {
	var r checkRequest
	if err := json.Unmarshal([]byte(`{"checkId":"`+testBookingId+`","bookingId":"`+testBookingId+`","attach":true}`), &r); err != nil || !r.Attach {
		t.Fatalf("attach=%t err=%v", r.Attach, err)
	}
	r = checkRequest{}
	if err := json.Unmarshal([]byte(`{"checkId":"`+testBookingId+`","bookingId":"`+testBookingId+`"}`), &r); err != nil || r.Attach {
		t.Fatalf("an old zinc sends no attach: attach=%t err=%v", r.Attach, err)
	}
}
