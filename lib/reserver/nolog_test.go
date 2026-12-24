package reserver

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/rs/zerolog"
)

// reserverLog is what the reservers of the tests log
var reserverLog logBuffer

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// take returns what was logged since the last take
func (l *logBuffer) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer l.buf.Reset()
	return l.buf.String()
}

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

// The queue item is encrypted, but it holds the session token: the log only names the queue.
func TestTheQueueItemIsNotLogged(t *testing.T) {
	mr, k := miniredis.RunT(t), newFakeKtmb(t, 1)
	r := startReserver(t, k, mr, 1, false)
	reserverLog.take()
	if err := r.reserve(); err != nil {
		t.Fatal(err)
	}
	items, _ := mr.List("reserver")
	if len(items) != 1 {
		t.Fatalf("%d items in the queue", len(items))
	}
	var item struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(items[0]), &item); err != nil || len(item.Message) < 40 {
		t.Fatalf("unexpected item %q, %v", items[0], err)
	}
	text := reserverLog.take()
	if strings.Contains(text, item.Message[:20]) || strings.Contains(text, item.Message[len(item.Message)-20:]) {
		t.Errorf("the item is in the log: %s", text)
	}
	if !strings.Contains(text, `"queue":"reserver","queueLength":1`) {
		t.Errorf("queue and length are missing: %s", text)
	}
}
