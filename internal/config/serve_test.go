package config_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/altnovatrail/api/internal/config"
)

// serveEnviron is what serve needs off a deployment, all synthetic.
var serveEnviron = []string{
	"API_DATABASE_URL=" + remote,
	"API_OPENFGA_DATABASE_URL=" + local,
	"API_FIREBASE_PROJECT_ID=novatrail-test",
	`API_FIREBASE_CREDENTIALS={"type":"service_account"}`,
}

// without is environ with the variable called name left out.
func without(environ []string, name string) []string {
	var kept []string
	for _, entry := range environ {
		if !strings.HasPrefix(entry, name+"=") {
			kept = append(kept, entry)
		}
	}
	return kept
}

func loaded(t *testing.T, environ []string) *config.Config {
	t.Helper()
	cfg, err := config.LoadFrom(environ)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestServeReadsWhatItOpens(t *testing.T) {
	t.Parallel()

	environ := append(serveEnviron, "API_APP_ORIGIN=https://app.example", "API_SHELL_ORIGINS=capacitor://localhost")
	serve, err := config.ServeFrom(environ, loaded(t, nil))
	if err != nil {
		t.Fatalf("ServeFrom error = %v, want nil", err)
	}
	if serve.DatabaseURL.Reveal() != remote || serve.OpenFGADatabaseURL.Reveal() != local ||
		serve.FirebaseProjectID != "novatrail-test" || serve.FirebaseCredentials.Reveal() != `{"type":"service_account"}` ||
		serve.AppOrigin != "https://app.example" || !slices.Equal(serve.ShellOrigins, []string{"capacitor://localhost"}) {
		t.Errorf("ServeFrom = %+v, want the environment's values", serve)
	}
}

// Deployed, the service takes its own account's token, with no key; off a
// deployment, the key is required, and no origin is needed.
func TestTheKeyIsForThisMachineOnly(t *testing.T) {
	t.Parallel()

	deployed := loaded(t, []string{"K_SERVICE=api"})
	serve, err := config.ServeFrom(without(serveEnviron, "API_FIREBASE_CREDENTIALS"), deployed)
	if err != nil || serve.FirebaseCredentials.Reveal() != "" || serve.Origins() != nil {
		t.Errorf("ServeFrom deployed with no key = %+v, %v; want no key and no error", serve, err)
	}
	for name, environ := range map[string][]string{
		"the key":        serveEnviron,
		"the key's file": append(without(serveEnviron, "API_FIREBASE_CREDENTIALS"), "API_FIREBASE_CREDENTIALS_FILE=/run/key.json"),
	} {
		if _, err := config.ServeFrom(environ, deployed); !errors.Is(err, config.ErrInvalid) ||
			!strings.Contains(err.Error(), "API_FIREBASE_CREDENTIALS") {
			t.Errorf("ServeFrom deployed with %s: error = %v, want a refusal naming the key", name, err)
		}
	}
}

// A refusal names its variable, and every refusal is named at once.
func TestServeRefusals(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		environ []string
		names   []string
	}{
		{"nothing", nil, []string{"API_DATABASE_URL", "API_OPENFGA_DATABASE_URL", "API_FIREBASE_PROJECT_ID", "API_FIREBASE_CREDENTIALS"}},
		{"a database with no check of the server",
			append(without(serveEnviron, "API_DATABASE_URL"), "API_DATABASE_URL=postgres://u:p@db.example/api?sslmode=require"),
			[]string{"API_DATABASE_URL"}},
		{"a store of rights pgx cannot read",
			append(without(serveEnviron, "API_OPENFGA_DATABASE_URL"), "API_OPENFGA_DATABASE_URL=postgres://u:p@h:port/x"),
			[]string{"API_OPENFGA_DATABASE_URL"}},
		{"no key off a deployment", without(serveEnviron, "API_FIREBASE_CREDENTIALS"), []string{"API_FIREBASE_CREDENTIALS"}},
		{"a wildcard origin", append(serveEnviron, "API_APP_ORIGIN=*"), []string{"API_APP_ORIGIN"}},
		{"an origin with a path", append(serveEnviron, "API_APP_ORIGIN=https://app.example/"), []string{"API_APP_ORIGIN"}},
		{"an origin of no web scheme", append(serveEnviron, "API_APP_ORIGIN=ftp://app.example"), []string{"API_APP_ORIGIN"}},
		{"an origin with a user", append(serveEnviron, "API_APP_ORIGIN=https://u@app.example"), []string{"API_APP_ORIGIN"}},
		{"no origin at all", append(serveEnviron, "API_APP_ORIGIN=app.example"), []string{"API_APP_ORIGIN"}},
		{"an origin that does not parse", append(serveEnviron, "API_APP_ORIGIN=https://%zz"), []string{"API_APP_ORIGIN"}},
		{"an origin with its default port", append(serveEnviron, "API_APP_ORIGIN=https://app.example:443"), []string{"API_APP_ORIGIN"}},
		{"an origin in uppercase", append(serveEnviron, "API_APP_ORIGIN=https://App.Example"), []string{"API_APP_ORIGIN"}},
		{"an origin with an empty query", append(serveEnviron, "API_APP_ORIGIN=https://app.example?"), []string{"API_APP_ORIGIN"}},
		{"an origin with an empty port", append(serveEnviron, "API_APP_ORIGIN=https://app.example:"), []string{"API_APP_ORIGIN"}},
		{"a list of origins of the site", append(serveEnviron, "API_APP_ORIGIN=https://app.example,https://b.example"), []string{"API_APP_ORIGIN"}},
		{"a shell as the site", append(serveEnviron, "API_APP_ORIGIN=capacitor://localhost"), []string{"API_APP_ORIGIN"}},
		{"a wildcard shell", append(serveEnviron, "API_SHELL_ORIGINS=*"), []string{"API_SHELL_ORIGINS"}},
		{"a pattern of sites", append(serveEnviron, "API_APP_ORIGIN=https://*.example"), []string{"API_APP_ORIGIN"}},
		{"a pattern of shells", append(serveEnviron, "API_SHELL_ORIGINS=capacitor://*"), []string{"API_SHELL_ORIGINS"}},
		{"a shell with no host", append(serveEnviron, "API_SHELL_ORIGINS=capacitor://"), []string{"API_SHELL_ORIGINS"}},
		{"a site among the shells", append(serveEnviron, "API_SHELL_ORIGINS=capacitor://localhost,https://app.example"), []string{"API_SHELL_ORIGINS"}},
		{"a shell with a path", append(serveEnviron, "API_SHELL_ORIGINS=capacitor://localhost/"), []string{"API_SHELL_ORIGINS"}},
		{"a shell with a port", append(serveEnviron, "API_SHELL_ORIGINS=capacitor://localhost:80"), []string{"API_SHELL_ORIGINS"}},
		{"a shell in uppercase", append(serveEnviron, "API_SHELL_ORIGINS=capacitor://Localhost"), []string{"API_SHELL_ORIGINS"}},
		{"a shell named twice", append(serveEnviron, "API_SHELL_ORIGINS=capacitor://localhost,capacitor://localhost"), []string{"API_SHELL_ORIGINS"}},
		{"an empty shell", append(serveEnviron, "API_SHELL_ORIGINS=capacitor://localhost,"), []string{"API_SHELL_ORIGINS"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			serve, err := config.ServeFrom(tc.environ, loaded(t, nil))
			if !errors.Is(err, config.ErrInvalid) {
				t.Fatalf("ServeFrom = %+v, %v; want %v", serve, err, config.ErrInvalid)
			}
			for _, name := range tc.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("error %q does not name %s", err, name)
				}
			}
			if strings.Contains(err.Error(), "not-a-password") {
				t.Errorf("error %q holds a password", err)
			}
		})
	}
}

