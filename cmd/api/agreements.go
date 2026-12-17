package main

import (
	"time"

	"github.com/altnovatrail/api/internal/config"
	"github.com/altnovatrail/api/internal/legal"
)

// legalTexts is the legal texts api serves: a self-hosted copy's folder, read
// by the rules of the part on the day api starts, or the texts of its tag of
// spec.
func legalTexts(a config.Agreements) (*legal.Texts, error) {
	if a.LegalDir == "" {
		return legal.Spec(), nil
	}
	return legal.LoadDir(a.LegalDir, time.Now())
}
