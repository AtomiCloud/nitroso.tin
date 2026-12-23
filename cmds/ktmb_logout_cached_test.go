package cmds

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

func TestLogoutTokens(t *testing.T) {
	is := func(value string, err error) func() (string, error) {
		return func() (string, error) { return value, err }
	}
	decrypt := func(s string) (string, error) {
		if s == "broken" {
			return "", errors.New("cannot decrypt")
		}
		return "token-" + s, nil
	}
	for name, tc := range map[string]struct {
		sources []tokenSource
		down    int  // KTMB is not reachable for this many calls
		refuse  bool // KTMB says no
		calls   int
		log     string
		fails   bool
	}{
		"the same token twice, one missing": {[]tokenSource{{"a", is("1", nil)}, {"b", is("1", nil)}, {"c", is("", redis.Nil)}}, 0, false, 1, "logged out 1 session(s)", false},
		"two sessions":                      {[]tokenSource{{"a", is("1", nil)}, {"b", is("2", nil)}}, 0, false, 2, "logged out 2 session(s)", false},
		"nothing cached":                    {[]tokenSource{{"a", is("", redis.Nil)}}, 0, false, 0, "logged out 0 session(s)", false},
		"KTMB down twice":                   {[]tokenSource{{"a", is("1", nil)}}, 2, false, 3, "logged out 1 session(s)", false},
		"KTMB refuses":                      {[]tokenSource{{"a", is("1", nil)}}, 0, true, 1, "logged out 0 session(s)", true},
		"one unreadable, the other goes on": {[]tokenSource{{"a", is("broken", nil)}, {"b", is("", errors.New("redis"))}, {"c", is("2", nil)}}, 0, false, 1, "logged out 1 session(s)", true},
	} {
		var out bytes.Buffer
		log := zerolog.New(&out)
		calls := 0
		err := logoutTokens(tc.sources, decrypt, func(token string) (res ktmb.GenericRes[*interface{}], err error) {
			calls++
			if !strings.HasPrefix(token, "token-") {
				t.Errorf("%s: logout with '%s'", name, token)
			}
			if calls <= tc.down {
				return res, errors.New("down")
			}
			res.Status = !tc.refuse
			return res, nil
		}, 0, &log)
		if calls != tc.calls || (err != nil) != tc.fails || !strings.Contains(out.String(), tc.log) {
			t.Errorf("%s: %d calls, err %v, log %s", name, calls, err, out.String())
		}
		if strings.Contains(out.String(), "token-") || err != nil && strings.Contains(err.Error(), "token-") {
			t.Errorf("%s: a token is in the log", name)
		}
	}
}
