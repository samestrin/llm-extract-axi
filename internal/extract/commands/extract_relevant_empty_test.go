package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Defends against an empty local file looking like a model that found no
// match: both zero bytes and whitespace alone are errors naming the file, in
// JSON and plain output, with no skipped count and no request to the model.
func TestExtractRelevantNamedEmptyFileIsError(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return "kept", http.StatusOK })
	for _, tc := range []struct {
		name, body string
	}{
		{"zero bytes", ""},
		{"whitespace", " \n\t\r\n"},
	} {
		for _, format := range []string{"--json", "--plain"} {
			t.Run(tc.name+" "+format, func(t *testing.T) {
				file := writeTemp(t, "empty.txt", tc.body)
				code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "c", format)
				wantError := fmt.Sprintf("cannot read --path %s: file is empty", file)
				if code != 1 {
					t.Errorf("exit = %d, want 1:\n%s", code, out)
				}
				if !strings.Contains(out, wantError) || strings.Contains(out, noRelevantMessage) {
					t.Errorf("output does not name the empty-file error, or claims no match:\n%s", out)
				}
				if format == "--plain" {
					if strings.TrimSpace(out) != "ERROR: "+wantError || strings.Contains(out, "SKIPPED:") {
						t.Errorf("plain output = %q, want only the empty-file error", out)
					}
				} else {
					var doc map[string]any
					if err := json.Unmarshal([]byte(out), &doc); err != nil {
						t.Fatalf("stdout is not JSON: %v\n%s", err, out)
					}
					if doc["error"] != wantError {
						t.Errorf("error = %v, want %q", doc["error"], wantError)
					}
					if _, ok := doc["skipped"]; ok {
						t.Errorf("a named file carries directory skip counts:\n%s", out)
					}
				}
			})
		}
	}
	if n := rec.calls.Load(); n != 0 {
		t.Errorf("model requests = %d, want 0", n)
	}
}

// Defends directory accounting for empty files: they are counted as skipped
// empty and never sent, while a non-empty neighbour still reaches the model.
func TestExtractRelevantDirectorySkipsEmptyFiles(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return "kept", http.StatusOK })
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"empty.txt": "",
		"space.md":  " \n\t",
		"keep.txt":  "a document",
	})
	code, out, _ := runCLI(t, "extract-relevant", "--path", dir, "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := decodeExtractResult(t, out)
	if got.Skipped["empty"] != 2 {
		t.Errorf("skipped = %v, want empty: 2", got.Skipped)
	}
	if got.TotalFiles != 1 || got.ProcessedFiles != 1 || len(got.ExtractedParts) != 1 {
		t.Errorf("only the non-empty file should be processed: %+v", got)
	}
	if n := rec.calls.Load(); n != 1 {
		t.Errorf("model requests = %d, want 1 for keep.txt only", n)
	}
}

// Defends an all-empty directory against a success-shaped no-match result:
// the existing no-suitable-files error stays, total stays absent, skipped
// counts both files, and help says every file was empty instead of suggesting
// a broader context. No model request is made.
func TestExtractRelevantAllEmptyDirectoryIsError(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return "kept", http.StatusOK })
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"empty.txt": "", "space.md": " \n\t"})
	code, out, _ := runCLI(t, "extract-relevant", "--path", dir, "--context", "c")
	if code != 1 {
		t.Errorf("exit = %d, want 1:\n%s", code, out)
	}
	doc := schemaDoc(t, out, false)
	if doc["error"] != "no suitable files found in directory" {
		t.Errorf("error = %v, want the existing directory error", doc["error"])
	}
	if _, ok := doc["total"]; ok {
		t.Errorf("a failed directory run carries total:\n%s", out)
	}
	skipped, _ := doc["skipped"].(map[string]any)
	if fmt.Sprint(skipped["empty"]) != "2" {
		t.Errorf("skipped = %v, want empty: 2", skipped)
	}
	help := helpOf(t, out)
	if len(help) == 0 || !strings.Contains(fmt.Sprint(help[0]), "every file was empty") || strings.Contains(fmt.Sprint(help[0]), "Broaden the context") {
		t.Errorf("help does not explain that every file was empty: %v", help)
	}
	if strings.Contains(out, noRelevantMessage) {
		t.Errorf("an all-empty directory claims the model found no match:\n%s", out)
	}
	if n := rec.calls.Load(); n != 0 {
		t.Errorf("model requests = %d, want 0", n)
	}

	code, plain, _ := runCLI(t, "extract-relevant", "--path", dir, "--context", "c", "--plain")
	if code != 1 || !strings.Contains(plain, "ERROR: no suitable files found in directory") || !strings.Contains(plain, "SKIPPED: 2 empty") || strings.Contains(plain, noRelevantMessage) {
		t.Errorf("plain all-empty directory output is wrong (exit %d):\n%s", code, plain)
	}
}
