package config

import (
	"fmt"
	"path/filepath"
)

// VarLegalDir is the absolute path of a self-hosted copy's folder of its
// operator's legal texts, outside any git working tree; unset, api serves the
// texts of its tag of spec.
const VarLegalDir = "API_LEGAL_DIR"

func init() {
	declared[VarLegalDir] = struct{}{}
}

// Agreements is where the legal texts come from.
type Agreements struct {
	// LegalDir is the copy's folder of texts, or empty for spec's.
	LegalDir string
}

// AgreementsFrom reads where the texts come from from a set of KEY=VALUE
// strings, and validates it: a folder is an absolute path outside any git
// working tree.
func AgreementsFrom(environ []string) (Agreements, error) {
	cfg := Agreements{LegalDir: read(environ)[VarLegalDir]}
	switch {
	case cfg.LegalDir == "":
	case !filepath.IsAbs(cfg.LegalDir):
		return Agreements{}, fmt.Errorf("%w: %s must be an absolute path, got %q", ErrInvalid, VarLegalDir, cfg.LegalDir)
	case inWorkingTree(cfg.LegalDir):
		return Agreements{}, fmt.Errorf("%w: %s names a folder in a git working tree, %q: keep it outside any repository",
			ErrInvalid, VarLegalDir, cfg.LegalDir)
	}
	return cfg, nil
}
