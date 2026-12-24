package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	goaxi "github.com/samestrin/go-axi"
)

const replyCutExplanation = "the model's reply ended at the model's output limit; the answer may be incomplete"
const schemaReplyCutExplanation = "the model's reply ended at the model's output limit; the cut is the likely cause"

func replyCutHelpCount(t *testing.T, out string) int {
	t.Helper()
	doc, err := goaxi.Decode(strings.NewReader(out))
	if err != nil {
		t.Fatalf("not TOON: %v\n%s", err, out)
	}
	help, _ := doc.(map[string]any)["help"].([]any)
	var count int
	for _, step := range help {
		if strings.Contains(fmt.Sprint(step), "Narrow --context and run again") {
			count++
		}
	}
	return count
}

// Defends a successful reply cut at the model's output limit: file and URL runs
// keep the answer but call it partial, and --axi gives one narrower-context step.
func TestExtractRelevantReplyLengthOneChunkReportsPartial(t *testing.T) {
	for _, kind := range []string{"file", "URL"} {
		t.Run(kind, func(t *testing.T) {
			rec := newMapRecorder(t, func(string) (string, int) { return "cut answer", http.StatusOK })
			rec.finishReason = func(string) string { return "length" }
			target := filepath.Join(t.TempDir(), "doc.md")
			if kind == "file" {
				writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": "small body\n"})
			} else {
				page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/plain")
					_, _ = w.Write([]byte("small body\n"))
				}))
				t.Cleanup(page.Close)
				target = page.URL
			}

			code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "c", "--json")
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			got := decodeExtractResult(t, out)
			if got.Truncated != replyCutExplanation {
				t.Errorf("truncated = %q, want %q", got.Truncated, replyCutExplanation)
			}
			if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != "cut answer" {
				t.Errorf("the cut answer was not kept: %v", got.ExtractedParts)
			}

			withAXI(t)
			code, out, _ = runCLI(t, "extract-relevant", "--path", target, "--context", "c")
			if code != 0 || replyCutHelpCount(t, out) != 1 {
				t.Errorf("exit %d, output-limit help count %d, want exit 0 and one step:\n%s", code, replyCutHelpCount(t, out), out)
			}
		})
	}
}

// Defends a chunked run with more than one cut reply: the note groups their
// numbers in document order, the merge still runs, and help[] adds only one step.
func TestExtractRelevantReplyLengthNamesCutChunks(t *testing.T) {
	doc := paragraphDoc(600)
	chunks := chunksFor(t, doc, "c")
	if len(chunks) != 3 {
		t.Fatalf("the document makes %d chunks, want 3", len(chunks))
	}
	cut := map[string]bool{firstParagraph(chunks[1]): true, firstParagraph(chunks[2]): true}
	rec := newMapRecorder(t, func(user string) (string, int) {
		if isReducePrompt(user) {
			return "MERGED", http.StatusOK
		}
		return "part " + firstParagraph(chunkBody(user)), http.StatusOK
	})
	rec.finishReason = func(user string) string {
		if !isReducePrompt(user) && cut[firstParagraph(chunkBody(user))] {
			return "length"
		}
		return "stop"
	}
	target := filepath.Join(t.TempDir(), "doc.md")
	writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": doc})

	code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := decodeExtractResult(t, out)
	want := "chunks 2, 3 of 3: " + replyCutExplanation
	if got.Truncated != want {
		t.Errorf("truncated = %q, want %q", got.Truncated, want)
	}
	if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != "MERGED" {
		t.Errorf("the cut map answers did not go through the merge: %v", got.ExtractedParts)
	}

	withAXI(t)
	_, out, _ = runCLI(t, "extract-relevant", "--path", target, "--context", "c")
	if n := replyCutHelpCount(t, out); n != 1 {
		t.Errorf("two cut replies produced %d help steps, want one:\n%s", n, out)
	}
}

// Defends a cut reduce reply: only the merge is named, its cut answer is kept,
// and the successful map replies do not add chunk notes.
func TestExtractRelevantReplyLengthNamesMerge(t *testing.T) {
	doc := paragraphDoc(400)
	chunks := chunksFor(t, doc, "c")
	if len(chunks) != 2 {
		t.Fatalf("the document makes %d chunks, want 2", len(chunks))
	}
	rec := newMapRecorder(t, func(user string) (string, int) {
		if isReducePrompt(user) {
			return "CUT MERGE", http.StatusOK
		}
		return "a part", http.StatusOK
	})
	rec.finishReason = func(user string) string {
		if isReducePrompt(user) {
			return "length"
		}
		return "stop"
	}
	target := filepath.Join(t.TempDir(), "doc.md")
	writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": doc})

	code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := decodeExtractResult(t, out)
	want := "the merge: " + replyCutExplanation
	if got.Truncated != want {
		t.Errorf("truncated = %q, want %q", got.Truncated, want)
	}
	if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != "CUT MERGE" {
		t.Errorf("the cut merge answer was not kept: %v", got.ExtractedParts)
	}
}

