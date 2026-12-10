package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func runRemoteRoutingCommand(command string, target string, routing ...string) (int, string, string) {
	args := []string{command, "--json"}
	if command == "extract-relevant" {
		args = append(args, "--path", target, "--context", "installation")
	} else {
		args = append(args, "--url", target)
	}
	args = append(args, routing...)
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func countingRemoteServer(t *testing.T, hits *atomic.Int32, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Defends preflight routing validation for both URL commands: an unknown mode
// or a forced tier without its environment URL is exit 2 with the exact
// env-only remedy, and neither the page nor the model receives a request.
func TestExtractCommandsViaValidationPrecedesFetchAndModel(t *testing.T) {
	cases := []struct {
		name    string
		via     string
		want    string
		notWant string
	}{
		{name: "unknown", via: "bogus", want: `invalid argument "bogus" for "--via" flag: use auto, direct, proxy, or flaresolverr`},
		{name: "proxy", via: "proxy", want: `invalid argument "proxy" for "--via" flag: --via proxy requires a proxy URL: set FETCH_PROXY_URL`, notWant: "pass --proxy"},
		{name: "flaresolverr", via: "flaresolverr", want: `invalid argument "flaresolverr" for "--via" flag: --via flaresolverr requires a FlareSolverr URL: set FETCH_FLARESOLVERR_URL`, notWant: "pass --flaresolverr"},
	}
	for _, command := range []string{"extract-relevant", "extract-links"} {
		for _, tc := range cases {
			t.Run(command+"/"+tc.name, func(t *testing.T) {
				t.Setenv("FETCH_PROXY_URL", "")
				t.Setenv("FETCH_FLARESOLVERR_URL", "")
				var pageHits, modelHits atomic.Int32
				page := countingRemoteServer(t, &pageHits, http.StatusOK, remoteTestPage)
				model := countingRemoteServer(t, &modelHits, http.StatusOK, `{}`)
				pointExtractRelevantAt(t, model)

				code, out, errOut := runRemoteRoutingCommand(command, page.URL, "--via", tc.via)
				if code != 2 {
					t.Fatalf("exit code = %d, want 2; stdout=%q stderr=%q", code, out, errOut)
				}
				var payload struct {
					Message string `json:"message"`
				}
				if err := json.Unmarshal([]byte(out), &payload); err != nil {
					t.Fatalf("error output is not JSON: %v; %q", err, out)
				}
				if payload.Message != tc.want {
					t.Errorf("error = %q, want %q", payload.Message, tc.want)
				}
				if tc.notWant != "" && strings.Contains(payload.Message, tc.notWant) {
					t.Errorf("env-only command names an unavailable flag %q: %q", tc.notWant, payload.Message)
				}
				if pageHits.Load() != 0 || modelHits.Load() != 0 {
					t.Errorf("page hits = %d, model hits = %d; both must be zero", pageHits.Load(), modelHits.Load())
				}
			})
		}
	}
}

// Defends the URL-only routing flags on extract-relevant: selecting a tier for
// a local path is an exit-2 --path error before a model request, for both
// --via and --no-fallback.
func TestExtractRelevantRoutingFlagsRejectLocalPathBeforeModel(t *testing.T) {
	for _, routing := range [][]string{{"--via", "direct"}, {"--no-fallback"}} {
		t.Run(strings.Join(routing, " "), func(t *testing.T) {
			var modelHits atomic.Int32
			model := countingRemoteServer(t, &modelHits, http.StatusOK, `{}`)
			pointExtractRelevantAt(t, model)

			code, out, errOut := runRemoteRoutingCommand("extract-relevant", t.TempDir(), routing...)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2; stdout=%q stderr=%q", code, out, errOut)
			}
			want := "--via and --no-fallback require --path to be an HTTP/HTTPS URL"
			if !strings.Contains(out+errOut, want) {
				t.Errorf("error = %q, want it to contain %q", out+errOut, want)
			}
			if modelHits.Load() != 0 {
				t.Errorf("model hits = %d, want zero", modelHits.Load())
			}
		})
	}
}

// Defends direct-only routing for both commands: --via direct and its
// --no-fallback alias stop at the direct 403, name that status, and never
// contact either configured fallback tier or the model.
func TestExtractCommandsDirectOnlyNeverContactsFallbacks(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		for _, routing := range [][]string{{"--via", "direct"}, {"--no-fallback"}} {
			t.Run(command+"/"+strings.Join(routing, " "), func(t *testing.T) {
				var directHits, proxyHits, flareHits, modelHits atomic.Int32
				direct := countingRemoteServer(t, &directHits, http.StatusForbidden, "blocked")
				proxy := countingRemoteServer(t, &proxyHits, http.StatusOK, remoteTestPage)
				model := countingRemoteServer(t, &modelHits, http.StatusOK, `{}`)
				flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					flareHits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprint(w, `{"status":"ok","solution":{"status":200,"response":"rendered"}}`)
				}))
				t.Cleanup(flare.Close)
				t.Setenv("FETCH_PROXY_URL", proxy.URL)
				t.Setenv("FETCH_FLARESOLVERR_URL", flare.URL)
				pointExtractRelevantAt(t, model)

				code, out, errOut := runRemoteRoutingCommand(command, direct.URL, routing...)
				if code == 0 || !strings.Contains(out+errOut, "direct tier: HTTP 403") {
					t.Fatalf("exit code = %d, error = %q; want a failure naming the direct tier and 403", code, out+errOut)
				}
				if directHits.Load() == 0 {
					t.Error("the direct tier was not requested")
				}
				if proxyHits.Load() != 0 || flareHits.Load() != 0 || modelHits.Load() != 0 {
					t.Errorf("proxy hits = %d, FlareSolverr hits = %d, model hits = %d; all must be zero", proxyHits.Load(), flareHits.Load(), modelHits.Load())
				}
			})
		}
	}
}

// Defends forced proxy routing for both commands: --via proxy reads the fake
// proxy's page without requesting the direct target, then returns the normal
// extracted content rather than a routing error.
func TestExtractCommandsViaProxyReadsThroughProxy(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		t.Run(command, func(t *testing.T) {
			var directHits, proxyHits atomic.Int32
			direct := countingRemoteServer(t, &directHits, http.StatusOK, "DIRECT")
			proxy := countingRemoteServer(t, &proxyHits, http.StatusOK, remoteTestPage)
			t.Setenv("FETCH_PROXY_URL", proxy.URL)
			t.Setenv("FETCH_FLARESOLVERR_URL", "")
			model := fakeLLM(t, func(string) string { return "install with brew" })
			pointExtractRelevantAt(t, model)

			code, out, errOut := runRemoteRoutingCommand(command, direct.URL, "--via", "proxy")
			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", code, out, errOut)
			}
			if directHits.Load() != 0 || proxyHits.Load() != 1 {
				t.Errorf("direct hits = %d, proxy hits = %d; want 0 and 1", directHits.Load(), proxyHits.Load())
			}
			want := "/docs"
			if command == "extract-relevant" {
				want = "install with brew"
			}
			if !strings.Contains(out, want) {
				t.Errorf("output = %q, want proxy page content %q", out, want)
			}
		})
	}
}
