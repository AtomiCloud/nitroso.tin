package safelog

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	logOrError = regexp.MustCompile(`fmt\.Errorf\(|errors\.New\(|\.Strs?\("|\.Any\("|\.Msgf\(|\.Interface\("`)
	secret     = regexp.MustCompile(`\.Messages\b|\bmessages\)|\b(UserData|BookingData|PassengerData|PassportNumber|FullName|AccessKey|Password)\b`)
)

// TestNothingSecretReachesALogLine is crude on purpose: a line that logs or builds an error
// may only use KTMB's messages, a token, a password or a passenger through safelog.
func TestNothingSecretReachesALogLine(t *testing.T) {
	root := filepath.Join("..", "..")
	seen := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && strings.HasPrefix(entry.Name(), ".") && path != root {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		seen++
		for i, line := range strings.Split(string(raw), "\n") {
			if logOrError.MatchString(line) && secret.MatchString(line) && !strings.Contains(line, "safelog.") {
				t.Errorf("%s:%d: %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 50 {
		t.Errorf("only %d files read, wrong folder?", seen)
	}
}