// Defends per-file attribution in a directory run: a cut reply names its file,
// while a neighbouring file whose reply ended normally gets no note.
func TestExtractRelevantReplyLengthNamesDirectoryFile(t *testing.T) {
	rec := newMapRecorder(t, func(user string) (string, int) {
		if strings.Contains(user, "File: a.md") {
			return "cut a", http.StatusOK
		}
		return "whole b", http.StatusOK
	})
	rec.finishReason = func(user string) string {
		if strings.Contains(user, "File: a.md") {
			return "length"
		}
		return "stop"
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.md": "body a\n", "b.md": "body b\n"})

	code, out, _ := runCLI(t, "extract-relevant", "--path", dir, "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := decodeExtractResult(t, out)
	want := "a.md: " + replyCutExplanation
	if got.Truncated != want {
		t.Errorf("truncated = %q, want %q", got.Truncated, want)
	}
	if strings.Contains(got.Truncated, "b.md") {
		t.Errorf("the note names a file whose reply ended with stop: %q", got.Truncated)
	}
	if len(got.ExtractedParts) != 2 || !strings.Contains(got.ExtractedParts[0], "cut a") {
		t.Errorf("the directory run did not keep both answers: %v", got.ExtractedParts)
	}
}

// Defends normal completion and an endpoint that omits a useful reason: neither
// adds a partial note or the output-limit help step, and both keep exit 0.
func TestExtractRelevantReplyStopOrEmptyHasNoPartialNote(t *testing.T) {
	for _, reason := range []string{"stop", ""} {
		t.Run(fmt.Sprintf("reason %q", reason), func(t *testing.T) {
			rec := newMapRecorder(t, func(string) (string, int) { return "whole answer", http.StatusOK })
			rec.finishReason = func(string) string { return reason }
			target := filepath.Join(t.TempDir(), "doc.md")
			writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": "small body\n"})

			code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "c", "--json")
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			got := decodeExtractResult(t, out)
			if got.Truncated != "" || len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != "whole answer" {
				t.Errorf("reason %q changed the result: truncated %q, parts %v", reason, got.Truncated, got.ExtractedParts)
			}

			withAXI(t)
			_, out, _ = runCLI(t, "extract-relevant", "--path", target, "--context", "c")
			if n := replyCutHelpCount(t, out); n != 0 {
				t.Errorf("reason %q produced %d output-limit help steps:\n%s", reason, n, out)
			}
		})
	}
}

// Defends the existing input-limit report beside the new output-limit report:
// the --max-chunks sentence and its help step stay intact, with one step each.
func TestExtractRelevantReplyLengthPreservesMaxChunksReporting(t *testing.T) {
	doc := paragraphDoc(1500)
	total := len(chunksFor(t, doc, "c"))
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(doc))
	}))
	t.Cleanup(page.Close)
	rec := newMapRecorder(t, func(string) (string, int) { return "a part", http.StatusOK })
	rec.finishReason = func(user string) string {
		if isReducePrompt(user) {
			return "stop"
		}
		return "length"
	}

	code, out, _ := runCLI(t, "extract-relevant", "--path", page.URL, "--context", "c", "--max-chunks", "2", "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := decodeExtractResult(t, out)
	inputNote := fmt.Sprintf("read 2 of %d chunks; the content past --max-chunks 2 was not read (raise --max-chunks to read more)", total)
	if !strings.HasPrefix(got.Truncated, inputNote+"; ") {
		t.Errorf("the existing --max-chunks note changed: %q", got.Truncated)
	}
	if !strings.Contains(got.Truncated, replyCutExplanation) {
		t.Errorf("the output-limit note is missing beside the input-limit note: %q", got.Truncated)
	}

	withAXI(t)
	_, out, _ = runCLI(t, "extract-relevant", "--path", page.URL, "--context", "c", "--max-chunks", "2")
	docOut, err := goaxi.Decode(strings.NewReader(out))
	if err != nil {
		t.Fatalf("not TOON: %v\n%s", err, out)
	}
	help, _ := docOut.(map[string]any)["help"].([]any)
	wantInputHelp := "Read more of the input: llm-extract extract-relevant --path <url> --context '<topic>' --max-chunks 4"
	var inputHelp int
	for _, step := range help {
		if fmt.Sprint(step) == wantInputHelp {
			inputHelp++
		}
	}
	if inputHelp != 1 || replyCutHelpCount(t, out) != 1 {
		t.Errorf("help = %v, want the existing input step and one output-limit step", help)
	}
}

// Defends the bounded local-file note: when the read cap proves more input
// exists, both the input and output-limit notes say the chunk total is a floor.
func TestExtractRelevantReplyLengthBoundedFileReportsAtLeastTotal(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return "cut answer", http.StatusOK })
	rec.finishReason = func(string) string { return "length" }
	doc := strings.Repeat("x", maxRelevantPromptBytes+1)
	total := len(chunksFor(t, doc, "c"))
	target := filepath.Join(t.TempDir(), "doc.md")
	writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": doc})

	code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "c", "--max-chunks", "1", "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := decodeExtractResult(t, out)
	inputNote := "read 1 of at least " + fmt.Sprint(total) + " chunks; the content past --max-chunks 1 was not read (raise --max-chunks to read more)"
	outputNote := "chunk 1 of at least " + fmt.Sprint(total) + ": " + replyCutExplanation
	want := inputNote + "; " + outputNote
	if got.Truncated != want {
		t.Errorf("truncated = %q, want %q", got.Truncated, want)
	}
	if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != "cut answer" {
		t.Errorf("the cut answer was not kept: %v", got.ExtractedParts)
	}
}

