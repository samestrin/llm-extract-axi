package commands

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func reportedUsage(prompt, completion int) map[string]any {
	return map[string]any{"prompt_tokens": prompt, "completion_tokens": completion}
}

func checkStructuredUsage(t *testing.T, out string, f jsShellForm, prompt, completion string) {
	t.Helper()
	doc := schemaDoc(t, out, f.asJSON)
	promptKey, completionKey := "prompt_tokens", "completion_tokens"
	if f.msgKey == "msg" {
		promptKey, completionKey = "pt", "ct"
		if _, ok := doc["prompt_tokens"]; ok {
			t.Errorf("--min carries prompt_tokens instead of pt:\n%s", out)
		}
		if _, ok := doc["completion_tokens"]; ok {
			t.Errorf("--min carries completion_tokens instead of ct:\n%s", out)
		}
	}
	if got := docNumber(doc, promptKey); got != prompt {
		t.Errorf("%s = %q, want %s:\n%s", promptKey, got, prompt, out)
	}
	if got := docNumber(doc, completionKey); got != completion {
		t.Errorf("%s = %q, want %s:\n%s", completionKey, got, completion, out)
	}
}

func checkNoUsage(t *testing.T, out string, asJSON bool) {
	t.Helper()
	doc := schemaDoc(t, out, asJSON)
	for _, key := range []string{"prompt_tokens", "completion_tokens", "pt", "ct"} {
		if value, ok := doc[key]; ok {
			t.Errorf("unreported or incomplete usage prints %s = %v:\n%s", key, value, out)
		}
	}
}

// Defends the complete-report contract: both model commands print the token
// counts the endpoint returned in every output form, with pt/ct under --min.
// A format that drops the counts hides model usage that the endpoint reported.
func TestModelCommandsReportUsageEveryOutputForm(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	for _, command := range []string{"extract-relevant", "extract-links"} {
		for _, f := range jsShellForms {
			t.Run(command+"/"+f.name, func(t *testing.T) {
				rec := newMapRecorder(t, func(user string) (string, int) {
					if command == "extract-links" {
						return rankingReply(user)
					}
					return "the passage", http.StatusOK
				})
				rec.usage = func(string) any { return reportedUsage(7, 11) }
				args := []string{command}
				if command == "extract-links" {
					args = append(args, "--url", smallLinksPage(t, 2), "--context", "c")
				} else {
					args = append(args, "--path", writeTemp(t, "page.txt", "a document"), "--context", "c")
				}
				args = append(args, f.args...)
				code, out, stderr := runCLI(t, args...)
				if code != 0 || stderr != "" {
					t.Fatalf("exit %d, stderr %q:\n%s", code, stderr, out)
				}
				if f.plain {
					if command == "extract-links" {
						want := fmt.Sprintf("Model: fake-model | Bytes sent: %d | Prompt tokens: 7 | Completion tokens: 11", rec.bytes.Load())
						if !hasLine(out, want) {
							t.Errorf("plain model line = %q, want %q:\n%s", out, want, out)
						}
					} else {
						want := fmt.Sprintf("model_calls: 1, bytes_sent: %d, prompt_tokens: 7, completion_tokens: 11", rec.bytes.Load())
						if !hasLine(out, want) {
							t.Errorf("plain cost line = %q, want %q:\n%s", out, want, out)
						}
					}
					return
				}
				checkStructuredUsage(t, out, f, "7", "11")
			})
		}
	}
}

// Defends per-run aggregation: concurrent replies are summed, rather than one
// reply's usage being mistaken for the whole directory run's usage.
func TestExtractRelevantSumsUsageAcrossReplies(t *testing.T) {
	var replies atomic.Int64
	rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })
	rec.usage = func(string) any {
		if replies.Add(1) == 1 {
			return reportedUsage(2, 3)
		}
		return reportedUsage(5, 7)
	}
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, out, _ := runCLI(t, "extract-relevant", "--path", dir, "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	checkStructuredUsage(t, out, jsShellForm{asJSON: true}, "7", "10")
	if got := docNumber(schemaDoc(t, out, true), "model_calls"); got != "2" {
		t.Errorf("model_calls = %s, want 2", got)
	}
}

// Defends the incomplete marker: when any reply omits usage, neither total may
// be printed. It also proves resetModelUse clears both totals and the marker:
// the complete run must not inherit the earlier run's incomplete state.
func TestUsageOmittedWhenAnyReplyLacksUsageAndResetBeforeNextRun(t *testing.T) {
	var replies atomic.Int64
	rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })
	rec.usage = func(string) any {
		if replies.Add(1) == 1 {
			return reportedUsage(2, 3)
		}
		return nil
	}
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, out, _ := runCLI(t, "extract-relevant", "--path", dir, "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("partial usage run exited %d:\n%s", code, out)
	}
	checkNoUsage(t, out, true)

	rec.usage = func(string) any { return reportedUsage(13, 17) }
	file := writeTemp(t, "page.txt", "a document")
	code, out, _ = runCLI(t, "extract-relevant", "--path", file, "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("complete usage run exited %d:\n%s", code, out)
	}
	checkStructuredUsage(t, out, jsShellForm{asJSON: true}, "13", "17")
}

