package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	goaxi "github.com/samestrin/go-axi"
)

// blockedEverywhere starts one fake that answers 403 to every request, and
// points the proxy and FlareSolverr tiers at it, so a read fails on every tier
// of the ladder. It returns the URL to read.
func blockedEverywhere(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("blocked"))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("FETCH_MAX_RETRIES", "0")
	t.Setenv("FETCH_PROXY_URL", srv.URL)
	t.Setenv("FETCH_FLARESOLVERR_URL", srv.URL)
	return srv.URL + "/page"
}

// Defends one wording for one failure (Epic 32 T1): extract-relevant wrapped a
// failed URL read in a "failed to fetch" prefix while extract-links gave the
// ladder's error bare, so the same blocked page read differently depending on
// which command a caller ran.
func TestFailedURLReadWordedTheSameByBothCommands(t *testing.T) {
	newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })
	target := blockedEverywhere(t)

	read := func(args ...string) (string, []string) {
		t.Helper()
		code, out, _ := runCLI(t, append(args, "--axi")...)
		if code != 1 {
			t.Fatalf("%s: exit %d, want 1:\n%s", args[0], code, out)
		}
		v, err := goaxi.Decode(strings.NewReader(out))
		if err != nil {
			t.Fatalf("%s: not TOON: %v\n%s", args[0], err, out)
		}
		doc, _ := v.(map[string]any)
		msg, _ := doc["error"].(string)
		if msg == "" {
			t.Fatalf("%s: no error text:\n%s", args[0], out)
		}
		help := strs(t, doc, "help")
		if len(help) == 0 || help[0] == "" {
			t.Errorf("%s: help[] has no first step:\n%s", args[0], out)
		}
		return msg, help
	}
	relevant, _ := read("extract-relevant", "--path", target, "--context", "c")
	links, _ := read("extract-links", "--url", target)
	if relevant != links {
		t.Errorf("the same failure reads differently:\nextract-relevant: %q\nextract-links:    %q", relevant, links)
	}
}

// Defends the --json and --min error payloads of both URL commands keeping
// their keys after the wording change: a caller parsing them must still find
// the error and the URL it was about.
func TestFailedURLReadPayloadsKeepTheirKeys(t *testing.T) {
	newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })
	target := blockedEverywhere(t)

	cases := []struct {
		args []string
		keys []string
	}{
		{[]string{"extract-relevant", "--path", target, "--context", "c", "--json"}, []string{"url", "context", "error", "processing_time_s"}},
		{[]string{"extract-relevant", "--path", target, "--context", "c", "--json", "--min"}, []string{"u", "ctx", "e", "pf", "tf", "pts"}},
		{[]string{"extract-links", "--url", target, "--json"}, []string{"url", "error"}},
		{[]string{"extract-links", "--url", target, "--json", "--min"}, []string{"u", "e"}},
	}
	for _, tc := range cases {
		code, out, _ := runCLI(t, tc.args...)
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("%v: exit %d, not JSON: %v\n%s", tc.args, code, err, out)
		}
		if code != 1 {
			t.Errorf("%v: exit %d, want 1", tc.args, code)
		}
		for _, k := range tc.keys {
			if _, ok := doc[k]; !ok {
				t.Errorf("%v: payload lost key %q:\n%s", tc.args, k, out)
			}
		}
		if len(doc) != len(tc.keys) {
			t.Errorf("%v: payload has %d keys, want %v:\n%s", tc.args, len(doc), tc.keys, out)
		}
	}
}
