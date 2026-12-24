package config

import (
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
