package config

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

// The variables of the command serve beyond the server's own.
const (
	// VarDatabaseURL is the pooler's connection string of the database api: a
	// secret, read as VarMigrateDatabaseURL is.
	VarDatabaseURL = "API_DATABASE_URL"
	// VarOpenFGADatabaseURL is the pooler's connection string of the database
	// openfga, the store of the rights.
	VarOpenFGADatabaseURL = "API_OPENFGA_DATABASE_URL"
	// VarFirebaseProjectID is the Firebase project whose tokens api accepts.
	VarFirebaseProjectID = "API_FIREBASE_PROJECT_ID"
	// VarFirebaseCredentials is the key of a service account of that project: a
	// secret, off a deployment only. Deployed, api takes the token of its
	// service's own account from the metadata server, with no key.
	VarFirebaseCredentials = "API_FIREBASE_CREDENTIALS"
	// VarAppOrigin is the exact origin of app's site, which CORS answers when api
	// has an origin of its own; unset, api stands on the site's origin, which
	// needs no CORS.
	VarAppOrigin = "API_APP_ORIGIN"
	// VarShellOrigins is the exact origins of the native shells app runs in,
	// separated by commas, which CORS answers wherever api stands: a shell's
	// origin is never api's. Apart from VarAppOrigin, so that a release of api
	// that does not know it starts all the same.
	VarShellOrigins = "API_SHELL_ORIGINS"
	// VarPackagesDir is the folder of the packages of modules that api packages
	// laid: in the image, DefaultPackagesDir; for the first app, a folder outside
	// git.
	VarPackagesDir = "API_PACKAGES_DIR"
	// VarPackagesLocal, set to 1, has serve, sweep and after read the folder of
	// the packages by the pin the folder holds, which api packages --from wrote
	// of a local build of the release files of modules, and not by the binary's
	// modules.json: off a deployment alone, for a stand in development.
	VarPackagesLocal = "API_PACKAGES_LOCAL"
)

// DefaultPackagesDir is where the stage of the Dockerfile lays the packages in
// the image.
const DefaultPackagesDir = "/packages"

// packagesDir is the folder of the packages env names, DefaultPackagesDir when
// it names none, and its refusal unless it is an absolute path: serve, sweep
// and after read it alike.
func packagesDir(env environment) (string, error) {
	dir := env.or(VarPackagesDir, DefaultPackagesDir)
	if !filepath.IsAbs(dir) {
		return dir, fmt.Errorf("%w: %s must be an absolute path, got %q", ErrInvalid, VarPackagesDir, dir)
	}
	return dir, nil
}

// packagesLocal says whether env has the folder of the packages read by its own
// pin: VarPackagesLocal 1, refused with another value or where the process is
// deployed, so that no deployment runs on a release that no binary pins.
func packagesLocal(env environment) (bool, error) {
	value, set := env[VarPackagesLocal]
	switch {
	case !set:
		return false, nil
	case value != "1":
		return false, fmt.Errorf("%w: %s must be 1 or unset, got %q", ErrInvalid, VarPackagesLocal, value)
	case env.deployedBy() != "":
		return false, fmt.Errorf("%w: %s must not be set when %s is set: a folder of no pinned release is development's alone",
			ErrInvalid, VarPackagesLocal, env.deployedBy())
	}
	return true, nil
}

func init() {
	for _, name := range []string{VarFirebaseProjectID, VarAppOrigin, VarShellOrigins, VarPackagesDir, VarPackagesLocal} {
		declared[name] = struct{}{}
	}
	for _, name := range []string{VarDatabaseURL, VarOpenFGADatabaseURL, VarFirebaseCredentials} {
		declared[name] = struct{}{}
		declared[name+fileSuffix] = struct{}{}
	}
}

// Serve is what serve opens beyond the server: the databases api and openfga
// through the pooler, the sign-in service and the origins of app.
type Serve struct {
	// DatabaseURL is the pooler's connection string of the database api.
	DatabaseURL Secret
	// OpenFGADatabaseURL is the pooler's connection string of the database
	// openfga.
	OpenFGADatabaseURL Secret
	// FirebaseProjectID is the Firebase project of the tokens.
	FirebaseProjectID string
	// FirebaseCredentials is a service account's key off a deployment; deployed,
	// none.
	FirebaseCredentials Secret
	// AppOrigin is the exact origin of app's site, or empty for none.
	AppOrigin string
	// ShellOrigins is the exact origins of the native shells, nil for none.
	ShellOrigins []string
	// PackagesDir is the absolute path of the folder of the packages.
	PackagesDir string
	// PackagesLocal reads the folder by the pin it holds: VarPackagesLocal.
	PackagesLocal bool
	// Agreements is where the legal texts come from.
	Agreements Agreements
	// Admission is what the deployment declares for admission to AI.
	Admission Admission
	// Catalog is the deployment's list of modules, nil for the whole index.
	Catalog []string
	// NewProfile is the modules a new profile starts with, nil for none.
	NewProfile []string
}

// Origins is the exact origins CORS answers, the site's first, nil for none.
func (s *Serve) Origins() []string {
	if s.AppOrigin == "" {
		return s.ShellOrigins
	}
	return append([]string{s.AppOrigin}, s.ShellOrigins...)
}

