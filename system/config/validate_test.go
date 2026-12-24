package config

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestValidateEnricherLoginRequiresAnEmail(t *testing.T) {
	for name, c := range map[string]struct {
		email   string
		wantErr bool
	}{"empty": {"", true}, "blank": {"   ", true}, "set": {"someone@example.test", false}} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			var cfg RootConfig
			cfg.Enricher.Email = c.email

			// Act
			err := cfg.ValidateEnricherLogin()

			// Assert
			if c.wantErr != (err != nil) {
				t.Fatalf("wantErr=%v got %v", c.wantErr, err)
			}
			if err != nil && !strings.Contains(err.Error(), "enricher.email") {
				t.Fatalf("error must name the key: %v", err)
			}
		})
	}
}

func TestValidateBuyerContactRequired(t *testing.T) {
	for name, c := range map[string]struct {
		v       string
		wantErr bool
	}{"empty": {"", true}, "blank": {"  ", true}, "set": {"+10000000000", false}} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			var cfg RootConfig
			cfg.Buyer.ContactNumber = c.v

			// Act
			err := cfg.ValidateBuyerContact()

			// Assert
			if c.wantErr != (err != nil) {
				t.Fatalf("wantErr=%v got %v", c.wantErr, err)
			}
			if err != nil && !strings.Contains(err.Error(), "buyer.contactNumber") {
				t.Fatalf("error must name the key: %v", err)
			}
		})
	}
}

// The committed base settings must not carry a contact number or an enricher
// email: they come from Secrets (ATOMI_BUYER__CONTACTNUMBER, ATOMI_ENRICHER__EMAIL).
func TestCommittedBaseSettingsCarryNoContactData(t *testing.T) {
	for _, base := range []string{"../../config/app", "../../infra/consumer_chart/app"} {
		cfg, err := (&Loader{Landscape: "lapras", BaseConfig: base}).Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Buyer.ContactNumber != "" {
			t.Errorf("%s commits buyer.contactNumber (value not shown)", base)
		}
		if cfg.Enricher.Email != "" {
			t.Errorf("%s commits enricher.email in settings/lapras (value not shown)", base)
		}
	}
}

// No committed settings or Go file may carry an E.164 phone number (other than
// the fake +10000000000) or a gmail address: those come from Secrets.
func TestRepoCarriesNoPersonalContactData(t *testing.T) {
	phone := regexp.MustCompile(`\+[1-9][0-9]{9,14}\b`)
	gmail := regexp.MustCompile(`(?i)[A-Za-z0-9._%+-]+@gmail\.com`)
	var offenders []string
	_ = filepath.Walk("../..", func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			if n := info.Name(); n == ".git" || n == "node_modules" || n == "reports" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(p) == ".tgz" {
			// packed charts hide text from a plain scan: open them (and nested ones)
			raw, _ := os.ReadFile(p)
			for _, o := range scanTgz(raw, phone, gmail) {
				// zinc root-charts still pack the old gmail; zinc must be fixed first, then new versions pinned here
				if o == "gmail address" && (strings.HasSuffix(p, "root-chart-1.18.0.tgz") || strings.HasSuffix(p, "root-chart-1.9.3.tgz")) {
					continue
				}
				offenders = append(offenders, p+": "+o)
			}
			return nil
		}
		ext := filepath.Ext(p)
		if ext != ".yaml" && ext != ".yml" && ext != ".go" && ext != ".json" && ext != ".md" {
			return nil
		}
		if strings.HasSuffix(p, "validate_test.go") || strings.Contains(p, "lib/zinc/") {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, m := range phone.FindAllString(string(b), -1) {
			if m != "+10000000000" && !strings.HasPrefix(m, "+650000") { // obvious fakes
				offenders = append(offenders, p+": phone number")
			}
		}
		if gmail.Match(b) && !strings.HasSuffix(p, "settings.pichu.yaml") { // pichu: dev KTMB account, kept on purpose
			offenders = append(offenders, p+": gmail address")
		}
		return nil
	})
	if len(offenders) > 0 {
		t.Fatalf("personal contact data committed (values not shown): %v", offenders)
	}
}

// scanTgz returns the kinds of personal data found in any file inside a tgz, including nested tgz files.
func scanTgz(raw []byte, phone, gmail *regexp.Regexp) []string {
	var out []string
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		b, _ := io.ReadAll(tr)
		if strings.HasSuffix(h.Name, ".tgz") {
			out = append(out, scanTgz(b, phone, gmail)...)
			continue
		}
		for _, m := range phone.FindAllString(string(b), -1) {
			if m != "+10000000000" && !strings.HasPrefix(m, "+650000") {
				out = append(out, "phone number")
			}
		}
		if gmail.Match(b) && !strings.HasSuffix(h.Name, "settings.pichu.yaml") {
			out = append(out, "gmail address")
		}
	}
	return out
}

// The packed golang-chart must carry neither value (it once did).
func TestPackedGolangChartCarriesNoContactData(t *testing.T) {
	raw, err := os.ReadFile("../../infra/root_chart/charts/golang-chart-0.1.0.tgz")
	if err != nil {
		t.Fatal(err)
	}
	phone := regexp.MustCompile(`\+[1-9][0-9]{9,14}\b`)
	gmail := regexp.MustCompile(`(?i)[A-Za-z0-9._%+-]+@gmail\.com`)
	if o := scanTgz(raw, phone, gmail); len(o) > 0 {
		t.Fatalf("golang-chart tgz carries personal data (values not shown): %v", o)
	}
}

// Env vars reach the config fields (same path as ATOMI_ENRICHER__PASSWORD).
func TestEnvSecretsReachConfig(t *testing.T) {
	t.Setenv("ATOMI_BUYER__CONTACTNUMBER", "+10000000001")
	t.Setenv("ATOMI_ENRICHER__EMAIL", "someone@example.test")
	for _, base := range []string{"../../config/app", "../../infra/consumer_chart/app"} {
		cfg, err := (&Loader{Landscape: "raichu", BaseConfig: base}).Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Buyer.ContactNumber != "+10000000001" || cfg.Enricher.Email != "someone@example.test" {
			t.Errorf("%s: env secrets did not reach the config", base)
		}
	}
}
