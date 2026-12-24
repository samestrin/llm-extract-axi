package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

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
