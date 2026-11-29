package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/altnovatrail/api"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/packages"
)

// packagesUsage is what api packages says of itself.
const packagesUsage = `Usage: api packages [--from <release files>] <folder>

Lays the packages of the release of modules that modules.json pins into the
folder, which must be empty or not there: the index, checked by its digest, and
each package in the window, checked by module-kit by the chain of digests from
it. The build of the image runs it, and so does just packages for the first app.

  --from <release files>
        lays instead the release whose files a local folder holds flat, the
        index and the archives, as release-files of modules leaves them in
        dist/: by the digest of that index, with no modules.json, and its pin
        written in the folder laid, which serve reads with API_PACKAGES_LOCAL=1.
        An archive the folder lacks, of a version an earlier release published,
        comes from that release. For development alone. Both folders are named
        by their absolute paths.
`

// The release of modules and where its files come from; a test puts its own
// here, for want of the network.
var (
	modulesConfig = api.Modules
	modulesSource = packages.Source{Base: packages.DefaultBase}
)

// layPackages lays the packages of the pinned release of modules into a folder:
// the stage of the Dockerfile that builds the image runs it, and the recipe of
// the first app, with the one modules.json embedded in the binary; with --from,
// those of a local folder of release files, which dev.sh lays for a stand.
func layPackages(ctx context.Context, args, environ []string, stdout, stderr io.Writer) error {
	set := flag.NewFlagSet("api packages", flag.ContinueOnError)
	set.SetOutput(stderr)
	set.Usage = func() { fmt.Fprint(stderr, packagesUsage) }
	from := set.String("from", "", "")
	switch err := set.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return err
	case err != nil:
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if set.NArg() != 1 || !filepath.IsAbs(set.Arg(0)) || *from != "" && !filepath.IsAbs(*from) {
		fmt.Fprintf(stderr, "api packages: name one folder, and the folder of --from if any, by their absolute paths\n\n%s", packagesUsage)
		return errUsage
	}
	cfg, err := config.LoadFrom(environ)
	if err != nil {
		return err
	}
	log := logging.New(stdout, cfg.LogLevel)
	var modules packages.Config
	var laid packages.Laid
	if *from != "" {
		local := modulesSource
		local.Dir = *from
		modules, laid, err = packages.LayFrom(ctx, local, set.Arg(0))
	} else if modules, err = modulesConfig(); err == nil {
		laid, err = packages.Lay(ctx, modulesSource, modules, set.Arg(0))
	}
	if err != nil {
		return logged(log, logging.MomentPackages, err)
	}
	log.Info(logging.EventPackagesLaid,
		logging.FieldModulesRelease, modules.Release,
		logging.FieldPackages, laid.Packages,
		logging.FieldFiles, laid.Files,
	)
	return nil
}
