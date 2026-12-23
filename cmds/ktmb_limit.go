package cmds

import (
	"context"
	"errors"
	"fmt"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/AtomiCloud/nitroso-tin/lib/ktmblimit"
	"github.com/urfave/cli/v2"
)

// KtmbLimitTest holds seats of a nearly empty train for some seconds with the enricher
// account of this environment, to measure KTMB's session limit. It never pays.
//
//	balance  login, print the wallet balance, logout
//	limit    how many holds and running calls KTMB allows
//	burst    two seats: 2 x calls at once against calls, then calls again after the first hold
//	lastseat a train with exactly 1 free seat: hold it, cancel, and see how fast it comes back
//
// Every run gives its holds back and logs out at the end, also after SIGTERM.
func (state *State) KtmbLimitTest(c *cli.Context) (err error) {
	log := state.Logger
	cfg := state.Config.Ktmb
	account := state.Config.Enricher
	test := c.String("test")
	if !slices.Contains([]string{"balance", "limit", "burst", "lastseat"}, test) {
		return fmt.Errorf("unknown test '%s'", test)
	}
	// the account has to be named: a pod with the wrong secret must not touch another one
	if account.Email == "" || account.Email != c.String("account") {
		return errors.New("--account is not the enricher account of this environment")
	}
	if app := state.Config.App; app.Landscape == "raichu" {
		return errors.New("not on production")
	}

	ctx, stop := signal.NotifyContext(c.Context, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	warm := ktmb.WarmConfig{FastTls: true}
	if test == "burst" {
		warm.PoolSize = c.Int("calls") // like 50 warm connections in each of the 7 reservers
	} else if test == "lastseat" {
		warm.PoolSize, warm.FastTls = 50, cfg.FastTls // one reserver as it is today
	}
	k := ktmb.New(cfg.ApiUrl, cfg.AppUrl, cfg.RequestSignature, log, nil, warm)

	login, err := k.Login(account.Email, account.Password)
	if err != nil {
		return err
	}
	if !login.Status || login.Data.UserData == "" {
		return fmt.Errorf("login refused: %v", login.Messages)
	}
	user := login.Data.UserData
	log.Info().Float64("balance", login.Data.EWalletAmount).Str("currency", login.Data.EWalletCurrency).Msg("Logged in")
	defer func() {
		for try := 0; try < 3; try++ {
			if out, e := k.Logout(user); e == nil && out.Status {
				log.Info().Msg("logged out")
				return
			}
			time.Sleep(time.Second)
		}
		log.Error().Msg("NOT LOGGED OUT")
		err = errors.Join(err, errors.New("not logged out"))
	}()
	if test == "balance" {
		return nil
	}

	train, err := findTrain(ctx, &k, user, c.String("dir"), c.String("date"), c.String("time"))
	if err != nil {
		return err
	}
	if minSeats := c.Int64("min-seats"); test != "lastseat" && train.seats < minSeats {
		return fmt.Errorf("only %d free seats, want %d: no customer may miss a seat because of the test", train.seats, minSeats)
	}
	log.Info().Str("dir", c.String("dir")).Str("date", c.String("date")).Str("time", c.String("time")).Int64("freeSeats", train.seats).Msg("Train")

	check := ktmblimit.New(&k, ktmblimit.Train{UserData: user, AppInfo: ktmbAppInfo, SearchData: train.search, TripData: train.trip}, ktmblimit.RealPauses, log)
	seats := func(ctx context.Context) (int64, error) {
		t, err := readTrain(ctx, &k, user, train.search, c.String("date"), c.String("time"))
		return t.seats, err
	}
	switch test {
	case "limit":
		err = check.Limit(ctx)
	case "burst":
		time.Sleep(5 * time.Second) // the warm pool fills in the background
		err = check.Burst(ctx, c.Int("rounds"), c.Int("calls"))
	case "lastseat":
		time.Sleep(5 * time.Second)
		err = check.LastSeat(ctx, c.Int("rounds"), seats)
	}

	// Read back: KTMB has no list of holds, but the free seats of the train show them
	if after, e := seats(context.WithoutCancel(ctx)); e != nil {
		log.Error().Err(e).Msg("Could not read the train back")
	} else {
		log.Info().Int("ourHolds", check.Held()).Int64("freeSeatsBefore", train.seats).Int64("freeSeatsAfter", after).Msg("Read back")
	}
	return err
}

type freeTrain struct {
	search, trip string
	seats        int64
}

// findTrain wants a date as yyyy-mm-dd, at least 3 days ahead
func findTrain(ctx context.Context, k *ktmb.Ktmb, user, dir, date, at string) (freeTrain, error) {
	day, err := time.Parse("2006-01-02", date)
	if err != nil {
		return freeTrain{}, err
	}
	if time.Until(day) < 72*time.Hour {
		return freeTrain{}, errors.New("the date must be at least 3 days ahead")
	}
	midnight := date + "T00:00:00"
	stations, err := k.StationsAllContext(ctx, user)
	if err != nil || !stations.Status {
		return freeTrain{}, errors.Join(fmt.Errorf("stations: %v", stations.Messages), err)
	}
	from, to := "37500", "37600"
	if dir == "WToJ" {
		from, to = to, from
	} else if dir != "JToW" {
		return freeTrain{}, fmt.Errorf("unknown direction '%s'", dir)
	}
	data := map[string]string{}
	for _, s := range stations.Data.Stations {
		data[s.ID] = s.StationData
	}
	search, err := k.SearchStationsContext(ctx, user, from, data[from], to, data[to], midnight, 1)
	if err != nil || !search.Status {
		return freeTrain{}, errors.Join(fmt.Errorf("search: %v", search.Messages), err)
	}
	return readTrain(ctx, k, user, search.Data.SearchData, date, at)
}

// readTrain is the call the pollers repeat
func readTrain(ctx context.Context, k *ktmb.Ktmb, user, search, date, at string) (freeTrain, error) {
	trips, err := k.TripContext(ctx, user, date+"T00:00:00", search)
	if err != nil || !trips.Status {
		return freeTrain{}, errors.Join(fmt.Errorf("trips: %v", trips.Messages), err)
	}
	for _, t := range trips.Data.Trips {
		if strings.Contains(t.DepartDateTime, "T"+at) {
			return freeTrain{search: search, trip: t.TripData, seats: t.Seat}, nil
		}
	}
	return freeTrain{}, fmt.Errorf("no train at '%s'", at)
}
