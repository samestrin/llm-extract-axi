package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	goaxi "github.com/samestrin/go-axi"

	"github.com/samestrin/llm-extract-axi/v2/pkg/output"
)

func runLinksFinishCommand(t *testing.T, pageURL string) (ExtractLinksResult, error) {
	t.Helper()
	cmd := newExtractLinksCmd()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--url", pageURL, "--context", "documentation", "--json"})
	err := cmd.Execute()
	var result ExtractLinksResult
	if decodeErr := json.Unmarshal(stdout.Bytes(), &result); decodeErr != nil {
		t.Fatalf("output is not JSON: %v\n%s", decodeErr, stdout.String())
	}
	return result, err
}

// Defends a link ranking whose reply ended at the output limit: malformed JSON
// fails with both the cut and its JSON cause, while valid JSON is still ranked
// and marked cut. A normally ended malformed reply keeps its old error.
func TestExtractLinksRankingReplyFinishReason(t *testing.T) {
	const malformed = `{"rankings":[{"index":0,"score":95}`
	tests := []struct {
		name             string
		finishReason     string
		reply            string
		wantCode         int
		wantError        string
		wantErrorParts   []string
		wantTruncated    string
		checkTruncated   bool
		wantRanked       bool
		wantJSONCause    bool
		wantNoCutWording bool
	}{
		{
			name:           "length malformed",
			finishReason:   "length",
			reply:          malformed,
			wantCode:       1,
			wantErrorParts: []string{"failed to parse LLM response", "output limit", "invalid JSON: unexpected end of JSON input"},
			wantJSONCause:  true,
		},
		{
			name:           "length valid",
			finishReason:   "length",
			reply:          `{"rankings":[{"index":0,"score":10},{"index":1,"score":95}]}`,
			wantTruncated:  "the model's reply ended at the model's output limit; the ranking was cut",
			checkTruncated: true,
			wantRanked:     true,
		},
		{
			name:             "stop malformed",
			finishReason:     "stop",
			reply:            malformed,
			wantCode:         1,
			wantError:        "LLM ranking failed: failed to parse LLM response: invalid JSON: unexpected end of JSON input",
			checkTruncated:   true,
			wantNoCutWording: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := newMapRecorder(t, func(string) (string, int) { return tt.reply, http.StatusOK })
			rec.finishReason = func(string) string { return tt.finishReason }
			result, err := runLinksFinishCommand(t, linksPage(t))

			code := 0
			if err != nil {
				code = output.ExitCodeFor(err)
			}
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d (error %v)", code, tt.wantCode, err)
			}
			if tt.wantError != "" && result.Error != tt.wantError {
				t.Errorf("error = %q, want unchanged error %q", result.Error, tt.wantError)
			}
			for _, part := range tt.wantErrorParts {
				if !strings.Contains(result.Error, part) {
					t.Errorf("error = %q, want it to name %q", result.Error, part)
				}
			}
			if tt.wantNoCutWording && strings.Contains(result.Error, "output limit") {
				t.Errorf("normally ended reply gained cut wording: %q", result.Error)
			}
			if tt.checkTruncated && result.Truncated != tt.wantTruncated {
				t.Errorf("truncated = %q, want %q", result.Truncated, tt.wantTruncated)
			}
			if tt.wantRanked {
				if len(result.Links) != 2 || !strings.HasSuffix(result.Links[0].Href, "/more") || result.Links[0].ShownScore == nil || *result.Links[0].ShownScore != 95 {
					t.Errorf("valid cut reply was not used to rank the links: %+v", result.Links)
				}
			}
			if tt.wantJSONCause {
				var syntaxError *json.SyntaxError
				if !errors.As(err, &syntaxError) {
					t.Errorf("error chain does not keep the JSON syntax cause: %v", err)
				}
			}
		})
	}
}

// linkRow is a printed link, read the same way from every output form.
type linkRow struct {
	path  string
	score int
}

// linksOutput is what a test reads back from any extract-links output form.
type linksOutput struct {
	truncated string
	err       string
	links     []linkRow
}

var plainLinkRow = regexp.MustCompile(`(?m)^\[(\d+)\] .*\n    (\S+)$`)

// linksOutputForms runs extract-links in each output form and reads the note,
// the error and the links from where that form prints them.
var linksOutputForms = []struct {
	name string
	args []string
	read func(t *testing.T, out string) linksOutput
}{
	{"TOON", nil, func(t *testing.T, out string) linksOutput {
		return readLinksDoc(t, decodeTOONDoc(t, out), "truncated", "error", "links", "href", "score")
	}},
	{"TOON --min", []string{"--min"}, func(t *testing.T, out string) linksOutput {
		return readLinksDoc(t, decodeTOONDoc(t, out), "tr", "e", "l", "h", "s")
	}},
	{"--json", []string{"--json"}, func(t *testing.T, out string) linksOutput {
		return readLinksDoc(t, decodeJSONDoc(t, out), "truncated", "error", "links", "href", "score")
	}},
	{"--json --min", []string{"--json", "--min"}, func(t *testing.T, out string) linksOutput {
		return readLinksDoc(t, decodeJSONDoc(t, out), "tr", "e", "l", "h", "s")
	}},
	{"--plain", []string{"--plain"}, func(t *testing.T, out string) linksOutput {
		var got linksOutput
		for _, line := range strings.Split(out, "\n") {
			if s, ok := strings.CutPrefix(line, "Truncated: "); ok {
				got.truncated = s
			}
			if s, ok := strings.CutPrefix(line, "ERROR: "); ok {
				got.err = s
			}
		}
		for _, m := range plainLinkRow.FindAllStringSubmatch(out, -1) {
			got.links = append(got.links, newLinkRow(t, m[2], m[1]))
		}
		return got
	}},
}