// CORS answers the site's origin and the shells', and the shells' alone where api
// stands on the site's own origin.
func TestTheOriginsOfAppAreTheSitesAndTheShells(t *testing.T) {
	t.Parallel()

	const site, shell = "API_APP_ORIGIN=https://app.example", "API_SHELL_ORIGINS=capacitor://localhost"
	deployed := loaded(t, []string{"K_SERVICE=api"})
	for name, tc := range map[string]struct {
		environ []string
		want    []string
	}{
		"neither":                  {nil, nil},
		"the site":                 {[]string{site}, []string{"https://app.example"}},
		"the shell":                {[]string{shell}, []string{"capacitor://localhost"}},
		"the site and the shell":   {[]string{site, shell}, []string{"https://app.example", "capacitor://localhost"}},
		"two shells, with a space": {[]string{"API_SHELL_ORIGINS=capacitor://localhost, capacitor://b.example"}, []string{"capacitor://localhost", "capacitor://b.example"}},
	} {
		serve, err := config.ServeFrom(append(without(serveEnviron, "API_FIREBASE_CREDENTIALS"), tc.environ...), deployed)
		if err != nil || !slices.Equal(serve.Origins(), tc.want) {
			t.Errorf("%s: ServeFrom = %+v, %v; want the origins %v", name, serve, err, tc.want)
		}
	}
}