// Defends a cut schema reply that is invalid again on the retry: the failure
// names the output-limit cut as the likely cause, after exactly two calls.
func TestSchemaReplyLengthInvalidTwiceExplainsCut(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return `{"price":`, http.StatusOK })
	rec.finishReason = func(string) string { return "length" }
	target := filepath.Join(t.TempDir(), "doc.md")
	writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": "small body\n"})

	code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "price", "--schema", priceSchema, "--json")
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	got := schemaRunResult(t, out)
	if !strings.Contains(got.Error, "after one retry") || !strings.Contains(got.Error, schemaReplyCutExplanation) {
		t.Errorf("error = %q, want the one-retry failure and %q", got.Error, schemaReplyCutExplanation)
	}
	if rec.calls.Load() != 2 {
		t.Errorf("model requests = %d, want the original and one retry", rec.calls.Load())
	}
}

// Defends a valid schema reply cut at the output limit: its data is kept and
// the result carries the same partial note as an unstructured cut reply.
func TestSchemaReplyLengthValidReportsPartial(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return `{"price":3}`, http.StatusOK })
	rec.finishReason = func(string) string { return "length" }
	target := filepath.Join(t.TempDir(), "doc.md")
	writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": "small body\n"})

	code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "price", "--schema", priceSchema, "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := schemaRunResult(t, out)
	if got.Truncated != replyCutExplanation {
		t.Errorf("truncated = %q, want %q", got.Truncated, replyCutExplanation)
	}
	if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != `{"price":3}` {
		t.Errorf("extracted_parts = %q, want the valid cut answer", got.ExtractedParts)
	}
}

// Defends that the note follows the answer kept: a first cut reply is replaced
// by a valid retry that ended with stop, so the first reply adds no cut note.
func TestSchemaRetryStopDoesNotKeepFirstReplyCut(t *testing.T) {
	rec := newMapRecorder(t, func(user string) (string, int) {
		if strings.Contains(user, relevantSchemaRetryLead) {
			return `{"price":3}`, http.StatusOK
		}
		return `{"price":`, http.StatusOK
	})
	rec.finishReason = func(user string) string {
		if strings.Contains(user, relevantSchemaRetryLead) {
			return "stop"
		}
		return "length"
	}
	target := filepath.Join(t.TempDir(), "doc.md")
	writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": "small body\n"})

	code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "price", "--schema", priceSchema, "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := schemaRunResult(t, out)
	if got.Truncated != "" {
		t.Errorf("truncated = %q, want no note from the replaced cut reply", got.Truncated)
	}
}

// Defends an invalid retry that ended normally: its validation failure gets no
// output-limit explanation, because the model was not cut off.
func TestSchemaReplyStopInvalidTwiceHasNoCutExplanation(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return `{"price":`, http.StatusOK })
	rec.finishReason = func(string) string { return "stop" }
	target := filepath.Join(t.TempDir(), "doc.md")
	writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": "small body\n"})

	code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "price", "--schema", priceSchema, "--json")
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	got := schemaRunResult(t, out)
	if strings.Contains(got.Error, schemaReplyCutExplanation) || got.Truncated != "" {
		t.Errorf("error = %q, truncated = %q; want no cut wording for stop", got.Error, got.Truncated)
	}
}

// Defends per-chunk schema replies: validated cut chunks keep their data and
// each cut is named after the code merge, just as in an unstructured map pass.
func TestSchemaChunkedReplyLengthReportsPartial(t *testing.T) {
	doc := paragraphDoc(400)
	chunks := chunksFor(t, doc, "price")
	if len(chunks) != 2 {
		t.Fatalf("the document makes %d chunks, want 2", len(chunks))
	}
	rec := newMapRecorder(t, func(string) (string, int) { return `{"price":3}`, http.StatusOK })
	rec.finishReason = func(string) string { return "length" }
	target := filepath.Join(t.TempDir(), "doc.md")
	writeFiles(t, filepath.Dir(target), map[string]string{"doc.md": doc})

	code, out, _ := runCLI(t, "extract-relevant", "--path", target, "--context", "price", "--schema", priceSchema, "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := schemaRunResult(t, out)
	want := "chunks 1, 2 of 2: " + replyCutExplanation
	if got.Truncated != want {
		t.Errorf("truncated = %q, want %q", got.Truncated, want)
	}
	if len(got.ExtractedParts) != 1 || got.ExtractedParts[0] != `{"price":3}` {
		t.Errorf("extracted_parts = %q, want the merged cut answers", got.ExtractedParts)
	}
}
