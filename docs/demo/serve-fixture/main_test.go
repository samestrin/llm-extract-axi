package main

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Defends the demo's hidden setup: the tape names one URL, so a wrong path must
// 404 instead of returning the page. Without this a typo in the tape records a
// successful-looking demo of a page the tool never asked for.
func TestHandlerServesOnlyTheDemoPage(t *testing.T) {
	body := []byte("<html>fixture</html>")
	srv := httptest.NewServer(handler(body))
	defer srv.Close()

	res, err := http.Get(srv.URL + demoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Errorf("GET %s = %d, want 200", demoPath, res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/html; charset=utf-8", ct)
	}

	for _, path := range []string{"/", "/docs-page.html.bak", "/../benchmarks/fixtures/docs-page.html"} {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, res.StatusCode)
		}
	}
}

// Defends the tape against a fixture that moved: the default page is the one
// the demo and the token benchmark both show, so a rename must fail here
// rather than in the operator's recording.
func TestDefaultPageIsTheCommittedFixture(t *testing.T) {
	// The package directory is docs/demo/serve-fixture, three levels below the root.
	path := filepath.Join("..", "..", "..", defaultPage)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("default page %s is missing (%v); the tape would fail to start its server", path, err)
	}
	if info.Size() == 0 {
		t.Errorf("default page %s is empty", path)
	}
}

// Defends what main runs: the tape's hidden step starts this server and its
// commands fetch the page, so serve must listen where it is told, serve the
// file it was given at demoPath, and return cleanly when it is stopped.
func TestServeServesThePageUntilStopped(t *testing.T) {
	page := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(page, []byte("<html>served</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	ready := make(chan net.Addr, 1)
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- serve("127.0.0.1:0", page, stop, func(a net.Addr) { ready <- a }) }()

	var addr net.Addr
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("serve returned before it was ready: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("serve never reported its address")
	}

	res, err := http.Get("http://" + addr.String() + demoPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || string(got) != "<html>served</html>" {
		t.Errorf("GET %s = %d %q, want 200 with the page", demoPath, res.StatusCode, got)
	}

	close(stop)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve after stop = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after the stop signal")
	}
	if _, err := http.Get("http://" + addr.String() + demoPath); err == nil {
		t.Error("server still answering after the stop signal")
	}
}

// Defends the tape against a missing fixture: a page that is not there must
// fail the start, not serve an empty demo page, and must not leave a listener.
func TestServeFailsOnAMissingPage(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.html")
	err := serve("127.0.0.1:0", missing, make(chan struct{}), func(net.Addr) {
		t.Error("serve reported ready for a missing page")
	})
	if err == nil || !strings.Contains(err.Error(), "nope.html") {
		t.Errorf("serve(missing page) = %v, want an error naming the page", err)
	}
}

// Defends the start against an address it cannot bind: the error must come
// back to main rather than serve reporting ready.
func TestServeFailsOnABadAddress(t *testing.T) {
	page := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(page, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := serve("127.0.0.1:-1", page, make(chan struct{}), func(net.Addr) {
		t.Error("serve reported ready on a bad address")
	})
	if err == nil {
		t.Error("serve(bad address) = nil, want an error")
	}
}

// Defends the command line the tape uses: -addr and -page reach serve, so a
// page the operator names is the one served and its URL is printed.
func TestRunServesTheFlaggedPage(t *testing.T) {
	page := filepath.Join(t.TempDir(), "flagged.html")
	if err := os.WriteFile(page, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	close(stop)
	var out strings.Builder
	if err := run([]string{"-addr", "127.0.0.1:0", "-page", page}, &out, stop); err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
	if !strings.Contains(out.String(), "serving "+page+" on http://127.0.0.1:") || !strings.Contains(out.String(), demoPath) {
		t.Errorf("run printed %q, want the page and its URL", out.String())
	}
}

// Defends against a mistyped flag in the tape starting a server anyway.
func TestRunRejectsAnUnknownFlag(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"-port", "1"}, &out, make(chan struct{})); err == nil {
		t.Error("run(-port) = nil, want an error")
	}
}

// failingListener is a listener whose Accept always fails with a non-temporary
// error, so http.Server.Serve returns that error instead of ErrServerClosed.
type failingListener struct{ err error }

func (l failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (failingListener) Close() error                { return nil }
func (failingListener) Addr() net.Addr              { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// Defends the tape against a server that dies while it looks alive: once the
// listener breaks, serve must return the error so main exits non-zero, rather
// than returning nil as if it had been stopped on purpose.
func TestServeReturnsAnAcceptError(t *testing.T) {
	page := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(page, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	acceptErr := errors.New("accept: listener broken")
	orig := listen
	t.Cleanup(func() { listen = orig })
	listen = func(string, string) (net.Listener, error) { return failingListener{err: acceptErr}, nil }

	done := make(chan error, 1)
	go func() { done <- serve("127.0.0.1:0", page, make(chan struct{}), func(net.Addr) {}) }()
	select {
	case err := <-done:
		if !errors.Is(err, acceptErr) {
			t.Errorf("serve with a failing listener = %v, want %v", err, acceptErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after Accept failed")
	}
}
