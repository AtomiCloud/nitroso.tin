package prober

import (
	"context"
	"errors"
	"testing"
	"time"
)

// KTMB is closed from 23:00 to 00:15 Singapore time, that is 15:00 to 16:15 UTC
func TestMaintenanceIsInSingaporeTime(t *testing.T) {
	singapore := time.FixedZone("SGT", 8*3600)
	for utc, closed := range map[string]bool{
		"14:59:59": false, "15:00:00": true, "15:59:59": true, "16:00:00": true, "16:14:50": true, "16:15:00": false,
		"23:00:00": false, "23:30:00": false, "00:10:00": false, // the same hours in UTC are the morning there
	} {
		now, err := time.Parse(time.DateTime, "2027-01-01 "+utc)
		if err != nil {
			t.Fatal(err)
		}
		runner := &Runner{location: singapore, now: func() time.Time { return now }}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		waited := errors.Is(runner.waitForMaintenance(ctx), context.DeadlineExceeded)
		cancel()
		if waited != closed {
			t.Errorf("%s UTC: waited %v, want %v", utc, waited, closed)
		}
	}
}
