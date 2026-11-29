package packages

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// A file of the release past its limit is refused, and so is an archive whose
// files say they unpack to more than theirs.
func TestTheLimitsHold(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 11))
	}))
	t.Cleanup(server.Close)
	src := Source{Base: server.URL}
	if _, err := src.fetch(t.Context(), server.Client(), "v0.1.0", "f", 10); !errors.Is(err, ErrFetch) {
		t.Errorf("fetch past its limit = %v, want ErrFetch", err)
	}
	if data, err := src.fetch(t.Context(), server.Client(), "v0.1.0", "f", 11); err != nil || len(data) != 11 {
		t.Errorf("fetch at its limit = %d bytes, %v", len(data), err)
	}
	if _, err := (Source{Base: "http://127.0.0.1:1"}).fetch(t.Context(), server.Client(), "v0.1.0", "f", 10); !errors.Is(err, ErrFetch) {
		t.Errorf("fetch from no server = %v, want ErrFetch", err)
	}

	// The same of a local folder: a file past its limit, one at it, one not
	// there, and a folder in place of a file.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), bytes.Repeat([]byte("x"), 11), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	local := Source{Dir: dir}
	if _, err := local.fetch(t.Context(), nil, "", "f", 10); !errors.Is(err, ErrFetch) {
		t.Errorf("a local file past its limit = %v, want ErrFetch", err)
	}
	if data, err := local.fetch(t.Context(), nil, "", "f", 11); err != nil || len(data) != 11 {
		t.Errorf("a local file at its limit = %d bytes, %v", len(data), err)
	}
	for _, name := range []string{"missing", "d"} {
		if _, err := local.fetch(t.Context(), nil, "", name, 10); !errors.Is(err, ErrFetch) {
			t.Errorf("the local %s = %v, want ErrFetch", name, err)
		}
	}

	// The header says more than maxUnpacked; the bytes never come.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "inventory.json", Mode: 0o644, Size: maxUnpacked + 1, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_ = tw.Flush()
	_ = gz.Close()
	if _, err := unpack(buf.Bytes()); !errors.Is(err, ErrArchive) {
		t.Errorf("unpack past its limit = %v, want ErrArchive", err)
	}
}
