package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hasLine reports whether out carries want as one whole line, so a cost
// split across lines or buried in prose does not pass as the cost line.
func hasLine(out, want string) bool {
	for _, line := range strings.Split(out, "\n") {
		if line == want {
			return true
		}
	}
	return false
}

// TestPlainPrintsTheCostLine defends epic 16 T3: --plain stdout carries the
// run's cost, model_calls and bytes_sent on one line, so the text mode does
// not hide what TOON and --json report. Before this, a --plain run showed the
// passages with no cost at all. A run that never reached a model must still
// claim no cost, and a NONE answer must show the cost beside the empty-result
// message: the call was made and paid for even when nothing was kept.
func TestPlainPrintsTheCostLine(t *testing.T) {
	cases := []struct {
		name, answer, input string
		calls               int
		wantBody            string
		wantCode            int
	}{
		{"passage", "the passage", "a document", 1, "the passage", 0},
		{"none answer", "NONE", "a document", 1, noRelevantMessage, 0},
		{"empty input", "the passage", "", 0, "file is empty", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newSchemaModel(t, tc.answer)
			file := writeTemp(t, "page.txt", tc.input)
			code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "x", "--plain")
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.wantCode, out)
			}
			if tc.calls == 0 {
				if strings.Contains(out, "model_calls") || strings.Contains(out, "bytes_sent") {
					t.Errorf("a run that never reached a model claims a cost:\n%s", out)
				}
			} else {
				want := fmt.Sprintf("model_calls: %d, bytes_sent: %d", tc.calls, wantPromptBytes(t, m))
				if !hasLine(out, want) {
					t.Errorf("--plain stdout does not carry the cost line %q on one line:\n%s", want, out)
				}
			}
			if !strings.Contains(out, tc.wantBody) {
				t.Errorf("--plain stdout lost %q:\n%s", tc.wantBody, out)
			}
		})
	}
}

// TestOutputFileSummaryPrintsTheCostLine defends the -o half of epic 16 T3:
// the plain summary on stdout says what the run cost, and the file carries
// the same line, so neither destination hides the cost the structured ack
// reports.
func TestOutputFileSummaryPrintsTheCostLine(t *testing.T) {
	m := newSchemaModel(t, "the passage")
	file := writeTemp(t, "page.txt", "a document")
	dst := filepath.Join(t.TempDir(), "out.md")
	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "x", "--plain", "-o", dst)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	want := fmt.Sprintf("model_calls: 1, bytes_sent: %d", wantPromptBytes(t, m))
	if !hasLine(out, want) {
		t.Errorf("the -o summary does not carry the cost line %q:\n%s", want, out)
	}
	body, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !hasLine(string(body), want) {
		t.Errorf("the -o file does not carry the cost line %q:\n%s", want, body)
	}
	if !strings.Contains(string(body), "the passage") {
		t.Errorf("the -o file lost the passage:\n%s", body)
	}
	if !strings.Contains(out, "Extracted content written to") {
		t.Errorf("the summary does not say where the content went:\n%s", out)
	}
}

// TestPlainFailedRunStillShowsTheCost defends the error path of epic 16 T3:
// a failed model call was still sent and paid for, so the plain error output
// carries the cost line too, after the ERROR line that must keep leading.
func TestPlainFailedRunStillShowsTheCost(t *testing.T) {
	m := newSchemaModel(t, "")
	m.rejectAll = true
	file := writeTemp(t, "page.txt", "a document")
	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "x", "--plain")
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	if !strings.HasPrefix(out, "ERROR:") {
		t.Errorf("the error does not lead the plain output:\n%s", out)
	}
	want := fmt.Sprintf("model_calls: 1, bytes_sent: %d", wantPromptBytes(t, m))
	if !hasLine(out, want) {
		t.Errorf("a failed plain run hides the cost line %q:\n%s", want, out)
	}
}

// TestHelpNamesTheReduceCall defends the help half of epic 16 T3: --help
// names the one reduce call a multi-chunk input costs, so a caller can budget
// maxChunks+1 calls per file, and --concurrency says it bounds concurrent
// model calls (chunks of one file share it), not just directory processing.
func TestHelpNamesTheReduceCall(t *testing.T) {
	code, out, _ := runCLI(t, "extract-relevant", "--help")
	if code != 0 {
		t.Fatalf("--help exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "reduce") {
		t.Errorf("--help does not name the reduce call:\n%s", out)
	}
	cmd := newExtractRelevantCmd()
	if u := cmd.Flags().Lookup("max-chunks").Usage; !strings.Contains(u, "reduce") {
		t.Errorf("--max-chunks usage does not name the reduce call: %q", u)
	}
	if u := cmd.Flags().Lookup("concurrency").Usage; !strings.Contains(u, "concurrent model calls") {
		t.Errorf("--concurrency usage does not say it bounds concurrent model calls: %q", u)
	}
}
