package packages_test

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/altnovatrail/module-kit/module"
	"github.com/altnovatrail/module-kit/moduleindex"
	"github.com/altnovatrail/module-kit/modulepackage"
	"github.com/altnovatrail/spec"
	"github.com/altnovatrail/spec/types/formatv0"
	"go.yaml.in/yaml/v3"

	"github.com/altnovatrail/api/internal/packages"
	"github.com/altnovatrail/api/internal/packages/packagestest"
)

// world is a release of two packages of the format api reads and an entry of
// 0.3, which it does not, served by a test's server.
type world struct {
	smallest, media *modulepackage.Package
	index           []byte
	cfg             packages.Config
	rel             *packagestest.Release
	src             packages.Source
}

const outOfWindow = "sha256:0000000000000000000000000000000000000000000000000000000000000003"

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{smallest: packagestest.Built(t, "smallest"), media: packagestest.Built(t, "with-media-and-notice"), rel: &packagestest.Release{}}
	w.index = packagestest.Index(t,
		packagestest.Entry{Pkg: w.smallest, Release: "v0.2.0"},
		packagestest.Entry{Pkg: w.media, Release: "v0.3.0", Withdrawn: "answer_leak"},
		packagestest.Entry{ID: "example/older", Version: "0.1.0", Format: "0.3", Digest: outOfWindow, Release: "v0.1.0"},
	)
	w.cfg = packages.Config{Release: "v0.3.0", Index: packagestest.DigestOf(w.index)}
	w.rel.Put("v0.3.0", "module-index.json", w.index)
	w.rel.Put("v0.2.0", packagestest.ArchiveName(w.smallest.Digest), packagestest.Archive(t, w.smallest.Files))
	w.rel.Put("v0.3.0", packagestest.ArchiveName(w.media.Digest), packagestest.Archive(t, w.media.Files,
		packagestest.TarEntry{Name: "device/", Typeflag: tar.TypeDir}, packagestest.TarEntry{Name: "device/media/", Typeflag: tar.TypeDir}))
	w.src = w.rel.Serve(t)
	return w
}

