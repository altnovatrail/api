// Package legaltest gives tests the legal texts of spec's tag with its drafts in
// force, those that name photos of pages and a learner's own questions among them.
package legaltest

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/altnovatrail/spec"

	"github.com/altnovatrail/api/internal/legal"
)

// Since is the day the drafts come into force: that of the tag's versions which
// name what a learner may send. A draft after a version in force from a later day
// comes into force on that day: the days of a text's versions never go back.
const Since = "2026-12-23"

// InForce is the texts of the tag, each draft of a version in force by Since:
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
	passport = inForce(passport)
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

// inForce is the passport with its drafts in force.
func inForce(passport []byte) []byte {
	const since = "        in_force_since: "
	lines := bytes.Split(passport, []byte("\n"))
	day := Since
	for i, line := range lines {
		switch text := string(line); {
		case len(text) > 2 && text[:2] == "  " && text[2] != ' ':
			day = Since // another text begins
		case strings.HasPrefix(text, since):
			day = max(day, strings.Trim(text[len(since):], "\""))
		case text == "        status: draft":
			lines[i] = []byte("        status: in_force\n" + since + "\"" + day + "\"")
		}
	}
	return bytes.Join(lines, []byte("\n"))
}
