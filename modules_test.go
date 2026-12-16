package api_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/altnovatrail/api"
	"github.com/altnovatrail/api/internal/packages"
)

// The embedded modules.json is a release and the digest of its index.
func TestModulesJSONPinsAReleaseAndItsIndex(t *testing.T) {
	t.Parallel()

	cfg, err := api.Modules()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Release == "" || cfg.Index == "" {
		t.Errorf("Modules = %+v", cfg)
	}
}

// _pin-modules-json, which pin-modules runs once release-verify has accepted the index: in a copy of
// the justfile and modules.json, it pins the tag and the digest of the index's bytes, keeps the
// file's form, writes the same again for the same tag, and refuses a tag out of form or no index
// before it writes anything.
func TestPinModulesJSONWritesTheTagAndTheDigestOfTheIndex(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"justfile", "modules.json"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	index := filepath.Join(dir, "module-index.json")
	if err := os.WriteFile(index, []byte("{\"modules\":{}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pin := func(tag, index string) (string, error) {
		cmd := exec.Command("just", "_pin-modules-json", tag, index)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	read := func() string {
		data, err := os.ReadFile(filepath.Join(dir, "modules.json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	before := read()
	for _, tc := range []struct{ tag, index, says string }{
		{"9.8.7", index, "is no tag vX.Y.Z"},
		{"v9.8.7", filepath.Join(dir, "none.json"), "is no file"},
	} {
		if out, err := pin(tc.tag, tc.index); err == nil || !strings.Contains(out, tc.says) {
			t.Errorf("_pin-modules-json %s %s = %v, %q; want a refusal that says %q", tc.tag, tc.index, err, out, tc.says)
		}
		if got := read(); got != before {
			t.Errorf("a refusal wrote modules.json:\n%s", got)
		}
	}

	want := "{\n  \"release\": \"v9.8.7\",\n  \"index\": \"sha256:" + fmt.Sprintf("%x", sha256.Sum256([]byte("{\"modules\":{}}\n"))) + "\"\n}\n"
	for range 2 {
		if out, err := pin("v9.8.7", index); err != nil {
			t.Fatalf("_pin-modules-json: %v\n%s", err, out)
		}
		if got := read(); got != want {
			t.Errorf("modules.json =\n%s\nwant\n%s", got, want)
		}
	}
	cfg, err := packages.ParseConfig([]byte(want))
	if err != nil || cfg.Release != "v9.8.7" {
		t.Errorf("ParseConfig of the pin = %+v, %v", cfg, err)
	}
}