// ServeFrom reads what serve opens from a set of KEY=VALUE strings, as
// MigrateFrom reads migrate's, and validates it. Deployed — cfg.Deployed —
// a key of the service account is refused; off a deployment it is required:
// the machine's default credentials, which might be gcloud's, are never taken.
func ServeFrom(environ []string, cfg *Config) (*Serve, error) {
	env := read(environ)

	var problems []error
	serve := &Serve{FirebaseProjectID: env[VarFirebaseProjectID], AppOrigin: env[VarAppOrigin]}
	// In this order, so that the refusals read the same on every run.
	problems = append(problems, databaseURLs(env, []namedSecret{
		{VarDatabaseURL, &serve.DatabaseURL},
		{VarOpenFGADatabaseURL, &serve.OpenFGADatabaseURL},
	})...)
	if serve.FirebaseProjectID == "" {
		problems = append(problems, fmt.Errorf("%w: %s must be set", ErrInvalid, VarFirebaseProjectID))
	}
	if err := firebaseCredentials(env, cfg.Deployed(), VarService, &serve.FirebaseCredentials); err != nil {
		problems = append(problems, err)
	}
	if err := checkAppOrigin(serve.AppOrigin, cfg.Deployed()); err != nil {
		problems = append(problems, err)
	}
	var err error
	if serve.ShellOrigins, err = shellOrigins(env); err != nil {
		problems = append(problems, err)
	}
	if serve.PackagesDir, err = packagesDir(env); err != nil {
		problems = append(problems, err)
	}
	if serve.PackagesLocal, err = packagesLocal(env); err != nil {
		problems = append(problems, err)
	}
	admission, err := AdmissionFrom(environ)
	if err != nil {
		problems = append(problems, err)
	}
	serve.Admission = admission
	if serve.Catalog, serve.NewProfile, err = moduleLists(env); err != nil {
		problems = append(problems, err)
	}
	if serve.Agreements, err = AgreementsFrom(environ); err != nil {
		problems = append(problems, err)
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return serve, nil
}

// checkAppOrigin refuses an origin of app's site that is not one exact origin of
// the web; deployed, the site is served over https alone.
func checkAppOrigin(origin string, deployed bool) error {
	schemes := map[string]string{"https": "443", "http": "80"}
	if deployed {
		delete(schemes, "http")
	}
	if origin == "" || exactOrigin(origin, schemes) {
		return nil
	}
	return fmt.Errorf("%w: %s must be one origin as a browser writes it, such as https://app.example, got %q",
		ErrInvalid, VarAppOrigin, origin)
}

// shellOrigins is the origins VarShellOrigins lists, each of the scheme of
// Capacitor's shell on iOS and with no port. An origin of the web is refused:
// the one app has there is VarAppOrigin's.
func shellOrigins(env environment) ([]string, error) {
	origins, err := list(env, VarShellOrigins, "origins")
	if err != nil {
		return nil, err
	}
	for _, origin := range origins {
		if !exactOrigin(origin, map[string]string{"capacitor": ""}) {
			return nil, fmt.Errorf("%w: %s must list origins of native shells as a browser writes them, such as capacitor://localhost, got %q",
				ErrInvalid, VarShellOrigins, origin)
		}
	}
	return origins, nil
}

// exactOrigin says whether origin is one exact origin as a browser writes it in
// Origin — one of schemes, a host in lowercase and a port only when it is not the
// scheme's own, and nothing after — since CORS compares the two as they are, and
// an origin written otherwise would never match; nor would a pattern, * in the
// host, which whoever wrote it took to answer more. schemes gives each scheme's own port, empty for one that takes none.
func exactOrigin(origin string, schemes map[string]string) bool {
	parsed, err := url.Parse(origin)
	if err != nil {
		return false
	}
	ownPort, known := schemes[parsed.Scheme]
	if !known || parsed.Hostname() == "" || parsed.Host != strings.ToLower(parsed.Host) ||
		strings.HasSuffix(parsed.Host, ":") || strings.Contains(parsed.Host, "*") {
		return false
	}
	if port := parsed.Port(); port != "" && (ownPort == "" || port == ownPort) {
		return false
	}
	return parsed.User == nil && parsed.Path == "" && parsed.RawQuery == "" && !parsed.ForceQuery &&
		parsed.Fragment == "" && parsed.String() == origin
}

// firebaseCredentials reads the key of the service account into into by this
// rule: deployed — deployedBy, the variable the platform sets, is — a key is
// refused, since a deployment takes its own account's token with no key; off a
// deployment it is required, since the machine's default credentials might be
// gcloud's, which are never taken.
func firebaseCredentials(env environment, deployed bool, deployedBy string, into *Secret) error {
	_, inline := env[VarFirebaseCredentials]
	_, fromFile := env[VarFirebaseCredentials+fileSuffix]
	switch {
	case deployed && (inline || fromFile):
		return fmt.Errorf("%w: %s and %s%s must not be set when %s is: a deployment takes its service's own account, with no key",
			ErrInvalid, VarFirebaseCredentials, VarFirebaseCredentials, fileSuffix, deployedBy)
	case !deployed:
		var err error
		*into, err = env.secret(VarFirebaseCredentials)
		return err
	}
	return nil
}
