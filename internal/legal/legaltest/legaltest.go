// Package legaltest gives tests the legal texts of spec's tag with its drafts in
// force, those that name photos of pages and a learner's own questions among them.
package legaltest

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/altnovatrail/spec"

	"github.com/altnovatrail/api/internal/legal"
)

// Since is the day the drafts come into force: that of the tag's versions which
// name what a learner may send.
const Since = "2026-12-23"

// InForce is the texts of the tag, each draft of a version in force since Since:
// version 3 of a learner's consents then names all that a learner may send.
func InForce(t testing.TB) *legal.Texts {
	t.Helper()
	passport, err := fs.ReadFile(spec.Legal, "legal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	version, err := fs.ReadFile(spec.Legal, "VERSION")
	if err != nil {
		t.Fatal(err)
	}
	texts, err := fs.Sub(spec.Legal, "texts")
	if err != nil {
		t.Fatal(err)
	}
	const draft = "        status: draft\n"
	passport = bytes.ReplaceAll(passport, []byte(draft),
		[]byte("        status: in_force\n        in_force_since: \""+Since+"\"\n"))
	dir := t.TempDir()
	err = errors.Join(os.CopyFS(filepath.Join(dir, "texts"), texts),
		os.WriteFile(filepath.Join(dir, "legal.yaml"), passport, 0o600), os.WriteFile(filepath.Join(dir, "VERSION"), version, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	in, err := legal.LoadDir(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return in
}
