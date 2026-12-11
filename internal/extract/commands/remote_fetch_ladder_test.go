package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samestrin/llm-extract-axi/v2/internal/support/fetch"
)

const remoteTestPage = `<html><body><p>install with brew</p><p><a href="/docs">Docs</a></p></body></html>`

func remotePageServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func fetchRemoteForCommand(command, targetURL string, timeout int) (string, []LinkInfo, error) {
	if command == "extract-relevant" {
		text, _, err := fetchURL(context.Background(), targetURL, timeout, fetch.ViaAuto)
		return text, nil, err
	}
	links, _, _, err := fetchAndExtractLinks(context.Background(), targetURL, timeout, fetch.ViaAuto)
	return "", links, err
}

func requireRemotePage(t *testing.T, command, targetURL string, timeout int) {
	t.Helper()
	text, links, err := fetchRemoteForCommand(command, targetURL, timeout)
	if err != nil {
		t.Fatalf("%s failed to read the successful fallback page: %v", command, err)
	}
	if command == "extract-relevant" {
		if !strings.Contains(text, "install with brew") {
			t.Errorf("extract-relevant read %q, want the fallback page text", text)
		}
		return
	}
	if len(links) != 1 || !strings.HasSuffix(links[0].Href, "/docs") {
		t.Errorf("extract-links read %+v, want the fallback page link", links)
	}
}

// Defends auto routing for both URL commands: a direct 403 is not the final
// page when FETCH_PROXY_URL is configured; the proxy's HTML is converted or
// parsed exactly as a direct success would be.
func TestExtractCommandsReadProxySuccessAfterDirect403(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("FETCH_FLARESOLVERR_URL", "")
			direct := remotePageServer(t, http.StatusForbidden, "blocked")
			var proxyHits atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxyHits.Add(1)
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprint(w, remoteTestPage)
			}))
			t.Cleanup(proxy.Close)
			t.Setenv("FETCH_PROXY_URL", proxy.URL)

			requireRemotePage(t, command, direct.URL, 1)
			if proxyHits.Load() != 1 {
				t.Errorf("proxy hits = %d, want 1", proxyHits.Load())
			}
		})
	}
}

// Defends challenge routing for both URL commands: the direct challenge page
// reaches the configured FlareSolverr endpoint and the rendered HTML is used.
func TestExtractCommandsReadFlareSolverrSuccessAfterChallenge(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("FETCH_PROXY_URL", "")
			direct := remotePageServer(t, http.StatusForbidden, "<title>Just a moment...</title>")
			flareHit := false
			flare := flareJSONStub(t, &flareHit, remoteTestPage)
			t.Cleanup(flare.Close)
			t.Setenv("FETCH_FLARESOLVERR_URL", flare.URL)

			requireRemotePage(t, command, direct.URL, 1)
			if !flareHit {
				t.Error("the challenge page did not reach FlareSolverr")
			}
		})
	}
}

// Defends the command boundary's strict success status: without configured
// tiers a 403 names that status, and a 204 or 206 is an HTTP error rather than
// an empty or partial page accepted by the shared ladder's any-2xx contract.
func TestExtractCommandsRejectNon200WithoutFallback(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		for _, status := range []int{http.StatusForbidden, http.StatusNoContent, http.StatusPartialContent} {
			t.Run(fmt.Sprintf("%s/%d", command, status), func(t *testing.T) {
				t.Setenv("FETCH_PROXY_URL", "")
				t.Setenv("FETCH_FLARESOLVERR_URL", "")
				page := remotePageServer(t, status, remoteTestPage)

				text, links, err := fetchRemoteForCommand(command, page.URL, 1)
				if err == nil || !strings.Contains(err.Error(), "direct tier: ") || !strings.Contains(err.Error(), fmt.Sprint(status)) {
					t.Fatalf("status %d returned text %q, links %+v, error %v; want an error naming the direct tier and the status", status, text, links, err)
				}
				if status != http.StatusForbidden && !strings.Contains(err.Error(), "HTTP error:") {
					t.Errorf("status %d error = %q, want HTTP error wording", status, err)
				}
				if text != "" || len(links) != 0 {
					t.Errorf("failed status produced content: text %q, links %+v", text, links)
				}
			})
		}
	}
}

