package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/altnovatrail/api/internal/config"
)

// Where the texts come from: a folder outside git, or none for spec's. A
// variable of the store of the forms that a deployment may still set is no
// variable of api's, and changes nothing.
func TestTheAgreementsAreRead(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, tc := range []struct {
		environ []string
		legal   string
	}{
		{nil, ""},
		{[]string{"API_LEGAL_DIR=" + dir}, dir},
		{[]string{"K_SERVICE=api", "API_CONSENT_FORMS_BUCKET=b", "API_CONSENT_FORMS_PREFIX=p"}, ""},
	} {
		a, err := config.AgreementsFrom(tc.environ)
		if err != nil || a.LegalDir != tc.legal {
			t.Errorf("AgreementsFrom(%v) = %+v, %v; want the folder %q", tc.environ, a, err, tc.legal)
		}
	}
}

// Every refusal names its variable.
func TestTheAgreementsRefusals(t *testing.T) {
	t.Parallel()

	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, environ := range [][]string{
		{"API_LEGAL_DIR=texts"},
		{"API_LEGAL_DIR=" + filepath.Join(tree, "legal")},
	} {
		if _, err := config.AgreementsFrom(environ); !errors.Is(err, config.ErrInvalid) || !strings.Contains(err.Error(), "API_LEGAL_DIR") {
			t.Errorf("AgreementsFrom(%v) error = %v, want it to name API_LEGAL_DIR", environ, err)
		}
	}
	if _, err := config.ServeFrom(append(serveEnviron, "API_LEGAL_DIR=texts"), &config.Config{}); !errors.Is(err, config.ErrInvalid) {
		t.Errorf("ServeFrom with a folder of no absolute path: %v, want a refusal", err)
	}
}
