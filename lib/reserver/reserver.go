package reserver

import (
	"context"
	"errors"
	"fmt"
	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/enricher"
	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/lib/safelog"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/AtomiCloud/nitroso-tin/system/telemetry"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel"
	"sync/atomic"
	"time"
)

type Client struct {
	ktmb             ktmb.Ktmb
	logger           *zerolog.Logger
	reserver         config.ReserverConfig
	stream           config.StreamConfig
	appInfo          string
	fromLogin        chan LoginStore
	fromCount        chan Count
	fromDiff         chan Diff
	mainRedis        *otelredis.OtelRedis
	streamRedis      *otelredis.OtelRedis
	encr             encryptor.Encryptor[ReserveDto]
	otelConfigurator *telemetry.OtelConfigurator
	psm              string
	loc              *time.Location
	// arm says which engine a seat change gets (reserver.stopAfterWin, reserver.experiment)
	arm func(time.Time) string
	// wins is nil unless reserver.stopAfterWin is on
	wins *Wins
	// demand is the newest count, for the tries that run beside the main loop
	demand atomic.Pointer[Count]
}

// errNotNeeded: KTMB gave the seat, but every booking already had one
var errNotNeeded = errors.New("seat not needed, given back")

// giveBackTimeout bounds the KTMB cancel of a seat nobody needs
const giveBackTimeout = 5 * time.Second

type DiffNormalizer struct {
	Count   int
	Delta   int
	Instant time.Time
}

type DeferredBuy struct {
	Direction string
	Date      string
	Time      string
	Instant   time.Time
}

type ReserveDto struct {
	UserData      string `json:"userData"`
	BookingData   string `json:"bookingData"`
	PassengerData string `json:"passengerData"`
	Direction     string `json:"direction"`
	Date          string `json:"date"`
	Time          string `json:"time"`
}

// MarshalZerologObject: a log line never gets more than the train. UserData is the
// session token of the account that pays.
func (d ReserveDto) MarshalZerologObject(e *zerolog.Event) {
	e.Str("dir", d.Direction).Str("date", d.Date).Str("time", d.Time)
}

func New(k ktmb.Ktmb, logger *zerolog.Logger, mainRedis, streamRedis *otelredis.OtelRedis, encr encryptor.Encryptor[ReserveDto],
	reserver config.ReserverConfig, stream config.StreamConfig, appInfo string, otelConfigurator *telemetry.OtelConfigurator,
	psm string, loc *time.Location,
	fromLogin chan LoginStore, fromCount chan Count, fromDiff chan Diff) *Client {
	return &Client{
		ktmb:             k,
		stream:           stream,
		mainRedis:        mainRedis,
		streamRedis:      streamRedis,
		logger:           logger,
		reserver:         reserver,
		appInfo:          appInfo,
		fromLogin:        fromLogin,
		fromCount:        fromCount,
		fromDiff:         fromDiff,
		otelConfigurator: otelConfigurator,
		encr:             encr,
		psm:              psm,
		loc:              loc,
		arm:              func(time.Time) string { return armOld },
	}
}

// WithWins turns on the new engine for the seat changes the settings give it
func (c *Client) WithWins(w *Wins, cfg config.ReserverConfig) error {
	arm, err := newArm(cfg)
	if err != nil {
		return err
	}
	c.wins, c.arm = w, arm
	// a typo in newPods would leave every pod on the old engine: this line shows it
	c.logger.Info().Str("pod", cfg.Group).Str("arm", arm(time.Now())).Any("experiment", cfg.Experiment).Msg("Reserver engine")
	return nil
}

// updateDemand keeps a private copy of the count for the tries (only when they need it)
func (c *Client) updateDemand(count Count) {
	if c.wins == nil {
		return
	}
	c.wins.NewDemand()
	own := copyCount(count)
	c.demand.Store(&own)
}

// enough says that a running try may stop: every needed seat of the train is won already
func (c *Client) enough(ctx context.Context, arm, direction, date, t string) bool {
	if arm != armNew {
		return false
	}
	demand := (*c.demand.Load())[direction][date][t]
	return c.wins.Open(ctx, slotKey(direction, date, t)) >= demand
}