// Defends the distinction between a request with no reply and a reply without
// usage: a retried 500 has no usage to contribute and must not poison the
// eventual reply's complete totals. This exercises the shared request path
// from both commands.
func TestRetriedRequestWithoutReplyDoesNotSuppressUsage(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	for _, command := range []string{"extract-relevant", "extract-links"} {
		t.Run(command, func(t *testing.T) {
			limit := rateLimitOnce()
			rec := newMapRecorder(t, func(user string) (string, int) {
				if _, status := limit(user); status != http.StatusOK {
					return "", status
				}
				if command == "extract-links" {
					return rankingReply(user)
				}
				return "the passage", http.StatusOK
			})
			rec.usage = func(string) any { return reportedUsage(19, 23) }
			args := []string{command, "--json"}
			if command == "extract-links" {
				args = append(args, "--url", smallLinksPage(t, 2), "--context", "c")
			} else {
				args = append(args, "--path", writeTemp(t, "page.txt", "a document"), "--context", "c")
			}
			code, out, _ := runCLI(t, args...)
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			if rec.calls.Load() != 2 {
				t.Fatalf("requests = %d, want a failure and one retry", rec.calls.Load())
			}
			checkStructuredUsage(t, out, jsShellForm{asJSON: true}, "19", "23")
		})
	}
}

// Defends the error guard at the shared request boundary: a call that exhausts
// its retries returns an error and no reply, so it must not mark another file's
// complete usage as incomplete. Inverting the guard turns this test red.
func TestExhaustedCallWithoutReplyDoesNotSuppressUsage(t *testing.T) {
	rec := newMapRecorder(t, func(user string) (string, int) {
		if strings.Contains(user, "File: bad.txt") {
			return "", http.StatusInternalServerError
		}
		return "good part", http.StatusOK
	})
	rec.usage = func(string) any { return reportedUsage(29, 31) }
	dir := t.TempDir()
	for _, name := range []string{"bad.txt", "good.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, out, _ := runCLI(t, "extract-relevant", "--path", dir, "--context", "c", "--json")
	if code != 1 {
		t.Fatalf("partial directory run exited %d, want 1:\n%s", code, out)
	}
	if rec.calls.Load() != 5 {
		t.Fatalf("requests = %d, want four failed attempts and one success", rec.calls.Load())
	}
	doc := schemaDoc(t, out, true)
	if got := docNumber(doc, "model_calls"); got != "5" {
		t.Errorf("model_calls = %s, want every request counted", got)
	}
	checkStructuredUsage(t, out, jsShellForm{asJSON: true}, "29", "31")
}

// Defends the reply/no-reply boundary for HTTP 200 answers the client cannot
// use. Invalid JSON and a response with no choices are still replies, so their
// missing or unusable usage makes the run incomplete instead of letting another
// file's totals pass as the whole run's usage.
func TestInvalidOKReplySuppressesUsageTotals(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"no choices with usage", `{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":2000}}`},
		{"no choices without usage", `{"choices":[]}`},
		{"malformed JSON", `<html>oops</html>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := newMapRecorder(t, func(string) (string, int) { return "good part", http.StatusOK })
			rec.usage = func(string) any { return reportedUsage(29, 31) }
			rec.rawBody = func(user string) []byte {
				if strings.Contains(user, "File: bad.txt") {
					return []byte(tc.body)
				}
				return nil
			}
			dir := t.TempDir()
			for _, name := range []string{"bad.txt", "good.txt"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			code, out, _ := runCLI(t, "extract-relevant", "--path", dir, "--context", "c", "--json")
			if code != 1 {
				t.Fatalf("partial directory run exited %d, want 1:\n%s", code, out)
			}
			if rec.calls.Load() != 2 {
				t.Fatalf("requests = %d, want one bad reply and one good reply", rec.calls.Load())
			}
			checkNoUsage(t, out, true)
		})
	}
}

// Defends the zero-reporting cases: an unreported ranking reply suppresses both
// fields, and commands that never call a model print no invented zero totals.
func TestUsageAbsentForUnreportedReplyAndNoModelRun(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	newMapRecorder(t, rankingReply)
	code, out, _ := runCLI(t, "extract-links", "--url", smallLinksPage(t, 2), "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("unreported reply exited %d:\n%s", code, out)
	}
	checkNoUsage(t, out, true)

	code, out, _ = runCLI(t, "extract-relevant", "--path", writeTemp(t, "empty.txt", ""), "--context", "c", "--json")
	if code != 1 {
		t.Fatalf("empty-file refusal exited %d, want 1:\n%s", code, out)
	}
	checkNoUsage(t, out, true)
	if strings.Contains(out, "prompt_tokens") || strings.Contains(out, "completion_tokens") {
		t.Errorf("no-model output names token counts:\n%s", out)
	}
}

// Defends explicit measured zeros: omitempty must not erase a reply that
// reported both counts as zero.
func TestMeasuredZeroUsageIsReported(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return "NONE", http.StatusOK })
	rec.usage = func(string) any { return reportedUsage(0, 0) }
	code, out, _ := runCLI(t, "extract-relevant", "--path", writeTemp(t, "page.txt", "a document"), "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	checkStructuredUsage(t, out, jsShellForm{asJSON: true}, "0", "0")
}
