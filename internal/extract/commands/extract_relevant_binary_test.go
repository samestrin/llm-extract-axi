package commands

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Defends against a named binary file becoming a paid model call or a false
// no-match result: a NUL in its first 8 KiB is an exit-1 error naming the file.
func TestExtractRelevantNamedBinaryFileIsError(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return "kept", http.StatusOK })
	file := filepath.Join(t.TempDir(), "data.txt")
	body := append(bytes.Repeat([]byte{'a'}, 8*1024-1), 0)
	if err := os.WriteFile(file, body, 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "c", "--json")
	if code != 1 {
		t.Errorf("exit = %d, want 1:\n%s", code, out)
	}
	got := decodeExtractResult(t, out)
	wantError := fmt.Sprintf("cannot read --path %s: file is binary", file)
	if got.Error != wantError {
		t.Errorf("error = %q, want %q", got.Error, wantError)
	}
	if got.Total != nil || strings.Contains(out, noRelevantMessage) {
		t.Errorf("a binary file was reported as a completed empty search:\n%s", out)
	}
	if n := rec.calls.Load(); n != 0 {
		t.Errorf("model requests = %d, want 0", n)
	}
}

// Defends directory accounting and model spend: a NUL-bearing text-extension
// file is skipped as binary, an unlisted extension remains not_text, and only
// the text neighbour reaches the fake endpoint.
func TestExtractRelevantDirectorySkipsBinaryFiles(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return "kept", http.StatusOK })
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"data.txt": "before\x00after",
		"bin.dat":  "before\x00after",
		"keep.txt": "a document",
	})

	code, out, _ := runCLI(t, "extract-relevant", "--path", dir, "--context", "c", "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got := decodeExtractResult(t, out)
	if got.Skipped["binary"] != 1 || got.Skipped[skipNotText] != 1 {
		t.Errorf("skipped = %v, want binary: 1 and not_text: 1", got.Skipped)
	}
	if got.TotalFiles != 1 || got.ProcessedFiles != 1 || len(got.ExtractedParts) != 1 {
		t.Errorf("only the text neighbour should be processed: %+v", got)
	}
	if n := rec.calls.Load(); n != 1 {
		t.Errorf("model requests = %d, want 1 for keep.txt only", n)
	}
}

// Defends the deliberately narrow binary test: invalid UTF-8 alone is still
// model input, and a NUL immediately after the first 8 KiB is outside the test.
func TestExtractRelevantSendsLocalTextWithoutANULInFirst8KiB(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{name: "Latin-1", body: []byte("caf\xe9 au lait\n")},
		{name: "NUL after window", body: append(bytes.Repeat([]byte{'a'}, 8*1024), 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := newMapRecorder(t, func(string) (string, int) { return "kept", http.StatusOK })
			file := filepath.Join(t.TempDir(), "data.txt")
			if err := os.WriteFile(file, tc.body, 0o644); err != nil {
				t.Fatal(err)
			}

			code, out, _ := runCLI(t, "extract-relevant", "--path", file, "--context", "c", "--json")
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			got := decodeExtractResult(t, out)
			if got.Error != "" || got.ProcessedFiles != 1 || len(got.ExtractedParts) != 1 {
				t.Errorf("text was not processed successfully: %+v", got)
			}
			if n := rec.calls.Load(); n != 1 {
				t.Errorf("model requests = %d, want 1", n)
			}
		})
	}
}

// Defends against a failed prefix open or read being treated as permission to
// send the file: the sniff reports the error instead of defaulting to text.
func TestBinaryLocalFileReportsReadError(t *testing.T) {
	for _, tc := range []struct {
		name, path string
	}{
		{name: "open", path: filepath.Join(t.TempDir(), "missing.txt")},
		{name: "read", path: t.TempDir()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binary, err := binaryLocalFile(tc.path)
			if err == nil {
				t.Fatal("binaryLocalFile succeeded despite the failed read")
			}
			if binary {
				t.Error("an unreadable file was classed as binary")
			}
		})
	}
}
