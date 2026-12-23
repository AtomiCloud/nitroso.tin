package cmds

import (
	"context"

	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/lib/reserver"
	"go.opentelemetry.io/otel"
)

// Made-up tokens, easy to search for in the buyer's log
const (
	fakeSessionToken = "FAKE-SESSION-TOKEN-4711-NEVER-IN-A-LOG"
	fakeBookingToken = "FAKE-BOOKING-TOKEN-4711-NEVER-IN-A-LOG"
)

// queueFakeHold puts one made-up hold into the buyer's queue, as a reserver does after a win.
// No booking can be waiting for a train of 2020, so the buyer finds nothing to buy and tries
// to give the "seat" back with tokens that KTMB does not know.
func (state *State) queueFakeHold(ctx context.Context) error {
	encr := encryptor.NewSymEncryptor[reserver.ReserveDto](state.Config.Encryptor.Key, state.Logger)
	item, err := encr.EncryptAny(reserver.ReserveDto{UserData: fakeSessionToken, BookingData: fakeBookingToken,
		Direction: "JToW", Date: "01-01-2020", Time: "05:00:00"})
	if err != nil {
		return err
	}
	streamRedis := otelredis.New(state.Config.Cache["stream"])
	defer func() { _ = streamRedis.Close() }()
	queue := state.Config.Stream.Reserver
	added, err := streamRedis.QueuePush(ctx, otel.Tracer(state.Psm), queue, item)
	if err != nil {
		return err
	}
	state.Logger.Info().Str("queue", queue).Int64("queueLength", added.Val()).Msg("queued 1 made-up hold")
	return nil
}