func (c *Client) Start(ctx context.Context) error {
	c.logger.Info().Msg("Preparing Reserver")

	normalizer := make(map[string]map[string]map[string]*DiffNormalizer)

	var loginCache LoginStore = <-c.fromLogin
	var counterCache Count = <-c.fromCount
	c.updateDemand(counterCache)

	deferred := make([]DeferredBuy, 0)

	c.logger.Info().Msg("Starting Reserver")
	for {
		select {
		case counter := <-c.fromCount:
			counterCache = counter
			c.updateDemand(counter)
			c.logger.Info().
				Msg("counter updated")
		case login := <-c.fromLogin:
			loginCache = login
			c.logger.Info().
				Msg("Login updated")

			now := time.Now()
			c.logger.Info().Any("deferred", deferred).Msg("before login process")
			filtered := make([]DeferredBuy, 0)
			for _, b := range deferred {
				c.logger.Info().Any("deferred", b).Msg("in login process")
				if now.Sub(b.Instant) < time.Minute*5 {
					filtered = c.reserveProcess(ctx, loginCache, now, b.Direction, b.Date, b.Time, filtered)
				}
			}
			deferred = filtered
			c.logger.Info().Any("deferred", deferred).Msg("after login process")
		case diff := <-c.fromDiff:
			diffTime := fmt.Sprintf("%s:00", diff.Time)
			now := time.Now()
			arm := c.arm(now)

			newDiff := DiffNormalizer{
				Count:   diff.Delta.Count,
				Delta:   diff.Delta.Delta,
				Instant: now,
			}

			if normalizer[diff.Direction] == nil {
				normalizer[diff.Direction] = make(map[string]map[string]*DiffNormalizer)
			}
			if normalizer[diff.Direction][diff.Date] == nil {
				normalizer[diff.Direction][diff.Date] = make(map[string]*DiffNormalizer)
			}

			prevLatest := normalizer[diff.Direction][diff.Date][diffTime]
			repeat := prevLatest != nil && now.Sub(prevLatest.Instant) < time.Millisecond*600
			if repeat && arm == armOld {
				// if the latest diff is less than 600ms ago, skip, but update the latest diff
				normalizer[diff.Direction][diff.Date][diffTime] = &newDiff
				continue
			}

			// repeat: a burst that only the new engine sends. The A/B test counts its wins apart.
			c.logger.Info().Str("arm", arm).Bool("repeat", repeat).Any("diff", diff).Any("newDiff", newDiff).Msg("Diff received")

			// update the latest diff
			normalizer[diff.Direction][diff.Date][diffTime] = &newDiff

			// only continue if the delta more than 0
			if diff.Delta.Count < 1 {
				continue
			}

			// what we need
			needed := counterCache[diff.Direction][diff.Date][diffTime]
			if arm == armNew {
				needed -= c.wins.Open(ctx, slotKey(diff.Direction, diff.Date, diffTime))
			}

			// what we should buy, should be min(needed, diff.Delta.Count)
			buy := needed
			if diff.Delta.Delta < needed {
				buy = diff.Delta.Delta
			}
			c.logger.Info().Str("arm", arm).Msgf("Need to reserve %d tickets and there are %d tickets available. We will attempt to buy %d tickets.", needed, diff.Delta.Delta, buy)

			// foreach, we buy
			for i := 0; i < buy; i++ {
				c.logger.Info().Any("deferred", deferred).Str("time", diffTime).Str("date", diff.Date).Str("dir", diff.Direction).Msg("before reserve process")
				deferred = c.reserveProcess(ctx, loginCache, now, diff.Direction, diff.Date, diffTime, deferred)
				c.logger.Info().Any("deferred", deferred).Str("time", diffTime).Str("date", diff.Date).Str("dir", diff.Direction).Msg("after reserve process")
			}
		}

	}

}