// Lay lays each package of the window, withdrawn too, from the release its entry
// names, and each file of a device part once; Read reads them back by the chain.
func TestLayLaysTheWindowAndReadReadsItBack(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	dir := filepath.Join(t.TempDir(), "packages")
	laid, err := packages.Lay(t.Context(), w.src, w.cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	unique := map[formatv0.Digest]bool{}
	for _, p := range []*modulepackage.Package{w.smallest, w.media} {
		for name, data := range p.Files {
			if strings.HasPrefix(name, modulepackage.DeviceFolder) {
				unique[packagestest.DigestOf(data)] = true
			}
		}
	}
	if laid.Packages != 2 || laid.Files != len(unique) {
		t.Errorf("laid %+v, want 2 packages and %d files", laid, len(unique))
	}
	for _, asked := range w.rel.Asked() {
		if strings.Contains(asked, strings.TrimPrefix(outOfWindow, "sha256:")) {
			t.Errorf("the package out of the window was fetched: %s", asked)
		}
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("the folder is %v, %v; want it readable by all, as nonroot reads the image's", info.Mode(), err)
	}
	license := filepath.Join(dir, "files", strings.Replace(string(w.smallest.Listing.License.Digest), ":", "-", 1))
	if w.smallest.Listing.License.Digest != w.media.Listing.License.Digest {
		t.Fatal("the vectors no longer share a LICENSE: the test of a file laid once needs another pair")
	}
	if _, err := os.Stat(license); err != nil {
		t.Errorf("the shared LICENSE is not laid by its digest: %v", err)
	}

	set, err := packages.Read(dir, w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if set.Release != "v0.3.0" || len(set.Packages) != 2 || set.Packages[w.media.Digest] == nil || set.Packages[w.smallest.Digest] == nil {
		t.Errorf("Read = %s and %d packages, want the release and both", set.Release, len(set.Packages))
	}
	got := set.Packages[w.media.Digest]
	for _, name := range []string{"inventory.json", "server.json", "device.json"} {
		if !bytes.Equal(got.Files[name], w.media.Files[name]) {
			t.Errorf("%s read back is not the one built", name)
		}
	}
	if len(got.Files) != 3 {
		t.Errorf("serve holds %d files of the package, want its three texts alone", len(got.Files))
	}
	notice := set.File(w.media.Listing.Notice.Digest)
	if data, err := os.ReadFile(notice); err != nil || !bytes.Equal(data, w.media.Files["device/NOTICE"]) {
		t.Errorf("the NOTICE under its digest = %q, %v", data, err)
	}
}

// An index of no package in the window lays the index alone, and serve reads it.
func TestAnIndexOfNoPackageInTheWindowLaysTheIndexAlone(t *testing.T) {
	t.Parallel()

	rel := &packagestest.Release{}
	index := packagestest.Index(t, packagestest.Entry{ID: "example/older", Version: "0.1.0", Format: "0.3", Digest: outOfWindow, Release: "v0.1.4"})
	rel.Put("v0.1.4", "module-index.json", index)
	cfg := packages.Config{Release: "v0.1.4", Index: packagestest.DigestOf(index)}
	dir := filepath.Join(t.TempDir(), "packages")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	laid, err := packages.Lay(t.Context(), rel.Serve(t), cfg, dir)
	if err != nil || laid != (packages.Laid{}) {
		t.Fatalf("Lay = %+v, %v; want nothing laid but the index", laid, err)
	}
	set, err := packages.Read(dir, cfg)
	if err != nil || len(set.Packages) != 0 {
		t.Errorf("Read = %v, %v; want no package", set, err)
	}
}

// A package whose skills stand in areas and that has a reading list lays and
// reads back with both in its server part, as module-kit computed them, while an
// entry of the previous format version is out of the window: the format is v0,
// and api reads its one version.
func TestAPackageWithAreasAndAReadingListLaysAndReadsBack(t *testing.T) {
	t.Parallel()

	const previous = "sha256:0000000000000000000000000000000000000000000000000000000000000005"
	books := packagestest.Built(t, "with-areas-and-books")
	rel := &packagestest.Release{}
	index := packagestest.Index(t,
		packagestest.Entry{Pkg: books, Release: "v0.1.0"},
		packagestest.Entry{ID: "example/previous", Version: "1.0.0", Format: "0.5", Digest: previous, Release: "v0.1.0"},
	)
	rel.Put("v0.1.0", "module-index.json", index)
	rel.Put("v0.1.0", packagestest.ArchiveName(books.Digest), packagestest.Archive(t, books.Files))
	cfg := packages.Config{Release: "v0.1.0", Index: packagestest.DigestOf(index)}
	dir := filepath.Join(t.TempDir(), "packages")
	if laid, err := packages.Lay(t.Context(), rel.Serve(t), cfg, dir); err != nil || laid.Packages != 1 {
		t.Fatalf("Lay = %+v, %v; want the one package in the window", laid, err)
	}
	set, err := packages.Read(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := set.Current("example/with-areas-and-books")
	if !ok {
		t.Fatal("the package with areas and books is not current")
	}
	if want := (formatv0.SkillAreas{"plot": "logic", "sentence": "language"}); !maps.Equal(got.View.SkillAreas, want) {
		t.Errorf("skill_areas = %v, want %v: the area written and the fallback of writing", got.View.SkillAreas, want)
	}
	if got.View.ReadingList == nil || len(got.View.ReadingList.Books) != 2 {
		t.Errorf("reading_list = %+v, want its two books", got.View.ReadingList)
	}
	if _, ok := set.Current("example/previous"); ok {
		t.Error("a version of the previous format version is current")
	}
}

// Whatever does not match leaves no folder behind, and a folder that holds
// something is not laid over.
func TestLayRefusesWhatDoesNotMatch(t *testing.T) {
	t.Parallel()

	tampered := func(w *world) map[string][]byte {
		files := maps.Clone(w.smallest.Files)
		files["server.json"] = append(bytes.Clone(files["server.json"]), ' ')
		return files
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, w *world)
		want   error
	}{
		{"another index", func(t *testing.T, w *world) { w.cfg.Index = packagestest.DigestOf([]byte("another")) }, packages.ErrIndex},
		{"no index", func(t *testing.T, w *world) { w.cfg.Release = "v9.9.9" }, packages.ErrFetch},
		{"no archive", func(t *testing.T, w *world) {
			w.rel.Remove("v0.2.0", packagestest.ArchiveName(w.smallest.Digest))
		}, packages.ErrFetch},
		{"a changed part", func(t *testing.T, w *world) {
			w.rel.Put("v0.2.0", packagestest.ArchiveName(w.smallest.Digest), packagestest.Archive(t, tampered(w)))
		}, modulepackage.ErrChain},
		{"a link", func(t *testing.T, w *world) {
			w.rel.Put("v0.2.0", packagestest.ArchiveName(w.smallest.Digest), packagestest.Archive(t, w.smallest.Files, packagestest.TarEntry{Name: "device/media/x", Typeflag: tar.TypeSymlink}))
		}, packages.ErrArchive},
		{"a path out", func(t *testing.T, w *world) {
			w.rel.Put("v0.2.0", packagestest.ArchiveName(w.smallest.Digest), packagestest.Archive(t, w.smallest.Files, packagestest.TarEntry{Name: "../x", Data: []byte("x"), Typeflag: tar.TypeReg}))
		}, packages.ErrArchive},
		{"a file of no part", func(t *testing.T, w *world) {
			w.rel.Put("v0.2.0", packagestest.ArchiveName(w.smallest.Digest), packagestest.Archive(t, w.smallest.Files, packagestest.TarEntry{Name: "README", Data: []byte("x"), Typeflag: tar.TypeReg}))
		}, packages.ErrArchive},
		{"a folder of no part", func(t *testing.T, w *world) {
			w.rel.Put("v0.2.0", packagestest.ArchiveName(w.smallest.Digest), packagestest.Archive(t, w.smallest.Files, packagestest.TarEntry{Name: "eval/", Typeflag: tar.TypeDir}))
		}, packages.ErrArchive},
		{"a file twice", func(t *testing.T, w *world) {
			w.rel.Put("v0.2.0", packagestest.ArchiveName(w.smallest.Digest), packagestest.Archive(t, w.smallest.Files, packagestest.TarEntry{Name: "device/LICENSE", Data: []byte("x"), Typeflag: tar.TypeReg}))
		}, packages.ErrArchive},
		{"no gzip", func(t *testing.T, w *world) {
			w.rel.Put("v0.2.0", packagestest.ArchiveName(w.smallest.Digest), []byte("not an archive"))
		}, packages.ErrArchive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			tc.change(t, w)
			parent := t.TempDir()
			dir := filepath.Join(parent, "packages")
			if _, err := packages.Lay(t.Context(), w.src, w.cfg, dir); !errors.Is(err, tc.want) {
				t.Fatalf("Lay = %v, want %v", err, tc.want)
			}
			if left, _ := os.ReadDir(parent); len(left) != 0 {
				t.Errorf("the refusal left %v behind", left)
			}
		})
	}

	w := newWorld(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := packages.Lay(t.Context(), w.src, w.cfg, dir); !errors.Is(err, packages.ErrNotEmpty) {
		t.Errorf("Lay into a folder with a file = %v, want ErrNotEmpty", err)
	}
}

// A folder that is not the one Lay laid for the configuration fails Read.
func TestReadRefusesAFolderThatIsNotLaid(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	dir := filepath.Join(t.TempDir(), "packages")
	if _, err := packages.Lay(t.Context(), w.src, w.cfg, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := packages.Read(dir, packages.Config{Release: "v0.3.0", Index: packagestest.DigestOf([]byte("another"))}); !errors.Is(err, packages.ErrIndex) {
		t.Errorf("Read of another index = %v, want ErrIndex", err)
	}
	if _, err := packages.Read(t.TempDir(), w.cfg); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Read of an empty folder = %v, want no index", err)
	}

	medium := filepath.Join(dir, "files", strings.Replace(string(w.media.Listing.Notice.Digest), ":", "-", 1))
	if err := os.Chmod(medium, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(medium, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := packages.Read(dir, w.cfg); !errors.Is(err, modulepackage.ErrChain) {
		t.Errorf("Read of a changed file = %v, want ErrChain", err)
	}
	if err := os.Remove(medium); err != nil {
		t.Fatal(err)
	}
	if _, err := packages.Read(dir, w.cfg); !errors.Is(err, modulepackage.ErrChain) {
		t.Errorf("Read of a missing file = %v, want ErrChain", err)
	}
	listing := filepath.Join(dir, "packages", strings.Replace(string(w.smallest.Digest), ":", "-", 1), "device.json")
	if err := os.Chmod(listing, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listing, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := packages.Read(dir, w.cfg); !errors.Is(err, modulepackage.ErrChain) {
		t.Errorf("Read of a broken listing = %v, want ErrChain", err)
	}
}

func TestTheConfigurationIsAReleaseAndADigest(t *testing.T) {
	t.Parallel()

	digest := "sha256:" + strings.Repeat("a", 64)
	got, err := packages.ParseConfig([]byte(`{"release": "v0.1.4", "index": "` + digest + `"}`))
	if err != nil || got != (packages.Config{Release: "v0.1.4", Index: formatv0.Digest(digest)}) {
		t.Errorf("ParseConfig = %+v, %v", got, err)
	}
	for _, bad := range []string{
		``, `[]`, `{"release": "v0.1.4"}`, `{"index": "` + digest + `"}`,
		`{"release": "0.1.4", "index": "` + digest + `"}`, `{"release": "v0.01.4", "index": "` + digest + `"}`,
		`{"release": "v0.1.4", "index": "sha256:` + strings.Repeat("A", 64) + `"}`,
		`{"release": "v0.1.4", "index": "` + digest + `", "modules": []}`,
		`{"release": "v0.1.4", "index": "` + digest + `"} {}`,
		`{"release": "v0.1.4", "index": "` + digest + `"}}`,
		`{"release": "v0.1.4", "index": "sha256:` + strings.Repeat("b", 64) + `", "index": "` + digest + `"}`,
		`{"release": "v0.1.4", "release": "v0.1.4"}`,
		`{"release": 4, "index": "` + digest + `"}`,
		`{"release": "v0.1.4", "index": "` + digest + `"`,
		`"v0.1.4"`,
	} {
		if _, err := packages.ParseConfig([]byte(bad)); !errors.Is(err, packages.ErrConfig) {
			t.Errorf("ParseConfig(%s) = %v, want ErrConfig", bad, err)
		}
	}
}

// The check of CI: the index by its digest, a release no older than main's, and
// no current version lost but by a withdrawal; it names each module's current
// version.
func TestTheCheckOfCI(t *testing.T) {
	t.Parallel()

	smallest := packagestest.Built(t, "smallest")
	current := packagestest.Entry{Pkg: smallest, Release: "v0.2.0"}
	main := packagestest.Index(t, current)
	mainCfg := packages.Config{Release: "v0.2.0", Index: packagestest.DigestOf(main)}

	got, err := packages.Check(mainCfg, main, nil, nil)
	if err != nil || len(got) != 1 || !got[0].OK || got[0].Version != "0.1.0" || got[0].ID != "example/smallest" {
		t.Errorf("Check with no main = %+v, %v", got, err)
	}
	if _, err := packages.Check(packages.Config{Release: "v0.2.0", Index: packagestest.DigestOf([]byte("x"))}, main, nil, nil); !errors.Is(err, packages.ErrIndex) {
		t.Errorf("Check of another index = %v, want ErrIndex", err)
	}
	if _, err := packages.Check(packages.Config{Release: "v0.1.9", Index: mainCfg.Index}, main, &mainCfg, main); !errors.Is(err, packages.ErrOlderRelease) {
		t.Errorf("Check of an older release = %v, want ErrOlderRelease", err)
	}
	if _, err := packages.Check(mainCfg, main, &packages.Config{Release: "v0.2.0", Index: packagestest.DigestOf([]byte("x"))}, main); !errors.Is(err, packages.ErrIndex) {
		t.Errorf("Check against another main index = %v, want ErrIndex", err)
	}

	// The next release moves the module out of the window: lost.
	moved := packagestest.Index(t, packagestest.Entry{ID: "example/smallest", Version: "0.1.0", Format: "0.3", Digest: outOfWindow, Release: "v0.2.0"})
	if _, err := packages.Check(packages.Config{Release: "v0.3.0", Index: packagestest.DigestOf(moved)}, moved, &mainCfg, main); !errors.Is(err, packages.ErrLostVersion) {
		t.Errorf("Check of a module out of the window = %v, want ErrLostVersion", err)
	}
	// Withdrawn, it may have none.
	withdrawn := packagestest.Index(t, packagestest.Entry{Pkg: smallest, Release: "v0.2.0", Withdrawn: "wrong_key"})
	got, err = packages.Check(packages.Config{Release: "v0.3.0", Index: packagestest.DigestOf(withdrawn)}, withdrawn, &mainCfg, main)
	if err != nil || len(got) != 1 || got[0].OK {
		t.Errorf("Check of a withdrawal = %+v, %v; want no current version, and no refusal", got, err)
	}
}

// vectorIndexes gives the previous index and the index of a vector of the index
// of spec that has both, as the JSON text a release of modules gives.
func vectorIndexes(t *testing.T, name string) (previous, index []byte) {
	t.Helper()
	data, err := fs.ReadFile(spec.Format, "vectors/indexes/"+name+"/index.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Previous map[string]any `yaml:"previous"`
		Index    map[string]any `yaml:"index"`
	}
	if err := yaml.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	if vector.Previous == nil || vector.Index == nil {
		t.Fatalf("the vector %s has no previous index or no index", name)
	}
	if previous, err = json.Marshal(vector.Previous); err != nil {
		t.Fatal(err)
	}
	if index, err = json.Marshal(vector.Index); err != nil {
		t.Fatal(err)
	}
	return previous, index
}

// The scheduled job's check: each version that the pinned index gives and the
// newest withdraws, by spec's vectors of the index, where the previous index is
// the pinned one; none when the newest withdraws nothing more; and a refusal of
// an index that is not the pinned one, of one that is no index, and of one of
// an older release.
func TestTheNewestReleaseWithdrawsWhatThePinnedOneGives(t *testing.T) {
	t.Parallel()

	pinned, newest := vectorIndexes(t, "withdrawal")
	cfg := packages.Config{Release: "v0.3.0", Index: packagestest.DigestOf(pinned)}
	got, tasks, err := packages.Withdrawals(cfg, pinned, newest)
	// The times tables 0.1.0 were withdrawn already: the pinned index gives them no more.
	want := []packages.Withdrawal{{ID: "example/smallest", Version: "0.1.0", Reason: formatv0.WithdrawalReasonUnsuitableContent, Current: true}}
	if err != nil || !slices.Equal(got, want) || len(tasks) != 0 {
		t.Errorf("Withdrawals of the vector withdrawal = %+v, %+v, %v; want %+v and no task", got, tasks, err, want)
	}
	if got, tasks, err := packages.Withdrawals(cfg, pinned, pinned); err != nil || len(got)+len(tasks) != 0 {
		t.Errorf("Withdrawals with the pinned index as the newest = %+v, %+v, %v; want none", got, tasks, err)
	}

	// The template missing-factor was withdrawn already, and no version is withdrawn
	// anew.
	pinned, newest = vectorIndexes(t, "task-withdrawal")
	cfg = packages.Config{Release: "v0.2.0", Index: packagestest.DigestOf(pinned)}
	got, tasks, err = packages.Withdrawals(cfg, pinned, newest)
	wantTasks := []packages.TaskWithdrawal{
		{ID: "example/times-tables", Version: "0.1.0", Task: "seven-by-eight", Reason: formatv0.TaskWithdrawalReasonWrongKey},
		{ID: "example/times-tables", Version: "0.2.0", Task: "seven-by-eight", Reason: formatv0.TaskWithdrawalReasonWrongKey},
	}
	if err != nil || len(got) != 0 || !slices.Equal(tasks, wantTasks) {
		t.Errorf("Withdrawals of the vector task-withdrawal = %+v, %+v, %v; want %+v alone", got, tasks, err, wantTasks)
	}

	pinned, newest = vectorIndexes(t, "next-release")
	cfg = packages.Config{Release: "v0.1.0", Index: packagestest.DigestOf(pinned)}
	if got, tasks, err := packages.Withdrawals(cfg, pinned, newest); err != nil || len(got)+len(tasks) != 0 {
		t.Errorf("Withdrawals of the vector next-release = %+v, %+v, %v; want none", got, tasks, err)
	}
	// The newest the other way round: an index of a release before the pinned one.
	older := packages.Config{Release: "v0.2.0", Index: packagestest.DigestOf(newest)}
	if _, _, err := packages.Withdrawals(older, newest, pinned); !errors.Is(err, moduleindex.ErrLatest) {
		t.Errorf("Withdrawals of an older newest = %v, want moduleindex.ErrLatest", err)
	}
	if _, _, err := packages.Withdrawals(cfg, newest, newest); !errors.Is(err, packages.ErrIndex) {
		t.Errorf("Withdrawals of another pinned index = %v, want ErrIndex", err)
	}
	if _, _, err := packages.Withdrawals(cfg, pinned, []byte("[]")); !errors.Is(err, packages.ErrNewestIndex) {
		t.Errorf("Withdrawals of a newest that is no index = %v, want ErrNewestIndex", err)
	}
}

// An earlier version that lesson runs still take is given too, and its
// withdrawal is one, not of the current version; a withdrawal of an entry out
// of the window is none, since the image does not give it.
func TestAWithdrawalOfAVersionThatIsNotCurrentOrNotInTheWindow(t *testing.T) {
	t.Parallel()

	const earlier, newer = "sha256:0000000000000000000000000000000000000000000000000000000000000001", "sha256:0000000000000000000000000000000000000000000000000000000000000002"
	entries := func(withdrawn string) []packagestest.Entry {
		return []packagestest.Entry{
			{ID: "example/smallest", Version: "0.1.0", Format: module.FormatVersion, Digest: earlier, Release: "v0.1.0", Withdrawn: withdrawn},
			{ID: "example/smallest", Version: "0.2.0", Format: module.FormatVersion, Digest: newer, Release: "v0.2.0"},
			{ID: "example/older", Version: "0.1.0", Format: "0.3", Digest: outOfWindow, Release: "v0.1.0", Withdrawn: withdrawn},
		}
	}
	pinned := packagestest.Index(t, entries("")...)
	newest := packagestest.Index(t, entries("wrong_key")...)
	cfg := packages.Config{Release: "v0.2.0", Index: packagestest.DigestOf(pinned)}
	got, tasks, err := packages.Withdrawals(cfg, pinned, newest)
	want := []packages.Withdrawal{{ID: "example/smallest", Version: "0.1.0", Reason: formatv0.WithdrawalReasonWrongKey}}
	if err != nil || !slices.Equal(got, want) || len(tasks) != 0 {
		t.Errorf("Withdrawals = %+v, %+v, %v; want %+v and no task", got, tasks, err, want)
	}
}

// A task is named at each version of a module both releases name, one out of the
// window and one only the newest release holds among them, since a task withdrawn
// at one is given at none; those of a module that left modules are not.
func TestATaskIsWithdrawnAtWhicheverVersion(t *testing.T) {
	t.Parallel()

	entry := func(id, version, format, digest string, tasks map[string]string) packagestest.Entry {
		return packagestest.Entry{ID: id, Version: version, Format: format, Digest: formatv0.Digest("sha256:" + strings.Repeat(digest, 64)),
			Release: "v" + version, WithdrawnTasks: tasks}
	}
	left := entry("example/left", "0.1.0", module.FormatVersion, "4", nil)
	pinned := packagestest.Index(t, left, entry("example/m", "0.1.0", "0.3", "1", nil), entry("example/m", "0.2.0", module.FormatVersion, "2", nil))
	newest := packagestest.Index(t, entry("example/m", "0.1.0", "0.3", "1", map[string]string{"sum": "wrong_key", "add": "answer_leak"}),
		entry("example/m", "0.2.0", module.FormatVersion, "2", nil), entry("example/m", "0.3.0", module.FormatVersion, "3", map[string]string{"new": "unsuitable_content"}),
		entry("example/new", "0.3.0", module.FormatVersion, "5", map[string]string{"sum": "wrong_key"}))
	cfg := packages.Config{Release: "v0.2.0", Index: packagestest.DigestOf(pinned)}
	got, tasks, err := packages.Withdrawals(cfg, pinned, newest)
	want := []packages.TaskWithdrawal{
		{ID: "example/m", Version: "0.1.0", Task: "add", Reason: formatv0.TaskWithdrawalReasonAnswerLeak},
		{ID: "example/m", Version: "0.1.0", Task: "sum", Reason: formatv0.TaskWithdrawalReasonWrongKey},
		{ID: "example/m", Version: "0.3.0", Task: "new", Reason: formatv0.TaskWithdrawalReasonUnsuitableContent},
	}
	if err != nil || len(got) != 0 || !slices.Equal(tasks, want) {
		t.Errorf("Withdrawals = %+v, %+v, %v; want %+v alone", got, tasks, err, want)
	}
}

// A file of the digest that is no index, a folder that is a file, and a folder
// with no parent are refused before anything is fetched or laid.
func TestLayRefusesWhatItCannotLayInto(t *testing.T) {
	t.Parallel()

	rel := &packagestest.Release{}
	notIndex := []byte(`{"modules": []}`)
	rel.Put("v0.1.4", "module-index.json", notIndex)
	src := rel.Serve(t)
	if _, err := packages.Lay(t.Context(), src, packages.Config{Release: "v0.1.4", Index: packagestest.DigestOf(notIndex)}, filepath.Join(t.TempDir(), "p")); !errors.Is(err, packages.ErrIndex) {
		t.Errorf("Lay of no index = %v, want ErrIndex", err)
	}
	w := newWorld(t)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := packages.Lay(t.Context(), w.src, w.cfg, file); err == nil {
		t.Error("Lay into a file: no error")
	}
	if _, err := packages.Lay(t.Context(), w.src, w.cfg, filepath.Join(t.TempDir(), "no", "parent")); err == nil {
		t.Error("Lay into a folder with no parent: no error")
	}
	if _, err := packages.Check(packages.Config{Release: "v0.1.4", Index: packagestest.DigestOf(notIndex)}, notIndex, nil, nil); !errors.Is(err, packages.ErrIndex) {
		t.Errorf("Check of no index = %v, want ErrIndex", err)
	}
}

// A set says which digests the image gives, which version of a module is
// current, and where each file of a device part lies.
func TestTheSetGivesTheStatusTheCurrentVersionAndTheFiles(t *testing.T) {
	t.Parallel()

	older, newer := packagestest.Built(t, "smallest"), packagestest.Built(t, "smallest", "0.2.0")
	media := packagestest.Built(t, "with-media-and-notice")
	set := packagestest.Set(t,
		packagestest.Entry{Pkg: older, Release: "v0.1.0"},
		packagestest.Entry{Pkg: newer, Release: "v0.2.0", Withdrawn: "wrong_key"},
		packagestest.Entry{Pkg: media, Release: "v0.2.0"},
		packagestest.Entry{ID: "example/older", Version: "0.1.0", Format: "0.3", Digest: outOfWindow, Release: "v0.1.0"},
		// A digest two entries name is given when either gives it.
		packagestest.Entry{ID: "example/twice", Version: "0.1.0", Format: module.FormatVersion, Digest: older.Digest, Release: "v0.1.0", Withdrawn: "wrong_key"},
	)
	for digest, want := range map[formatv0.Digest]packages.Status{
		older.Digest: packages.Given,
		newer.Digest: packages.NotGiven,
		media.Digest: packages.Given,
		outOfWindow:  packages.NotGiven,
		packagestest.DigestOf([]byte("no package")): packages.Unknown,
	} {
		if got := set.Status(digest); got != want {
			t.Errorf("Status(%s) = %v, want %v", digest, got, want)
		}
	}
	if got, want := set.NotGiven(), slices.Sorted(slices.Values([]string{string(newer.Digest), string(outOfWindow)})); !slices.Equal(got, want) {
		t.Errorf("NotGiven = %v, want %v", got, want)
	}

	if pkg, ok := set.Current("example/smallest"); !ok || pkg.Digest != older.Digest {
		t.Errorf("Current of a module whose newest version is withdrawn = %v, %v; want the older", pkg, ok)
	}
	if pkg, ok := set.Current("example/older"); ok {
		t.Errorf("Current of a module out of the window = %v, want none", pkg.Digest)
	}
	if pkg, ok := set.Current("example/none"); ok {
		t.Errorf("Current of a module the index does not name = %v, want none", pkg.Digest)
	}
	want := []formatv0.ModuleID{"example/older", "example/smallest", "example/twice", "example/with-media-and-notice"}
	if got := set.Modules(); !slices.Equal(got, want) {
		t.Errorf("Modules = %v, want %v", got, want)
	}
	if !set.Names("example/older") || set.Names("example/none") {
		t.Error("Names does not tell the modules of the index")
	}

	for path, data := range map[string][]byte{
		"LICENSE":                media.Files["device/LICENSE"],
		"NOTICE":                 media.Files["device/NOTICE"],
		"media/pictures/dot.png": media.Files["device/media/pictures/dot.png"],
	} {
		name, digest, ok := set.DeviceFile(media.Digest, path)
		got, err := os.ReadFile(name)
		if !ok || err != nil || digest != packagestest.DigestOf(data) || !bytes.Equal(got, data) {
			t.Errorf("DeviceFile(%s) = %s, %s, %v: %v", path, name, digest, ok, err)
		}
	}
	for _, missing := range []struct {
		digest formatv0.Digest
		path   string
	}{{media.Digest, "media/none.png"}, {media.Digest, "device/LICENSE"}, {older.Digest, "NOTICE"}, {outOfWindow, "LICENSE"}} {
		if _, _, ok := set.DeviceFile(missing.digest, missing.path); ok {
			t.Errorf("DeviceFile(%s, %s) is there", missing.digest, missing.path)
		}
	}
}

// Teachers gives, by each anchor skill, the modules whose current version suits
// the learner and names it in teaches of its entry, by their IDs: not a module
// whose audience the learner is not in, nor one whose newest version, withdrawn,
// teaches it and whose current version does not.
func TestTheTeachersOfAnAnchorSkillAreTheCurrentVersionsThatSuit(t *testing.T) {
	t.Parallel()

	quiet := func(path string, data []byte) []byte {
		if path == "skill-graph.yaml" {
			teaches := []byte("    teaches: [core.multiplication-table]\n")
			if !bytes.Contains(data, teaches) {
				t.Fatal("the skill graph of choices does not teach core.multiplication-table as the test edits it")
			}
			data = bytes.ReplaceAll(data, teaches, nil)
		}
		return data
	}
	lapsed := packagestest.As("example/lapsed", "[under_13, adult]")
	set := packagestest.Set(t,
		packagestest.Entry{Pkg: packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.As("example/young", "[under_13, adult]")), Release: "v0.1.0"},
		packagestest.Entry{Pkg: packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.As("example/grown", "[adult]")), Release: "v0.1.0"},
		packagestest.Entry{Pkg: packagestest.OwnEdited(t, "choices", "1.0.0", func(path string, data []byte) []byte {
			return quiet(path, lapsed(path, data))
		}), Release: "v0.1.0"},
		packagestest.Entry{Pkg: packagestest.OwnEdited(t, "choices", "1.1.0", lapsed), Release: "v0.2.0", Withdrawn: "wrong_key"},
		packagestest.Entry{Pkg: packagestest.Built(t, "smallest"), Release: "v0.1.0"},
	)
	for category, want := range map[formatv0.AgeCategory][]formatv0.ModuleID{
		formatv0.AgeCategoryUnder13: {"example/young"},
		formatv0.AgeCategoryAdult:   {"example/grown", "example/young"},
	} {
		got := set.Teachers(category)
		if len(got) != 1 || !slices.Equal(got["core.multiplication-table"], want) {
			t.Errorf("Teachers(%s) = %v, want %v of core.multiplication-table alone", category, got, want)
		}
	}
	if got := set.Teachers(formatv0.AgeCategoryFrom13ToConsent); len(got) != 0 {
		t.Errorf("Teachers of a category no module suits = %v, want none", got)
	}
	if _, ok := set.CurrentFor("example/grown", formatv0.AgeCategoryUnder13); ok {
		t.Error("CurrentFor gives a child a module for adults")
	}
	if _, ok := set.CurrentFor("example/grown", formatv0.AgeCategoryAdult); !ok {
		t.Error("CurrentFor gives an adult no module for adults")
	}
}

// The deployment's list narrows what the set offers: a module it leaves out has
// no package to offer and teaches nothing, but keeps its current version, for
// the runs open on it. An ID the index does not hold is refused, with the set
// as it was, and no list offers the whole index again.
func TestTheListOfTheDeploymentNarrowsWhatTheSetOffers(t *testing.T) {
	t.Parallel()

	set := packagestest.Set(t,
		packagestest.Entry{Pkg: packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.As("example/young", "[under_13, adult]")), Release: "v0.1.0"},
		packagestest.Entry{Pkg: packagestest.OwnEdited(t, "choices", "1.0.0", packagestest.As("example/grown", "[adult]")), Release: "v0.1.0"},
	)
	adult := formatv0.AgeCategoryAdult
	if _, ok := set.OfferedFor("example/young", adult); !ok || !set.Listed("example/young") {
		t.Error("with no list, the set does not offer a module of the index")
	}
	if err := set.List([]formatv0.ModuleID{"example/grown"}); err != nil {
		t.Fatalf("List of a module of the index: %v", err)
	}
	if _, ok := set.OfferedFor("example/young", adult); ok || set.Listed("example/young") {
		t.Error("the set offers a module the list leaves out")
	}
	if _, ok := set.CurrentFor("example/young", adult); !ok {
		t.Error("a module the list leaves out lost its current version")
	}
	if _, ok := set.OfferedFor("example/grown", adult); !ok {
		t.Error("the set does not offer the module the list names")
	}
	if _, ok := set.OfferedFor("example/grown", formatv0.AgeCategoryUnder13); ok {
		t.Error("the list offers a child a module for adults")
	}
	if got := set.Teachers(adult); !slices.Equal(got["core.multiplication-table"], []formatv0.ModuleID{"example/grown"}) {
		t.Errorf("Teachers = %v, want example/grown alone", got)
	}

	err := set.List([]formatv0.ModuleID{"example/young", "example/missing", "example/gone"})
	if !errors.Is(err, packages.ErrNotListed) || !strings.HasSuffix(err.Error(), ": example/missing, example/gone") {
		t.Errorf("List of IDs the index does not hold: %v, want %v naming them", err, packages.ErrNotListed)
	}
	if set.Listed("example/young") {
		t.Error("a refused list changed the set")
	}
	if err := set.List(nil); err != nil || !set.Listed("example/young") {
		t.Errorf("List(nil) = %v, and the set does not offer the whole index again", err)
	}
}

// ReadIndex reads the index of a laid folder by the digest pinned, and none of
// its packages.
func TestReadIndexReadsThePinnedIndexAlone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	dir := filepath.Join(t.TempDir(), "packages")
	if _, err := packages.Lay(t.Context(), w.src, w.cfg, dir); err != nil {
		t.Fatal(err)
	}
	index, err := packages.ReadIndex(dir, w.cfg)
	if err != nil || len(index.Modules) != 3 {
		t.Fatalf("ReadIndex = %d modules, %v; want the three of the index", len(index.Modules), err)
	}
	if err := packages.NotInIndex(index, []formatv0.ModuleID{"example/older"}); err != nil {
		t.Errorf("Unlisted of a module of the index: %v", err)
	}
	other := w.cfg
	other.Index = outOfWindow
	if _, err := packages.ReadIndex(dir, other); !errors.Is(err, packages.ErrIndex) {
		t.Errorf("ReadIndex by another digest: %v, want %v", err, packages.ErrIndex)
	}
	if _, err := packages.ReadIndex(t.TempDir(), w.cfg); err == nil {
		t.Error("ReadIndex of a folder with no index gave no error")
	}
}

// LayFrom lays the release whose files a local folder holds flat, by the digest
// of its own index, whatever release each entry names, and writes the pin of
// the folder laid: the newest release the index names, a course's too. Read by
// that pin, ReadLocal gives the set, and by modules.json's, the folder is
// another release's. An archive the folder lacks comes from the release its
// entry names; with no release to fetch from, nothing is laid. A folder with no
// index, or an index that names no release, is refused.
func TestLayFromLaysALocalReleaseAndReadLocalReadsIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	course := packagestest.Course{ID: "example/course", Version: "1.0.0", Release: "v0.4.0", Title: "Course",
		Grades: []formatv0.CourseGrade{{Grade: 1, Module: "example/smallest"}}}
	index := packagestest.IndexWith(t, []packagestest.Course{course},
		packagestest.Entry{Pkg: w.smallest, Release: "v0.2.0"},
		packagestest.Entry{Pkg: w.media, Release: "v0.3.0"},
		packagestest.Entry{ID: "example/older", Version: "0.1.0", Format: "0.3", Digest: outOfWindow, Release: "v0.1.0"},
	)
	from := t.TempDir()
	files := map[string][]byte{
		packages.IndexFile:                          index,
		packagestest.ArchiveName(w.smallest.Digest): packagestest.Archive(t, w.smallest.Files),
		packagestest.ArchiveName(w.media.Digest):    packagestest.Archive(t, w.media.Files),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(from, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(t.TempDir(), "packages")
	cfg, laid, err := packages.LayFrom(t.Context(), packages.Source{Dir: from}, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := packages.Config{Release: "v0.4.0", Index: packagestest.DigestOf(index)}
	if cfg != want || laid.Packages != 2 {
		t.Errorf("LayFrom = %+v, %+v; want %+v and 2 packages", cfg, laid, want)
	}
	pin, err := os.ReadFile(filepath.Join(dir, packages.PinFile))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := packages.ParseConfig(pin); err != nil || got != want {
		t.Errorf("the pin of the folder = %s, %v; want %+v", pin, err, want)
	}
	set, err := packages.ReadLocal(dir)
	if err != nil || set.Release != "v0.4.0" || len(set.Packages) != 2 || len(set.Courses()) != 1 {
		t.Fatalf("ReadLocal = %v, %v; want the release, both packages and the course", set, err)
	}
	if _, err := packages.Read(dir, w.cfg); !errors.Is(err, packages.ErrIndex) {
		t.Errorf("Read by another pin = %v, want ErrIndex", err)
	}

	if err := os.Remove(filepath.Join(from, packagestest.ArchiveName(w.media.Digest))); err != nil {
		t.Fatal(err)
	}
	published := w.src
	published.Dir = from
	if _, laid, err := packages.LayFrom(t.Context(), published, filepath.Join(t.TempDir(), "packages")); err != nil || laid.Packages != 2 {
		t.Errorf("LayFrom with an archive of an earlier release = %+v, %v; want it fetched from that release", laid, err)
	}
	if asked := w.rel.Asked(); len(asked) != 1 || asked[0] != "v0.3.0/"+packagestest.ArchiveName(w.media.Digest) {
		t.Errorf("the releases were asked for %v, want the archive the folder lacks alone", asked)
	}
	short := filepath.Join(t.TempDir(), "packages")
	if _, _, err := packages.LayFrom(t.Context(), packages.Source{Dir: from}, short); !errors.Is(err, packages.ErrFetch) {
		t.Errorf("LayFrom with an archive missing = %v, want ErrFetch", err)
	}
	if _, err := os.Stat(short); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("LayFrom that failed left %s: %v", short, err)
	}
	if _, _, err := packages.LayFrom(t.Context(), packages.Source{Dir: t.TempDir()}, short); !errors.Is(err, packages.ErrFetch) {
		t.Errorf("LayFrom of a folder with no index = %v, want ErrFetch", err)
	}
	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, packages.IndexFile), packagestest.Index(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := packages.LayFrom(t.Context(), packages.Source{Dir: empty}, short); !errors.Is(err, packages.ErrIndex) {
		t.Errorf("LayFrom of an index that names no release = %v, want ErrIndex", err)
	}
	if _, err := packages.ReadLocal(t.TempDir()); err == nil {
		t.Error("ReadLocal of a folder with no pin: no error")
	}
}

// The courses of the set are each course of the index by its current version,
// the newest in api's window, in the order of their IDs; a course whose every
// version is of another format is left out, and the grades are the course's
// own, whether the set offers their modules or not.
func TestTheCoursesOfTheSetAreTheirCurrentVersions(t *testing.T) {
	t.Parallel()

	smallest := packagestest.Built(t, "smallest")
	yes := true
	grades := []formatv0.CourseGrade{{Grade: 1, Module: "example/smallest"}, {Grade: 2, Module: "example/elsewhere"}}
	set := packagestest.SetWith(t, []packagestest.Course{
		{ID: "example/b-course", Version: "1.0.0", Release: "v0.1.0", Title: "Old", Grades: grades[:1]},
		{ID: "example/b-course", Version: "1.1.0", Release: "v0.2.0", Title: "New", Evolving: &yes, Grades: grades},
		{ID: "example/b-course", Version: "2.0.0", Format: "0.4", Release: "v0.3.0", Title: "Another format", Grades: grades},
		{ID: "example/a-course", Version: "0.1.0", Release: "v0.1.0", Title: "First", Grades: grades[:1]},
		{ID: "example/gone", Version: "1.0.0", Format: "0.4", Release: "v0.1.0", Title: "Out of the window", Grades: grades[:1]},
	}, packagestest.Entry{Pkg: smallest, Release: "v0.1.0"})
	courses := set.Courses()
	if len(courses) != 2 || courses[0].ID != "example/a-course" || courses[1].ID != "example/b-course" {
		t.Fatalf("Courses = %+v, want a-course and b-course", courses)
	}
	b := courses[1]
	if b.Version != "1.1.0" || b.Title != "New" || b.Evolving == nil || !*b.Evolving || !slices.Equal(b.Grades, grades) {
		t.Errorf("the current version of b-course = %+v, want 1.1.0 with both grades", b)
	}
}
