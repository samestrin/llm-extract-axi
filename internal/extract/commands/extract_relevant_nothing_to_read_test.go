package commands

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const genericErrorHelp = "Fix the cause named in the error"

// Defends the help step for a directory with nothing to read. Files that were
// all empty or binary are named as the cause; any other skip reason, or no
// file at all, keeps the generic step rather than claim a cause that is only
// part of the truth. Exit 1, the error text, the absent total and the skip
// counts hold in every case, and no model request is made.
func TestExtractRelevantNothingToReadHelpNamesTheReason(t *testing.T) {
	rec := newMapRecorder(t, func(string) (string, int) { return "kept", http.StatusOK })
	const binaryBody = "before\x00after"
	for _, tc := range []struct {
		name    string
		files   map[string]string
		skipped map[string]int
		want    string
		not     []string
	}{
		{
			name:    "empty and binary",
			files:   map[string]string{"empty.txt": "", "data.txt": binaryBody},
			skipped: map[string]int{skipEmpty: 1, skipBinary: 1},
			want:    "every file was empty or binary",
			not:     []string{genericErrorHelp},
		},
		{
			name:    "all binary",
			files:   map[string]string{"data.txt": binaryBody, "more.md": binaryBody},
			skipped: map[string]int{skipBinary: 2},
			want:    "every file was binary",
			not:     []string{genericErrorHelp, "was empty"},
		},
		{
			name:    "all empty",
			files:   map[string]string{"empty.txt": "", "space.md": " \n\t"},
			skipped: map[string]int{skipEmpty: 2},
			want:    "every file was empty",
			not:     []string{genericErrorHelp, "binary"},
		},
		{
			name:    "empty and not text",
			files:   map[string]string{"empty.txt": "", "bin.dat": "data"},
			skipped: map[string]int{skipEmpty: 1, skipNotText: 1},
			want:    genericErrorHelp,
			not:     []string{"every file was"},
		},
		{
			name: "no files",
			want: genericErrorHelp,
			not:  []string{"every file was"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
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
			if len(skipped) != len(tc.skipped) {
				t.Errorf("skipped = %v, want %v", skipped, tc.skipped)
			}
			for reason, n := range tc.skipped {
				if fmt.Sprint(skipped[reason]) != fmt.Sprint(n) {
					t.Errorf("skipped[%s] = %v, want %d", reason, skipped[reason], n)
				}
			}
			help := fmt.Sprint(helpOf(t, out))
			if !strings.Contains(help, tc.want) {
				t.Errorf("help = %s, want %q", help, tc.want)
			}
			for _, not := range tc.not {
				if strings.Contains(help, not) {
					t.Errorf("help = %s, must not say %q", help, not)
				}
			}
		})
	}
	if n := rec.calls.Load(); n != 0 {
		t.Errorf("model requests = %d, want 0", n)
	}
}

// Defends the help against a reworded error: the step follows the sentinel in
// the cause, not the message text, so wrapping it keeps the step, and another
// error that happens to have the same text does not get it.
func TestExtractRelevantNothingToReadHelpFollowsTheSentinel(t *testing.T) {
	skipped := map[string]int{skipEmpty: 1, skipBinary: 1}

	wrapped := fmt.Errorf("nothing here to read: %w", errNoSuitableFiles)
	help := fmt.Sprint(extractRelevantHelp(ExtractRelevantResult{Error: "reworded", cause: wrapped, Skipped: skipped}))
	if !strings.Contains(help, "every file was empty or binary") {
		t.Errorf("a reworded error lost the help step: %s", help)
	}

	lookalike := fmt.Errorf("%s", errNoSuitableFiles.Error())
	help = fmt.Sprint(extractRelevantHelp(ExtractRelevantResult{Error: lookalike.Error(), cause: lookalike, Skipped: skipped}))
	if !strings.Contains(help, genericErrorHelp) {
		t.Errorf("the help matched the message text, not the sentinel: %s", help)
	}
}