// Defends the honest command User-Agent and the explicit environment override:
// each command names itself by default, while FETCH_USER_AGENT always wins.
func TestExtractCommandsUserAgent(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		for _, override := range []string{"", "caller-selected-agent"} {
			t.Run(fmt.Sprintf("%s/override=%q", command, override), func(t *testing.T) {
				t.Setenv("FETCH_PROXY_URL", "")
				t.Setenv("FETCH_FLARESOLVERR_URL", "")
				t.Setenv("FETCH_USER_AGENT", override)
				var got atomic.Value
				page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got.Store(r.UserAgent())
					w.Header().Set("Content-Type", "text/html")
					_, _ = fmt.Fprint(w, remoteTestPage)
				}))
				t.Cleanup(page.Close)

				requireRemotePage(t, command, page.URL, 1)
				want := override
				if want == "" {
					want = "llm-extract/1.0 (" + command + ")"
				}
				if got.Load() != want {
					t.Errorf("User-Agent = %q, want %q", got.Load(), want)
				}
			})
		}
	}
}

// Defends failed fallback honesty: after the direct 403, a proxy that keeps
// failing is the error returned by both commands, never an empty page result.
func TestExtractCommandsReturnFailedProxyError(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("FETCH_FLARESOLVERR_URL", "")
			t.Setenv("FETCH_MAX_RETRIES", "0")
			direct := remotePageServer(t, http.StatusForbidden, "blocked")
			proxy := remotePageServer(t, http.StatusBadGateway, "proxy failed")
			t.Setenv("FETCH_PROXY_URL", proxy.URL)

			text, links, err := fetchRemoteForCommand(command, direct.URL, 1)
			if err == nil || !strings.Contains(err.Error(), "proxy tier: HTTP 502") {
				t.Fatalf("failed proxy returned text %q, links %+v, error %v; want its 502 error under the proxy tier", text, links, err)
			}
			if text != "" || len(links) != 0 {
				t.Errorf("failed proxy produced content: text %q, links %+v", text, links)
			}
		})
	}
}

// Defends flag plumbing and default retries together: --timeout 1 bounds each
// attempt rather than the whole ladder, and an attempt timeout followed by a
// 500 still gets the default two retries, so the third request can succeed.
func TestExtractCommandsTimeoutIsPerAttemptWithDefaultRetries(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("FETCH_MAX_RETRIES", "")
			t.Setenv("FETCH_PROXY_URL", "")
			t.Setenv("FETCH_FLARESOLVERR_URL", "")
			var attempts atomic.Int32
			page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch attempts.Add(1) {
				case 1:
					<-r.Context().Done()
					return
				case 2:
					w.WriteHeader(http.StatusInternalServerError)
					return
				default:
					w.Header().Set("Content-Type", "text/html")
					_, _ = fmt.Fprint(w, remoteTestPage)
				}
			}))
			t.Cleanup(page.Close)

			started := time.Now()
			var out string
			var err error
			if command == "extract-relevant" {
				model := fakeLLM(t, func(string) string { return "install with brew" })
				pointExtractRelevantAt(t, model)
				out, err = runExtractRelevantCmd(t, "--path", page.URL, "--context", "installation", "--timeout", "1", "--json")
			} else {
				out, err = runLinksFields(t, "--url", page.URL, "--timeout", "1", "--json")
			}
			if err != nil {
				t.Fatalf("third attempt should succeed under a per-attempt timeout: %v\n%s", err, out)
			}
			if elapsed := time.Since(started); elapsed >= 5*time.Second {
				t.Fatalf("command took %s; --timeout 1 did not bound the first attempt below the 30s default", elapsed)
			}
			if attempts.Load() != 3 {
				t.Errorf("attempts = %d, want one initial attempt and the default two retries", attempts.Load())
			}
		})
	}
}

// Defends the single size-cap owner: FETCH_MAX_BYTES reaches the shared ladder,
// whose wrapped ErrTooLarge survives both command boundaries with no content.
func TestExtractCommandsBodyOverFetchMaxBytesIsErrTooLarge(t *testing.T) {
	for _, command := range []string{"extract-relevant", "extract-links"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("FETCH_MAX_BYTES", "16")
			t.Setenv("FETCH_PROXY_URL", "")
			t.Setenv("FETCH_FLARESOLVERR_URL", "")
			page := remotePageServer(t, http.StatusOK, remoteTestPage)

			text, links, err := fetchRemoteForCommand(command, page.URL, 1)
			if !errors.Is(err, fetch.ErrTooLarge) {
				t.Fatalf("over-cap body returned text %q, links %+v, error %v; want ErrTooLarge", text, links, err)
			}
			if !strings.Contains(err.Error(), "16") {
				t.Errorf("size-cap error does not name FETCH_MAX_BYTES=16: %v", err)
			}
			if text != "" || len(links) != 0 {
				t.Errorf("over-cap body produced content: text %q, links %+v", text, links)
			}
		})
	}
}
