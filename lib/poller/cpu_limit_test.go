package poller

import (
	"testing"

	"github.com/rs/zerolog"
)

func TestCPULimitOf(t *testing.T) {
	logger := zerolog.Nop()
	for value, want := range map[string]string{
		"":      "1", // as before the setting
		"1000m": "1",
		"4":     "4",
		"2":     "2",
		"400m":  "400m",
		"100m":  "1", // below the request: Kubernetes would refuse the pod
		"four":  "1",
		"-1":    "1",
	} {
		if got := cpuLimitOf(value, &logger); got.String() != want {
			t.Errorf("%q: limit %s, want %s", value, got.String(), want)
		}
	}
}
