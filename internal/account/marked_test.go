package account_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/altnovatrail/spec"

	"github.com/altnovatrail/api/internal/legal"
)

// parentVersions is the entry of parent-consent in the tag's legal.yaml, up to
// the next text's: its place and the list of its versions.
var parentVersions = regexp.MustCompile(`(?s)\n  parent-consent:\n.*?\n  [a-z]`)

// marked is the texts of the tests' worlds and of the references their
// requests name: parent-consent up to version 2, the first written for the
// owner's mark, in force.
var marked = sync.OnceValues(func() (*legal.Texts, error) {
	dir, err := os.MkdirTemp("", "legal-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	return textsIn(dir, 2)
})

// markedTexts is marked, or the test's failure.
func markedTexts(t *testing.T) *legal.Texts {
	t.Helper()
	texts, err := marked()
	if err != nil {
		t.Fatal(err)
	}
	return texts
}

// textsUpTo is the tag's legal texts with parent-consent cut to its versions up
// to current, current in force: version 2, the first written for the owner's
// mark, while the tag still holds it a draft, or version 1, which asks for a
// signed form. The others are the tag's.
func textsUpTo(t *testing.T, current int) *legal.Texts {
	t.Helper()
	texts, err := textsIn(t.TempDir(), current)
	if err != nil {
		t.Fatal(err)
	}
	return texts
}

// textsIn lays the texts of textsUpTo in dir and reads them.
func textsIn(dir string, current int) (*legal.Texts, error) {
	sub, err := fs.Sub(spec.Legal, "texts")
	if err != nil {
		return nil, err
	}
	passport, err := fs.ReadFile(spec.Legal, "legal.yaml")
	if err != nil {
		return nil, err
	}
	version, err := fs.ReadFile(spec.Legal, "VERSION")
	if err != nil {
		return nil, err
	}
	if err := errors.Join(os.CopyFS(filepath.Join(dir, "texts"), sub), os.WriteFile(filepath.Join(dir, "VERSION"), version, 0o644)); err != nil {
		return nil, err
	}
	where := parentVersions.FindIndex(passport)
	if where == nil {
		return nil, errors.New("the tag's legal.yaml has no parent-consent")
	}
	entry := string(passport[where[0] : where[1]-4])
	if cut := strings.Index(entry, "\n      - version: "+strconv.Itoa(current+1)+"\n"); cut >= 0 {
		entry = entry[:cut]
		files, err := filepath.Glob(filepath.Join(dir, "texts", "parent-consent", "*.md"))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if n, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(f), ".md")); err == nil && n > current {
				if err := os.Remove(f); err != nil {
					return nil, err
				}
			}
		}
	}
	draft := "\n      - version: " + strconv.Itoa(current) + "\n        status: draft\n"
	entry = strings.Replace(entry, draft, strings.Replace(draft, "status: draft\n", "status: in_force\n        in_force_since: \"2026-11-12\"\n", 1), 1)
	passport = bytes.Join([][]byte{passport[:where[0]], []byte(entry), passport[where[1]-4:]}, nil)
	if err := os.WriteFile(filepath.Join(dir, "legal.yaml"), passport, 0o644); err != nil {
		return nil, err
	}
	texts, err := legal.LoadDir(dir, time.Now())
	if err != nil {
		return nil, err
	}
	if got := texts.On(time.Now()).Refs(legal.ParentConsent)[0].GetVersion(); got != int32(current) {
		return nil, fmt.Errorf("the current parent-consent = %d, want %d", got, current)
	}
	return texts, nil
}
