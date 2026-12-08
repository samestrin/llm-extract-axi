package fetch

import (
	"strings"
	"testing"
)

// These tests defend one rule: a proxy URL that carries credentials is never
// printed — not in an error, not in a log line, not in any output. The
// credential itself is the leak; the host and port may stay visible so an
// error can still name which proxy failed.

// Defends the direct port of llm-tools' guard: a malformed proxy URL must
// never leak its embedded credentials through the surfaced error
// (url.Parse echoes the raw URL, which carries user:pass).
func TestProxyErrorDoesNotLeakCredentials(t *testing.T) {
	const secret = "s3cr3t-p4ss"
	// A control character in the password makes url.Parse fail, exercising the
	// error path that previously wrapped the raw (credential-bearing) URL.
	badProxy := "http://user:" + secret + "\x7f@proxy.example.com:80"

	cfg := ladderConfig()
	cfg.ProxyURL = badProxy
	res := New(cfg).Fetch("https://target/", ViaProxy)

	if res.Err == nil {
		t.Fatal("expected an error for a malformed proxy URL")
	}
	msg := res.Err.Error()
	if strings.Contains(msg, secret) {
		t.Errorf("error leaked proxy credentials: %q", msg)
	}
	if strings.Contains(msg, "user:") || strings.Contains(msg, "proxy.example.com") {
		t.Errorf("error leaked proxy URL contents: %q", msg)
	}
}

// Defends the generic redactor: any URL with user:pass inside a message has
// its password masked, keeping the username, host and port. It works on the
// string, because the URLs that leak into errors can be exactly the ones
// url.Parse rejects.
func TestRedactCredsMasksPasswords(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			"a Go client error quoting the endpoint",
			`Post "http://user:secretpw@localhost:8191/v1": dial tcp: connection refused`,
			`Post "http://user:***@localhost:8191/v1": dial tcp: connection refused`,
		},
		{
			"an unparseable URL with a control character",
			"fetch failed: Get \"http://user:top\x7fsecret@proxy:80/\"",
			`fetch failed: Get "http://user:***@proxy:80/"`,
		},
		{
			"a URL with no path",
			`Get "http://u:p@host:1": boom`,
			`Get "http://u:***@host:1": boom`,
		},
		{
			"a bare username is masked whole",
			`Get "http://token@host:1": boom`,
			`Get "http://***@host:1": boom`,
		},
		{
			"a message with no credentials is untouched",
			`Get "http://host:1/x": dial tcp: connection refused`,
			`Get "http://host:1/x": dial tcp: connection refused`,
		},
		{
			"two URLs in one message are both masked",
			`Get "http://a:b@h1:1/" and "http://c:d@h2:2/"`,
			`Get "http://a:***@h1:1/" and "http://c:***@h2:2/"`,
		},
	}
	for _, c := range cases {
		if got := redactCreds(c.in); got != c.want {
			t.Errorf("%s: redactCreds(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// Defends redactCreds against the empty string and a URL with no authority
// delimiters: nothing to mask, nothing to break.
func TestRedactCredsEdgeCases(t *testing.T) {
	for _, in := range []string{"", "plain text", "http://host:80", "see https://example.com docs"} {
		if got := redactCreds(in); got != in {
			t.Errorf("redactCreds(%q) = %q, want unchanged", in, got)
		}
	}
}

// Defends redactErr: it keeps the sentinel for errors.Is while printing a
// credential-free message, so challenge and cap checks still work on a
// redacted error.
func TestRedactErrKeepsSentinels(t *testing.T) {
	f := New(ladderConfig())
	inner := errChallengeWithURL(`Post "http://user:secretpw@flare:8191/v1": boom`)
	got := f.redactErr(inner)
	if got.Error() == inner.Error() {
		t.Fatalf("message was not redacted: %q", got.Error())
	}
	if strings.Contains(got.Error(), "secretpw") {
		t.Errorf("redacted message still carries the password: %q", got.Error())
	}
	if !errorIsChallenge(got) {
		t.Error("the redacted error no longer unwraps to ErrChallenge")
	}
}

// errChallengeWithURL builds an error whose message carries a
// credential-bearing URL, as a wrapped client error would.
func errChallengeWithURL(msg string) error {
	return &wrappedErr{msg: msg, sent: ErrChallenge}
}

type wrappedErr struct {
	msg  string
	sent error
}

func (e *wrappedErr) Error() string { return e.msg }
func (e *wrappedErr) Unwrap() error { return e.sent }

func errorIsChallenge(err error) bool {
	for err != nil {
		if err == ErrChallenge {
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// Defends the end-to-end rule at the package level: a FlareSolverr endpoint
// with credentials that cannot be reached produces an error that names the
// failure without the password.
func TestFlareSolverrUnreachableErrorRedactsCredentials(t *testing.T) {
	cfg := ladderConfig()
	cfg.FlareSolverrURL = "http://user:secretpw@127.0.0.1:1"
	res := New(cfg).Fetch("https://target/", ViaFlareSolverr)

	if res.Err == nil {
		t.Fatal("expected an unreachable error")
	}
	if strings.Contains(res.Err.Error(), "secretpw") {
		t.Errorf("error leaked the FlareSolverr endpoint password: %q", res.Err.Error())
	}
	if !strings.Contains(res.Err.Error(), "flaresolverr unreachable") {
		t.Errorf("error does not name the failure: %q", res.Err.Error())
	}
}