// Off a deployment app may be served over http, on a port of its own; deployed,
// only over https.
func TestAnOriginOverHTTPIsForThisMachineOnly(t *testing.T) {
	t.Parallel()

	local := append(serveEnviron, "API_APP_ORIGIN=http://localhost:5173")
	if serve, err := config.ServeFrom(local, loaded(t, nil)); err != nil || serve.AppOrigin != "http://localhost:5173" {
		t.Errorf("ServeFrom off a deployment = %+v, %v; want the origin", serve, err)
	}
	deployed := append(without(serveEnviron, "API_FIREBASE_CREDENTIALS"), "API_APP_ORIGIN=http://app.example")
	if _, err := config.ServeFrom(deployed, loaded(t, []string{"K_SERVICE=api"})); !errors.Is(err, config.ErrInvalid) ||
		!strings.Contains(err.Error(), "API_APP_ORIGIN") {
		t.Errorf("ServeFrom deployed over http = %v, want a refusal naming API_APP_ORIGIN", err)
	}
}

// The packages are in the image's folder unless a folder of its own is named,
// by its absolute path.
func TestThePackagesAreInAFolder(t *testing.T) {
	t.Parallel()

	serve, err := config.ServeFrom(serveEnviron, loaded(t, nil))
	if err != nil || serve.PackagesDir != config.DefaultPackagesDir {
		t.Errorf("ServeFrom = %+v, %v; want %s", serve, err, config.DefaultPackagesDir)
	}
	serve, err = config.ServeFrom(append(serveEnviron, "API_PACKAGES_DIR=/data/packages"), loaded(t, nil))
	if err != nil || serve.PackagesDir != "/data/packages" {
		t.Errorf("ServeFrom = %+v, %v; want /data/packages", serve, err)
	}
	if _, err := config.ServeFrom(append(serveEnviron, "API_PACKAGES_DIR=packages"), loaded(t, nil)); !errors.Is(err, config.ErrInvalid) ||
		!strings.Contains(err.Error(), "API_PACKAGES_DIR") {
		t.Errorf("ServeFrom of a relative folder = %v, want a refusal naming it", err)
	}
}

// The folder is read by the pin it holds where API_PACKAGES_LOCAL is 1, for
// serve, sweep and after alike, and not otherwise; another value, or the
// variable where the process is deployed, is refused, naming it.
func TestAFolderOfNoPinnedReleaseIsDevelopmentsAlone(t *testing.T) {
	t.Parallel()

	local := append(append([]string{}, serveEnviron...), "API_PACKAGES_LOCAL=1")
	if serve, err := config.ServeFrom(serveEnviron, loaded(t, nil)); err != nil || serve.PackagesLocal {
		t.Errorf("ServeFrom with no variable = %+v, %v; want the pinned folder", serve, err)
	}
	if serve, err := config.ServeFrom(local, loaded(t, nil)); err != nil || !serve.PackagesLocal {
		t.Errorf("ServeFrom = %+v, %v; want the folder read by its own pin", serve, err)
	}
	if sweep, err := config.SweepFrom(local); err != nil || !sweep.PackagesLocal {
		t.Errorf("SweepFrom = %+v, %v; want the folder read by its own pin", sweep, err)
	}
	if after, err := config.AfterFrom([]string{"API_DATABASE_URL=" + remote, "API_PACKAGES_LOCAL=1"}); err != nil || !after.PackagesLocal {
		t.Errorf("AfterFrom = %+v, %v; want the folder read by its own pin", after, err)
	}
	refused := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, config.ErrInvalid) || !strings.Contains(err.Error(), "API_PACKAGES_LOCAL") {
			t.Errorf("%s = %v, want a refusal naming API_PACKAGES_LOCAL", name, err)
		}
	}
	_, err := config.ServeFrom(append(append([]string{}, serveEnviron...), "API_PACKAGES_LOCAL=yes"), loaded(t, nil))
	refused("another value", err)
	_, err = config.SweepFrom(append(append([]string{}, local...), "CLOUD_RUN_JOB=sweep"))
	refused("a deployed job", err)
	_, err = config.AfterFrom([]string{"API_DATABASE_URL=" + remote, "API_PACKAGES_LOCAL=1", "K_SERVICE=api"})
	refused("a deployed service", err)
}
