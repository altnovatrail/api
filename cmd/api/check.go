package main

import (
	"context"
	"io"
	"log/slog"

	"github.com/altnovatrail/api/internal/admission"
	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/logging"
	"github.com/altnovatrail/api/internal/packages"
)

// check checks what the deployment declares for admission to AI and serves
// nothing: the file of facts by the admission table of this release, and the
// least stage; a copy's folder of legal texts by the rules of the part; and
// the deployment's lists of modules against the pinned index the image laid.
// The rollout of infra runs it as a Cloud Run job of the same image before the
// migrations, so that a dictionary of facts that this release does not know,
// or a module its index does not hold, stops the rollout before anything
// changed, rather than the first start of the revision after them. A refusal
// is the configuration's, printed before any log as every refusal of the
// configuration is; what it found, the line admission says.
func check(_ context.Context, args, environ []string, stdout, stderr io.Writer) error {
	if err := flags("check", args, stderr); err != nil {
		return err
	}
	cfg, err := config.LoadFrom(environ)
	if err != nil {
		return err
	}
	declared, err := config.AdmissionFrom(environ)
	if err != nil {
		return err
	}
	_, report, err := admission.Load(declared)
	if err != nil {
		return err
	}
	// A copy's folder of legal texts is checked by the rules of the part, as serve
	// reads it at its start.
	agreements, err := config.AgreementsFrom(environ)
	if err != nil {
		return err
	}
	if _, err := legalTexts(agreements); err != nil {
		return err
	}
	// The deployment's lists of modules are checked against the pinned index the
	// image laid, as serve checks them at its start.
	catalog, err := config.CatalogFrom(environ)
	if err != nil {
		return err
	}
	if catalog.Modules != nil || catalog.NewProfile != nil {
		modules, err := modulesConfig()
		if catalog.PackagesLocal {
			modules, err = packages.LocalPin(catalog.PackagesDir)
		}
		if err != nil {
			return err
		}
		index, err := packages.ReadIndex(catalog.PackagesDir, modules)
		if err != nil {
			return err
		}
		if err := packages.NotInIndex(index, moduleIDs(catalog.Modules)); err != nil {
			return listRefused(config.VarCatalogModules, err)
		}
		if err := packages.NotInIndex(index, moduleIDs(catalog.NewProfile)); err != nil {
			return listRefused(config.VarNewProfileModules, err)
		}
	}
	logAdmission(logging.New(stdout, cfg.LogLevel), report, agreements)
	return nil
}

// logAdmission writes what the check found the deployment to
// declare for admission: what is missing, without a provider, a fact or a path.
func logAdmission(log *slog.Logger, r admission.Report, a config.Agreements) {
	log.Info(logging.EventAdmission,
		logging.FieldAdmissionTable, r.TableVersion,
		logging.FieldFactsFile, r.FactsFile,
		logging.FieldRung, r.Rung,
		logging.FieldRungSet, r.RungSet,
		logging.FieldPlatformKeys, r.PlatformKeys,
		logging.FieldTutorStub, r.Stub,
		logging.FieldReadingMode, r.Reading,
		logging.FieldDebugModels, r.DebugEvery,
		logging.FieldLegalDir, a.LegalDir != "",
	)
}
