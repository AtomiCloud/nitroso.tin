package reserver

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestAReserveDtoNeverPutsItsTokensIntoTheLog(t *testing.T) {
	dto := ReserveDto{UserData: "session-token", BookingData: "booking-token", PassengerData: "passport", Direction: "JToW", Date: "01-02-2027", Time: "05:30:00"}
	var out bytes.Buffer
	log := zerolog.New(&out)
	log.Info().Any("a", dto).Interface("b", &dto).Object("c", dto).Msg("")
	for _, secret := range []string{"session-token", "booking-token", "passport"} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("%s is in the log: %s", secret, out.String())
		}
	}
	if strings.Count(out.String(), "05:30:00") != 3 {
		t.Errorf("the train is missing: %s", out.String())
	}
}
