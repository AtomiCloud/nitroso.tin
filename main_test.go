package main

import (
	"os"
	"regexp"
	"testing"

	"github.com/AtomiCloud/nitroso-tin/cmds"
)

// main.go must install the secrets hook, and every command it registers must be
// either checked by the hook or listed here as not needing the secrets.
func TestMainWiresSecretsHookAndClassifiesEveryCommand(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	if !regexp.MustCompile(`(?m)^\s*Before:\s*cmds\.RequireSecrets\(cfg\),`).MatchString(src) {
		t.Fatal("main.go does not install cmds.RequireSecrets as the app Before hook")
	}
	exempt := map[string]bool{"wallet-low-test": true, "cdc": true, "poller": true, "loginer": true,
		"reserver": true, "withdrawer": true, "manual-buy": true, "resend": true, "decrypt": true}
	// top-level commands sit at four tabs; flags and sub-commands are deeper
	re := regexp.MustCompile(`(?m)^\t{4}Name:\s+"([a-z-]+)"`)
	found := re.FindAllStringSubmatch(src, -1)
	if len(found) < 15 {
		t.Fatalf("found only %d commands; pattern out of date", len(found))
	}
	for _, m := range found {
		n := m[1]
		if n != "buyer" && !cmds.EnricherLoginCommands[n] && !exempt[n] {
			t.Errorf("command %q is not classified: add it to the hook or the exempt list", n)
		}
	}
}
