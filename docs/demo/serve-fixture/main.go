// Command serve-fixture serves the demo page on the loopback interface, so the
// recording in docs/demo/llm-extract.tape needs no outside host.
//
// The tape starts it in a hidden step and kills it in another:
//
//	go build -o build/serve-fixture ./docs/demo/serve-fixture
//	build/serve-fixture &
//
// Usage, from the repository root:
//
//	go run ./docs/demo/serve-fixture [-addr 127.0.0.1:8765] [-page benchmarks/fixtures/docs-page.html]
//
// It serves exactly one path, /docs-page.html, and 404s everything else: a typo
// in the tape must fail the run, not quietly return a page that makes the demo
// look right.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

// demoPath is the only path served. The tape's commands name it.
const demoPath = "/docs-page.html"

// defaultPage is the fixture the demo shows, relative to the repository root.
// The token benchmark (benchmarks/README.md) measures the same page.
var defaultPage = filepath.Join("benchmarks", "fixtures", "docs-page.html")

// listen opens serve's listener. A test swaps it for one whose Accept fails.
var listen = net.Listen

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(os.Args[1:], os.Stdout, ctx.Done()); err != nil {
		log.Fatalf("serve-fixture: %v", err)
	}
}

// run parses the command line and serves until stop is closed, printing the
// URL to out once the listener is up.
func run(args []string, out io.Writer, stop <-chan struct{}) error {
	flags := flag.NewFlagSet("serve-fixture", flag.ContinueOnError)
	flags.SetOutput(out)
	addr := flags.String("addr", "127.0.0.1:8765", "loopback address to listen on")
	page := flags.String("page", defaultPage, "page to serve at "+demoPath)
	if err := flags.Parse(args); err != nil {
		return err
	}
	return serve(*addr, *page, stop, func(a net.Addr) {
		_, _ = fmt.Fprintf(out, "serving %s on http://%s%s\n", *page, a, demoPath)
	})
}

// serve reads page, listens on addr and serves the page at demoPath until stop
// is closed, then returns nil. ready is called with the bound address once the
// listener is up, so a caller that asked for port 0 learns the port. A missing
// page or an address that cannot be bound is an error and ready is never called.
func serve(addr, page string, stop <-chan struct{}, ready func(net.Addr)) error {
	body, err := os.ReadFile(page)
	if err != nil {
		return err
	}
	listener, err := listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: handler(body), ReadHeaderTimeout: 10 * time.Second}
	ready(listener.Addr())

	exited := make(chan struct{})
	defer close(exited)
	go func() {
		select {
		case <-stop:
			_ = srv.Close()
		case <-exited:
		}
	}()
	if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// handler serves page at demoPath and nothing else.
func handler(page []byte) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(demoPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	return mux
}