func (c *Client) reserveProcess(ctx context.Context, loginCache LoginStore, n time.Time, direction, date, t string, deferred []DeferredBuy) []DeferredBuy {
	if loginCache.Find[direction] == nil {
		loginCache.Find[direction] = make(map[string]map[string]enricher.FindRes)
	}
	if loginCache.Find[direction][date] == nil {
		loginCache.Find[direction][date] = make(map[string]enricher.FindRes)
	}
	find := loginCache.Find[direction][date][t]
	if find.TripData == "" {
		c.logger.Error().Msg("Trip data is empty")
		deferred = append(deferred, DeferredBuy{
			Direction: direction,
			Date:      date,
			Time:      t,
			Instant:   n,
		})
		return deferred
	}

	tn := time.Now()
	isM := c.isMaintenance(tn)
	attempt := c.reserver.NormalAttempts
	concurrency := c.reserver.NormalConcurrency
	if isM {
		attempt = c.reserver.MaintenanceAttempts
		concurrency = c.reserver.MaintenanceConcurrency
	}

	arm := c.arm(n)
	term := make(chan bool, concurrency)
	for replica := 0; replica < concurrency; replica++ {
		go func(term chan bool, ct context.Context, replica int, userData, searchData, tripData string) {
			_, err := c.blockIfMaintenance()
			if err != nil {
				c.logger.Error().Err(err).Int("replica", replica).Str("time", t).Str("date", date).Str("dir", direction).Msg("Failed to block if maintenance")
				return
			}

			c.logger.Info().Str("arm", arm).Int("replica", replica).Msg("Starting reserve")
			for i := 0; i < attempt; i++ {
				select {
				case <-term:
					c.logger.Info().Int("attempt", i).Str("time", t).Str("date", date).Str("dir", direction).Int("replica", replica).Msg("Received term signal from local replicas")
					term <- true
					c.logger.Info().Int("attempt", i).Str("time", t).Str("date", date).Str("dir", direction).Int("replica", replica).Msg("Re-Emitted Term Signal")
					return
				default:
					if c.enough(ct, arm, direction, date, t) {
						c.logger.Info().Str("arm", arm).Int("attempt", i).Str("time", t).Str("date", date).Str("dir", direction).Int("replica", replica).Msg("Every needed seat is won, stopping")
						return
					}
					err = c.reserve(ct, arm, direction, date, t, userData, searchData, tripData)
					if errors.Is(err, errNotNeeded) {
						term <- true
						return
					}
					if err != nil {
						c.logger.Error().Err(err).Str("arm", arm).Str("time", t).Str("date", date).Str("dir", direction).Int("replica", replica).Int("attempt", i).Msg("Failed to reserve")
					} else {
						c.logger.Info().Str("arm", arm).Str("time", t).Str("date", date).Str("dir", direction).Int("attempt", i).Int("replica", replica).Msg("Successfully booked")
						term <- true
						c.logger.Info().Str("time", t).Str("date", date).Str("dir", direction).Int("attempt", i).Int("replica", replica).Msg("Emitted Term Signal")
						return
					}
				}
			}
		}(term, ctx, replica, loginCache.UserData, find.SearchData, find.TripData)
	}

	return deferred
}

func (c *Client) blockIfMaintenance() (bool, error) {
	n := time.Now()
	m := c.isMaintenance(n)
	c.logger.Info().Bool("maintenance", m).Msg("Maintenance")
	if m {
		c.logger.Info().Msg("Maintenance is on, blocking till maintenance is over")
		till, err := c.maintenanceOver(n)
		if err != nil {
			c.logger.Error().Err(err).Msg("Failed to calculate maintenance over")
			return false, err
		}
		time.Sleep(time.Until(till))
	}
	return m, nil
}

func (c *Client) isMaintenance(t time.Time) bool {

	timeNow := t.In(c.loc)

	h := timeNow.Hour()
	m := timeNow.Minute()
	s := timeNow.Second()

	return h == 23 || (h == 0 && m < 14) || (h == 0 && m == 14 && s <= 55)
}

