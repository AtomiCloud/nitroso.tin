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
		"opaque-quiet": `{"totalCount":3}`,
	}
	for name, tc := range map[string]struct {
		tokens []string // "" = nothing cached, "broken" = cannot be decrypted
		dryRun bool
		down   int  // KTMB does not answer this many logouts
		refuse bool // KTMB says no to the logout
		out    []string
		log    string
		fails  bool
	}{
		"ours, the same twice":            {tokens: []string{mine, mine, ""}, out: []string{mine}, log: "logged out 1 session(s)"},
		"dry run":                         {tokens: []string{mine}, dryRun: true, log: "belongs to --account"},
		"production's is never touched":   {tokens: []string{prod, mine}, out: []string{mine}, log: "SKIPPED token #1: account [o***@p***.com]"},
		"ours by KTMB's answer":           {tokens: []string{"opaque-mine"}, out: []string{"opaque-mine"}, log: "logged out 1 session(s)"},
		"production's by KTMB's answer":   {tokens: []string{"opaque-prod"}, log: "SKIPPED token #1"},
		"two accounts in the answer":      {tokens: []string{"opaque-both"}, log: "SKIPPED token #1"},
		"KTMB does not say whose":         {tokens: []string{"opaque-quiet"}, log: "account unknown"},
		"KTMB refuses the token":          {tokens: []string{"opaque-dead"}, log: "account unknown"},
		"KTMB down":                       {tokens: []string{"opaque-down"}, log: "account unknown"},
		"nothing cached":                  {tokens: []string{""}, log: "logged out 0 session(s)"},
		"logout works at the third try":   {tokens: []string{mine}, down: 2, out: []string{mine, mine, mine}, log: "logged out 1 session(s)"},
		"logout refused":                  {tokens: []string{mine}, refuse: true, out: []string{mine}, log: "logged out 0 session(s)", fails: true},
		"one unreadable, the next one ok": {tokens: []string{"broken", mine}, out: []string{mine}, log: "logged out 1 session(s)", fails: true},
	} {
		var out bytes.Buffer
		log := zerolog.New(&out)
		var ended []string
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
		for _, token := range tc.tokens {
			if token == "" {
				l.sources = append(l.sources, tokenSource{"x", is("", redis.Nil)})
			} else {
				l.sources = append(l.sources, tokenSource{"x", is(token, nil)})
			}
		}
		err := l.run()
		if !slices.Equal(ended, tc.out) || (err != nil) != tc.fails || !strings.Contains(out.String(), tc.log) {
			t.Errorf("%s: logged out %d tokens, err %v, log %s", name, len(ended), err, out.String())
		}
		for _, secret := range []string{mine, prod, "opaque-", "staging.com", "prod.com"} {
			if strings.Contains(out.String(), secret) {
				t.Errorf("%s: '%s' is in the log", name, secret)
			}
		}
	}
}
