package reserver

import (
	"testing"
	"time"

	"github.com/AtomiCloud/nitroso-tin/system/config"
)

func TestTheSettingsChooseTheEngine(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg     config.ReserverConfig
		want    string
		wantErr bool
	}{
		"default":                         {cfg: config.ReserverConfig{Group: "tin-reserver-6"}, want: armOld},
		"on":                              {cfg: config.ReserverConfig{StopAfterWin: true}, want: armNew},
		"off beats the experiment":        {cfg: config.ReserverConfig{Group: "tin-reserver-6", Experiment: config.ExperimentConfig{NewPods: []string{"tin-reserver-6"}}}, want: armOld},
		"a listed pod":                    {cfg: config.ReserverConfig{StopAfterWin: true, Group: "tin-reserver-6", Experiment: config.ExperimentConfig{NewPods: []string{"tin-reserver-6"}}}, want: armNew},
		"a pod that is not listed":        {cfg: config.ReserverConfig{StopAfterWin: true, Group: "tin-reserver-5", Experiment: config.ExperimentConfig{NewPods: []string{"tin-reserver-6"}}}, want: armOld},
		"pods and blocks are not allowed": {cfg: config.ReserverConfig{StopAfterWin: true, Experiment: config.ExperimentConfig{NewPods: []string{"x"}, BlockMinutes: 45}}, wantErr: true},
		"negative blocks":                 {cfg: config.ReserverConfig{StopAfterWin: true, Experiment: config.ExperimentConfig{BlockMinutes: -1}}, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			arm, err := newArm(tc.cfg)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
			if err == nil && arm(time.Now()) != tc.want {
				t.Errorf("got %s, want %s", arm(time.Now()), tc.want)
			}
		})
	}
}

// Blocks come in pairs, one of each engine, so both get the same hours. Which one is
// first must look random, and every pod must come to the same answer.
func TestTheEnginesTakeTurnsByTheClock(t *testing.T) {
	cfg := config.ReserverConfig{StopAfterWin: true, Experiment: config.ExperimentConfig{BlockMinutes: 45, Seed: "a"}}
	a, err := newArm(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Group = "another-pod"
	b, _ := newArm(cfg)
	block := 45 * time.Minute
	start := time.Unix(0, 0).Add(20000 * 2 * block)
	const pairs = 1000
	newFirst, repeats, last := 0, 0, ""
	for i := 0; i < pairs; i++ {
		at := start.Add(time.Duration(2*i) * block)
		first, second := a(at), a(at.Add(block))
		if first == second {
			t.Fatalf("pair %d is %s twice", i, first)
		}
		if a(at.Add(block-time.Second)) != first || b(at) != first {
			t.Fatalf("pair %d: not the same engine for the whole block and every pod", i)
		}
		if first == armNew {
			newFirst++
		}
		if first == last {
			repeats++
		}
		last = first
	}
	if newFirst < 430 || newFirst > 570 || repeats < 430 || repeats > 570 {
		t.Errorf("not random: new first in %d, same order as before in %d of %d pairs", newFirst, repeats, pairs)
	}
}