func (c *Client) maintenanceOver(t time.Time) (time.Time, error) {

	now := t.In(c.loc)

	targetTime, err := time.ParseInLocation("2006-01-02 15:04:05", now.Format("2006-01-02")+" 00:14:59", c.loc)
	if err != nil {
		c.logger.Error().Err(err).Msg("Failed to parse time")
		return now, err
	}

	if now.After(targetTime) {
		targetTime = targetTime.Add(24 * time.Hour)
	}

	if now.After(targetTime) {
		targetTime = targetTime.Add(24 * time.Hour)
	}
	return targetTime, nil
}

func (c *Client) reserve(ctx context.Context, arm, direction, date, t, userData, searchData, tripData string) error {

	reserve, err := c.ktmb.Reserve(userData, c.appInfo, searchData, tripData)
	if err != nil {
		c.logger.Error().Err(err).Str("date", date).Str("time", t).Str("dir", direction).Msg("Failed to reserve")
		return err
	}
	if !reserve.Status {
		e := fmt.Errorf("failed to reserve")
		c.logger.Error().Err(e).Str("arm", arm).Strs("errors", safelog.Refusals(reserve.Messages)).Str("date", date).Str("time", t).Str("dir", direction).Msg("Failed to reserve")
		return e
	}

	queued := false
	if arm == armNew {
		if c.giveBackIfNotNeeded(ctx, direction, date, t, userData, reserve.Data.BookingData) {
			return errNotNeeded
		}
		defer func() {
			if !queued {
				c.wins.Drop(ctx, slotKey(direction, date, t), reserve.Data.BookingData)
			}
		}()
	}

	dto := ReserveDto{
		UserData:    userData,
		BookingData: reserve.Data.BookingData,
		Direction:   direction,
		Date:        date,
		Time:        t,
	}

	encrypted, err := c.encr.EncryptAny(dto)
	if err != nil {
		c.logger.Error().Err(err).Msg("Failed to encrypt")
		return err
	}

	shutdown, err := c.otelConfigurator.Configure(ctx)
	if err != nil {
		c.logger.Error().Err(err).Msg("Failed to configure telemetry")
		return err
	}

	defer func() {
		deferErr := shutdown(ctx)
		if deferErr != nil {
			panic(deferErr)
		}
	}()

	tracer := otel.Tracer(c.psm)
	ctx, span := tracer.Start(ctx, "Reserver notify buyer start")
	defer span.End()

	add, err := c.streamRedis.QueuePush(ctx, tracer, c.stream.Reserver, encrypted)
	if err != nil {
		c.logger.Error().Err(err).Msg("Failed to add to queue")
		return err
	}
	queued = true
	c.logger.Info().Str("arm", arm).Str("queue", c.stream.Reserver).Int64("queueLength", add.Val()).Msg("added to queue")
	return nil
}

// giveBackIfNotNeeded lists the new win, or cancels it at KTMB when other wins already
// cover the demand. false = keep the seat: it is needed, or we cannot be sure, and then
// the buyer decides as before (it gives back a seat without a booking).
func (c *Client) giveBackIfNotNeeded(ctx context.Context, direction, date, t, userData, bookingData string) bool {
	// the demand is read BEFORE the wins, and updateDemand calls NewDemand BEFORE it stores
	// the next one: so a win never counts against a demand its booking already left
	demand := (*c.demand.Load())[direction][date][t]
	if c.wins.AddIfNeeded(ctx, slotKey(direction, date, t), bookingData, demand) {
		return false
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), giveBackTimeout)
	defer cancel()
	res, err := c.ktmb.CancelContext(cctx, userData, bookingData)
	if err != nil || !res.Status {
		// it stays off the list: KTMB may have cancelled it, and a dead seat must never count
		c.logger.Warn().Ctx(ctx).Err(err).Strs("errors", safelog.Refusals(res.Messages)).Str("date", date).Str("time", t).Str("dir", direction).Msg("Could not give back a seat nobody needs, leaving it to the buyer")
		return false
	}
	c.logger.Info().Ctx(ctx).Str("arm", armNew).Int("demand", demand).Str("date", date).Str("time", t).Str("dir", direction).Msg("Seat not needed, given back at once")
	return true
}
