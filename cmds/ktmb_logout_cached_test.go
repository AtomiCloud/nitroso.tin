package cmds

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

func TestLogoutCached(t *testing.T) {
	is := func(value string, err error) func() (string, error) {
		return func() (string, error) { return value, err }
	}
	jwt := func(email string) string {
		return "head." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"`+email+`","n":1}`)) + ".sign"
	}
	mine, prod := jwt("Me@staging.com"), jwt("owner@prod.com")
	// what KTMB's ticket list says for a token that says nothing itself
	answers := map[string]string{
		"opaque-mine":  `{"totalCount":0,"shareBookingEmail":"me@staging.com"}`,
		"opaque-prod":  `{"totalCount":200,"shareBookingEmail":"owner@prod.com"}`,
		"opaque-both":  `{"shareBookingEmail":"owner@prod.com","x":"me@staging.com"}`,
		"opaque-quiet": `{"totalCount":3,"bookings":[{},{},{}]}`,
		"opaque-empty": `{"totalCount":0,"bookings":[],"shareBookingEmail":null}`,
		"opaque-field": `{"bookings":[]}`,
		"opaque-text":  `{"totalCount":"0","bookings":[]}`,
		"opaque-obj":   `{"totalCount":0,"bookings":{}}`,
		"opaque-esc":   `{"totalCount":0,"bookings":[],"shareBookingEmail":"owner\u0040prod.com"}`,
		"opaque-null":  `{"totalCount":0,"bookings":null}`,
		"opaque-odd":   `{"totalCount":0,"bookings":[{}]}`,
	}
	for name, tc := range map[string]struct {
		tokens  []string // "" = nothing cached, "broken" = cannot be decrypted
		dryRun  bool
		down    int    // KTMB does not answer this many logouts
		refuse  bool   // KTMB says no to the logout
		approve string // the fingerprint of this token is approved
		out     []string
		log     string
		fails   bool
	}{
		"ours, the same twice":            {tokens: []string{mine, mine, ""}, out: []string{mine}, log: "logged out 1 session(s)"},
		"dry run":                         {tokens: []string{mine}, dryRun: true, log: "can be logged out (proven)"},
		"production's is never touched":   {tokens: []string{prod, mine}, out: []string{mine}, log: "SKIPPED token #1: account [o***@p***.com]"},
		"ours by KTMB's answer":           {tokens: []string{"opaque-mine"}, out: []string{"opaque-mine"}, log: "logged out 1 session(s)"},
		"production's by KTMB's answer":   {tokens: []string{"opaque-prod"}, log: "SKIPPED token #1"},
		"two accounts in the answer":      {tokens: []string{"opaque-both"}, log: "SKIPPED token #1"},
		"KTMB does not say whose":         {tokens: []string{"opaque-quiet"}, log: "account unknown"},
		"no bookings, not approved":       {tokens: []string{"opaque-empty"}, log: "account unknown"},
		"no bookings, approved":           {tokens: []string{"opaque-empty", "opaque-quiet"}, approve: "opaque-empty", out: []string{"opaque-empty"}, log: "logged out 1 session(s)"},
		"approved, dry run":               {tokens: []string{"opaque-empty"}, approve: "opaque-empty", dryRun: true, log: "can be logged out (approved"},
		"another one approved":            {tokens: []string{"opaque-empty"}, approve: "opaque-quiet", log: "account unknown"},
		"approved, but has bookings":      {tokens: []string{"opaque-quiet"}, approve: "opaque-quiet", log: "did not say that it has no bookings"},
		"approved, count is a text":       {tokens: []string{"opaque-text"}, approve: "opaque-text", log: "did not say that it has no bookings"},
		"approved, bookings no list":      {tokens: []string{"opaque-obj"}, approve: "opaque-obj", log: "did not say that it has no bookings"},
		"approved, escaped other address": {tokens: []string{"opaque-esc"}, approve: "opaque-esc", log: "SKIPPED token #1: account [o***@p***.com]"},
		"approved, count missing":         {tokens: []string{"opaque-field"}, approve: "opaque-field", log: "did not say that it has no bookings"},
		"approved, the list is null":      {tokens: []string{"opaque-null"}, approve: "opaque-null", out: []string{"opaque-null"}, log: "logged out 1 session(s)"},
		"approved, count and list differ": {tokens: []string{"opaque-odd"}, approve: "opaque-odd", log: "did not say that it has no bookings"},
		"approved, but production's":      {tokens: []string{"opaque-prod"}, approve: "opaque-prod", log: "SKIPPED token #1: account [o***@p***.com]"},
		"approved, KTMB down":             {tokens: []string{"opaque-down"}, approve: "opaque-down", log: "did not say that it has no bookings"},
		"KTMB refuses the token":          {tokens: []string{"opaque-dead"}, log: "account unknown"},
		"KTMB down":                       {tokens: []string{"opaque-down"}, log: "account unknown"},
		"nothing cached":                  {tokens: []string{""}, log: "logged out 0 session(s)"},
		"logout works at the third try":   {tokens: []string{mine}, down: 2, out: []string{mine, mine, mine}, log: "logged out 1 session(s)"},
		"logout refused":                  {tokens: []string{mine}, refuse: true, out: []string{mine}, log: "logged out 0 session(s)", fails: true},
		"one unreadable, the next one ok": {tokens: []string{"broken", mine}, out: []string{mine}, log: "logged out 1 session(s)", fails: true},
	} {
		var out bytes.Buffer
		log := zerolog.New(&out)
		var ended, forgotten []string
		// every place only knows its own value, like a key in Redis
		forget := func(own string) func(string) error {
			return func(encrypted string) error {
				if own != encrypted {
					t.Errorf("%s: the wrong place was cleaned", name)
				}
				forgotten = append(forgotten, encrypted)
				return nil
			}
		}
		l := logoutCached{account: "me@staging.com", dryRun: tc.dryRun, log: &log,
			decrypt: func(s string) (string, error) {
				if s == "broken" {
					return "", errors.New("cannot decrypt")
				}
				return s, nil
			},
			tickets: func(token string) (res ktmb.GenericRes[json.RawMessage], err error) {
				if token == "opaque-down" {
					return res, errors.New("down")
				}
				if data, ok := answers[token]; ok {
					res.Status, res.Data = true, json.RawMessage(data)
				}
				return res, nil
			},
			logout: func(token string) (res ktmb.GenericRes[*interface{}], err error) {
				ended = append(ended, token)
				if len(ended) <= tc.down {
					return res, errors.New("down")
				}
				res.Status = !tc.refuse
				return res, nil
			},
		}
		if tc.approve != "" {
			l.approved = fingerprint(tc.approve)
		}
		for _, token := range tc.tokens {
			if token == "" {
				l.sources = append(l.sources, tokenSource{"x", is("", redis.Nil), forget("")})
			} else {
				l.sources = append(l.sources, tokenSource{"x", is(token, nil), forget(token)})
			}
		}
		err := l.run()
		if !slices.Equal(ended, tc.out) || (err != nil) != tc.fails || !strings.Contains(out.String(), tc.log) {
			t.Errorf("%s: logged out %d tokens, err %v, log %s", name, len(ended), err, out.String())
		}
		// a token leaves Redis only after a confirmed logout, and then from every place it was in
		for _, token := range tc.tokens {
			confirmed := !tc.refuse && slices.Contains(ended, token)
			if slices.Contains(forgotten, token) != confirmed {
				t.Errorf("%s: forgotten %d tokens, logged out %d", name, len(forgotten), len(ended))
			}
		}
		for _, secret := range []string{mine, prod, "opaque-", "staging.com", "prod.com"} {
			if strings.Contains(out.String(), secret) {
				t.Errorf("%s: '%s' is in the log", name, secret)
			}
		}
	}
}

func TestPrintFingerprints(t *testing.T) {
	var out bytes.Buffer
	log := zerolog.New(&out)
	var reads []string
	err := printFingerprints([]string{"login", "user", "gone", "down", "broken"}, func(key string) (string, error) {
		reads = append(reads, key)
		switch key {
		case "gone":
			return "", redis.Nil
		case "down":
			return "", errors.New("redis is down")
		}
		return "encrypted-" + key, nil
	}, func(s string) (string, error) {
		if s == "encrypted-broken" {
			return "", errors.New("cannot decrypt")
		}
		return "the-session-token", nil
	}, &log)
	if err == nil || len(reads) != 5 {
		t.Errorf("err %v, reads %v", err, reads)
	}
	if n := strings.Count(out.String(), `"fingerprint":"`+fingerprint("the-session-token")+`","length":17`); n != 2 {
		t.Errorf("%d fingerprints: %s", n, out.String())
	}
	if strings.Contains(out.String()+err.Error(), "the-session") || strings.Contains(out.String()+err.Error(), "encrypted-") {
		t.Errorf("a token is in the output: %s %v", out.String(), err)
	}
}
