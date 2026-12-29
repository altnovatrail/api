package server_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/altnovatrail/api/internal/server"
)

// The origins app is opened at: its site's and its native shell's.
const (
	appOrigin   = "https://app.example"
	shellOrigin = "capacitor://localhost"
)

// routesOf is the routes with app's origins and a few paths of the tests' own: one
// that fails, one that panics and one that flushes.
func routesOf(origins ...string) http.Handler {
	return server.Routes(slog.New(slog.DiscardHandler), origins, func(mux *http.ServeMux) {
		mux.HandleFunc("POST /refused", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})
		mux.HandleFunc("POST /panics", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Own", "lost")
			panic("a handler's fault")
		})
		mux.HandleFunc("GET /flushes", func(w http.ResponseWriter, _ *http.Request) {
			http.NewResponseController(w).Flush()
		})
	})
}

func ask(t *testing.T, h http.Handler, method, path, origin string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Where app is opened, by the origins api is told and the one a request comes
// from: the site and the shell, and the shell alone where api stands on the
// site's own origin.
var opened = map[string]struct {
	origins []string
	from    string
}{
	"the site":                            {[]string{appOrigin, shellOrigin}, appOrigin},
	"the shell":                           {[]string{appOrigin, shellOrigin}, shellOrigin},
	"the shell, api on the site's origin": {[]string{shellOrigin}, shellOrigin},
	"the site with no shell":              {[]string{appOrigin}, appOrigin},
}

// Each origin of app gets CORS on every answer, by its own name: a refusal, a
// 404, a panic's 500 whose headers were cleared, the health check and an answer
// begun by a flush.
func TestCORSIsOnEveryAnswerToApp(t *testing.T) {
	t.Parallel()

	for name, o := range opened {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			corsOnEveryAnswer(t, routesOf(o.origins...), o.from)
		})
	}
}

func corsOnEveryAnswer(t *testing.T, h http.Handler, from string) {
	t.Helper()
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPost, "/refused", http.StatusUnauthorized},
		{http.MethodGet, "/nowhere", http.StatusNotFound},
		{http.MethodPost, "/panics", http.StatusInternalServerError},
		{http.MethodGet, "/health", http.StatusOK},
		{http.MethodGet, "/flushes", http.StatusOK},
	} {
		w := ask(t, h, tc.method, tc.path, from)
		if w.Code != tc.status {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, w.Code, tc.status)
		}
		if got := w.Header().Values("Access-Control-Allow-Origin"); len(got) != 1 || got[0] != from ||
			w.Header().Get("Access-Control-Expose-Headers") != "Retry-After" ||
			w.Header().Get("Vary") != "Origin" {
			t.Errorf("%s %s: headers %v, want CORS to app", tc.method, tc.path, w.Header())
		}
		if w.Header().Get("X-Own") != "" {
			t.Errorf("%s %s kept the handler's own header on the answer of its panic", tc.method, tc.path)
		}
	}
}

func TestAPreflightOfAppIsAnswered(t *testing.T) {
	t.Parallel()

	for where, o := range opened {
		w := ask(t, routesOf(o.origins...), http.MethodOptions, "/novatrail.api.v1.AccountService/GetAccount", o.from,
			"Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", "authorization, content-type")
		want := map[string]string{
			"Access-Control-Allow-Origin":  o.from,
			"Access-Control-Allow-Methods": "GET, POST",
			"Access-Control-Allow-Headers": "Authorization, Content-Type, Connect-Protocol-Version, Connect-Timeout-Ms",
			"Access-Control-Max-Age":       "7200",
		}
		if w.Code != http.StatusNoContent {
			t.Errorf("%s: preflight = %d, want 204", where, w.Code)
		}
		for name, value := range want {
			if got := w.Header().Get(name); got != value {
				t.Errorf("%s: %s = %q, want %q", where, name, got, value)
			}
		}
	}
}

// Another origin, one that only resembles the shell's among them, and a request
// with none get no CORS; the site gets none from api on its own origin; and api
// told no origin answers none to anyone.
func TestNoCORSForAnyoneElse(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		h      http.Handler
		origin string
	}{
		"another origin":                 {routesOf(appOrigin, shellOrigin), "https://other.example"},
		"another host of the shell":      {routesOf(appOrigin, shellOrigin), "capacitor://localhost.example"},
		"another scheme on localhost":    {routesOf(appOrigin, shellOrigin), "https://localhost"},
		"the opaque origin":              {routesOf(appOrigin, shellOrigin), "null"},
		"no origin":                      {routesOf(appOrigin, shellOrigin), ""},
		"a shell api is not told of":     {routesOf(appOrigin), shellOrigin},
		"the site, api on its origin":    {routesOf(shellOrigin), appOrigin},
		"no origins, asked by the site":  {routesOf(), appOrigin},
		"no origins, asked by the shell": {routesOf(), shellOrigin},
	} {
		for _, method := range []string{http.MethodGet, http.MethodOptions} {
			w := ask(t, tc.h, method, "/health", tc.origin, "Access-Control-Request-Method", "POST")
			if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
				t.Errorf("%s, %s: Access-Control-Allow-Origin = %q, want none", name, method, got)
			}
		}
	}
}