func decodeTOONDoc(t *testing.T, out string) map[string]any {
	t.Helper()
	doc, err := goaxi.Decode(strings.NewReader(out))
	if err != nil {
		t.Fatalf("not TOON: %v\n%s", err, out)
	}
	return doc.(map[string]any)
}

func decodeJSONDoc(t *testing.T, out string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	return doc
}

func readLinksDoc(t *testing.T, doc map[string]any, truncated, errKey, links, href, score string) linksOutput {
	t.Helper()
	var got linksOutput
	got.truncated, _ = doc[truncated].(string)
	got.err, _ = doc[errKey].(string)
	rows, _ := doc[links].([]any)
	for _, row := range rows {
		link := row.(map[string]any)
		got.links = append(got.links, newLinkRow(t, fmt.Sprint(link[href]), fmt.Sprint(link[score])))
	}
	return got
}

func newLinkRow(t *testing.T, href, score string) linkRow {
	t.Helper()
	u, err := url.Parse(href)
	if err != nil {
		t.Fatalf("link %q: %v", href, err)
	}
	n, err := strconv.Atoi(score)
	if err != nil {
		t.Fatalf("score of %q: %v", href, err)
	}
	return linkRow{u.Path, n}
}

// Defends the output-limit cut being dropped by one output form: a cut ranking
// says so in the truncated note of every form. One that failed also keeps its
// error and every link at its page-position score, not a score read out of the
// broken reply, and one that ended normally claims no cut.
func TestExtractLinksReplyCutInEveryOutputForm(t *testing.T) {
	const malformed = `{"rankings":[{"index":0,"score":7},{"index":1,"score":95}`
	const failedCut = "LLM ranking failed: failed to parse LLM response cut at the model's output limit"
	heuristic := []linkRow{{"/start", 100}, {"/more", 40}}
	tests := []struct {
		name          string
		finishReason  string
		reply         string
		wantCode      int
		wantTruncated string
		wantError     string
		wantLinks     []linkRow
	}{
		{
			name:          "ranked",
			finishReason:  "length",
			reply:         `{"rankings":[{"index":0,"score":10},{"index":1,"score":95}]}`,
			wantTruncated: "the model's reply ended at the model's output limit; the ranking was cut",
			wantLinks:     []linkRow{{"/more", 95}, {"/start", 10}},
		},
		{
			name:          "failed",
			finishReason:  "length",
			reply:         malformed,
			wantCode:      1,
			wantTruncated: "the failed ranking's reply ended at the model's output limit; every link keeps its page-position score",
			wantError:     failedCut,
			wantLinks:     heuristic,
		},
		{
			name:         "failed, not cut",
			finishReason: "stop",
			reply:        malformed,
			wantCode:     1,
			wantError:    "LLM ranking failed: failed to parse LLM response: ",
			wantLinks:    heuristic,
		},
	}
	for _, tt := range tests {
		for _, form := range linksOutputForms {
			t.Run(tt.name+"/"+form.name, func(t *testing.T) {
				axiOffAfter(t)
				rec := newMapRecorder(t, func(string) (string, int) { return tt.reply, http.StatusOK })
				rec.finishReason = func(string) string { return tt.finishReason }
				code, out, _ := runCLI(t, append([]string{"extract-links", "--url", linksPage(t), "--context", "documentation"}, form.args...)...)
				if code != tt.wantCode {
					t.Errorf("exit code = %d, want %d", code, tt.wantCode)
				}
				got := form.read(t, out)
				if got.truncated != tt.wantTruncated {
					t.Errorf("truncated = %q, want %q", got.truncated, tt.wantTruncated)
				}
				if !strings.HasPrefix(got.err, tt.wantError) || (tt.wantError == "") != (got.err == "") {
					t.Errorf("error = %q, want it to start %q", got.err, tt.wantError)
				}
				if !slices.Equal(got.links, tt.wantLinks) {
					t.Errorf("links = %v, want %v", got.links, tt.wantLinks)
				}
			})
		}
	}
}

// Defends a failed ranking whose input and reply were both cut: the note names
// each cut, and the links the model was never sent are still listed.
func TestExtractLinksFailedRankingNamesInputAndReplyCuts(t *testing.T) {
	axiOffAfter(t)
	rec := newMapRecorder(t, func(string) (string, int) { return `{"rankings":[{"index":0,"score":7}`, http.StatusOK })
	rec.finishReason = func(string) string { return "length" }
	code, out, _ := runCLI(t, "extract-links", "--url", manyLinksPage(t, 120), "--context", "c", "--json")
	got := readLinksDoc(t, decodeJSONDoc(t, out), "truncated", "error", "links", "href", "score")
	if code != 1 || len(got.links) != 120 {
		t.Fatalf("exit %d with %d links, want exit 1 with all 120", code, len(got.links))
	}
	for _, l := range got.links {
		if l.score != 40 {
			t.Fatalf("link %s scored %d, want 40, the page-position score of a link in a <p>", l.path, l.score)
		}
	}
	const want = "the failed ranking sent the model only the first 100 of 120 links; the failed ranking's input was cut at 25000 bytes; the failed ranking's reply ended at the model's output limit; every link keeps its page-position score"
	if got.truncated != want {
		t.Errorf("truncated = %q, want %q", got.truncated, want)
	}
}
