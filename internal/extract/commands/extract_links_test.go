package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/PuerkitoBio/goquery"
	goaxi "github.com/samestrin/go-axi"

	"github.com/samestrin/llm-extract-axi/v2/pkg/output"
)

func TestExtractLinksCommand_MissingURL(t *testing.T) {
	cmd := newExtractLinksCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error for missing URL")
	}
}

func TestExtractLinksCommand_InvalidURL(t *testing.T) {
	cmd := newExtractLinksCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"--url", "not-a-url"})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error for invalid URL")
	}
	if !strings.Contains(err.Error(), "invalid URL") {
		t.Errorf("expected 'invalid URL' error, got: %v", err)
	}
}

func TestExtractLinksCommand_Flags(t *testing.T) {
	cmd := newExtractLinksCmd()

	if cmd.Flag("url") == nil {
		t.Error("expected --url flag")
	}
	if cmd.Flag("timeout") == nil {
		t.Error("expected --timeout flag")
	}
	if cmd.Flag("json") == nil {
		t.Error("expected --json flag")
	}
	if cmd.Flag("min") == nil {
		t.Error("expected --min flag")
	}

	// Check default timeout
	timeoutFlag := cmd.Flag("timeout")
	if timeoutFlag.DefValue != "30" {
		t.Errorf("expected default timeout 30, got %s", timeoutFlag.DefValue)
	}
}

func TestExtractLinksFromHTML_Basic(t *testing.T) {
	html := `<!DOCTYPE html>
<html>
<head><title>Test Page</title></head>
<body>
<h1>Main Title</h1>
<p>Some text with a <a href="/docs">documentation link</a>.</p>
<h2>Section One</h2>
<p>Another <a href="/api">API link</a> here.</p>
</body>
</html>`

	links, err := extractLinksFromHTML(strings.NewReader(html), "https://example.com")
	if err != nil {
		t.Fatalf("extractLinksFromHTML failed: %v", err)
	}

	if len(links) != 2 {
		t.Fatalf("expected 2 links, got %d", len(links))
	}

	// Links should be sorted by score (highest first)
	// Both are in <p> tags, so same base score
	for _, link := range links {
		if link.Href == "" {
			t.Error("link href should not be empty")
		}
		if link.Text == "" {
			t.Error("link text should not be empty")
		}
		if link.Score == 0 {
			t.Error("link score should not be zero")
		}
	}
}

func TestExtractLinksFromHTML_Scoring(t *testing.T) {
	html := `<!DOCTYPE html>
<html>
<body>
<h1><a href="/h1-link">H1 Link</a></h1>
<h2><a href="/h2-link">H2 Link</a></h2>
<nav><a href="/nav-link">Nav Link</a></nav>
<footer><a href="/footer-link">Footer Link</a></footer>
</body>
</html>`

	links, err := extractLinksFromHTML(strings.NewReader(html), "https://example.com")
	if err != nil {
		t.Fatalf("extractLinksFromHTML failed: %v", err)
	}

	if len(links) != 4 {
		t.Fatalf("expected 4 links, got %d", len(links))
	}

	// Should be sorted by score: h1 > h2 > nav > footer
	expectedOrder := []string{"/h1-link", "/h2-link", "/nav-link", "/footer-link"}
	for i, expected := range expectedOrder {
		if !strings.HasSuffix(links[i].Href, expected) {
			t.Errorf("link %d: expected href ending with %s, got %s", i, expected, links[i].Href)
		}
	}

	// Verify specific scores
	scoreMap := map[string]int{
		"/h1-link":     100,
		"/h2-link":     85,
		"/nav-link":    30,
		"/footer-link": 10,
	}
	for _, link := range links {
		for suffix, expectedScore := range scoreMap {
			if strings.HasSuffix(link.Href, suffix) {
				if link.Score != expectedScore {
					t.Errorf("link %s: expected score %d, got %d", suffix, expectedScore, link.Score)
				}
			}
		}
	}
}

func TestExtractLinksFromHTML_Modifiers(t *testing.T) {
	html := `<!DOCTYPE html>
<html>
<body>
<p><a href="/plain">Plain Link</a></p>
<p><strong><a href="/bold">Bold Link</a></strong></p>
<p><em><a href="/em">Emphasized Link</a></em></p>
<p><a href="/with-title" title="Has Title">Title Link</a></p>
<p><a href="/button" role="button">Button Link</a></p>
</body>
</html>`

	links, err := extractLinksFromHTML(strings.NewReader(html), "https://example.com")
	if err != nil {
		t.Fatalf("extractLinksFromHTML failed: %v", err)
	}

	if len(links) != 5 {
		t.Fatalf("expected 5 links, got %d", len(links))
	}

	// Find each link and verify modifiers add to score
	scores := make(map[string]int)
	for _, link := range links {
		for _, suffix := range []string{"/plain", "/bold", "/em", "/with-title", "/button"} {
			if strings.HasSuffix(link.Href, suffix) {
				scores[suffix] = link.Score
			}
		}
	}

	// Base score for <p> is 40
	if scores["/plain"] != 40 {
		t.Errorf("plain link: expected score 40, got %d", scores["/plain"])
	}
	if scores["/bold"] != 55 { // 40 + 15
		t.Errorf("bold link: expected score 55, got %d", scores["/bold"])
	}
	if scores["/em"] != 50 { // 40 + 10
		t.Errorf("em link: expected score 50, got %d", scores["/em"])
	}
	if scores["/with-title"] != 45 { // 40 + 5
		t.Errorf("title link: expected score 45, got %d", scores["/with-title"])
	}
	if scores["/button"] != 50 { // 40 + 10
		t.Errorf("button link: expected score 50, got %d", scores["/button"])
	}
}

func TestExtractLinksFromHTML_Sections(t *testing.T) {
	html := `<!DOCTYPE html>
<html>
<body>
<h1>Main Title</h1>
<p><a href="/intro">Intro Link</a></p>
<h2>Getting Started</h2>
<p><a href="/getting-started">Getting Started Link</a></p>
<h3>Installation</h3>
<p><a href="/install">Install Link</a></p>
<h2>API Reference</h2>
<p><a href="/api">API Link</a></p>
</body>
</html>`

	links, err := extractLinksFromHTML(strings.NewReader(html), "https://example.com")
	if err != nil {
		t.Fatalf("extractLinksFromHTML failed: %v", err)
	}

	// Check sections are tracked correctly
	sectionMap := make(map[string]string)
	for _, link := range links {
		for _, suffix := range []string{"/intro", "/getting-started", "/install", "/api"} {
			if strings.HasSuffix(link.Href, suffix) {
				sectionMap[suffix] = link.Section
			}
		}
	}

	if sectionMap["/intro"] != "Main Title" {
		t.Errorf("intro link section: expected 'Main Title', got '%s'", sectionMap["/intro"])
	}
	if sectionMap["/getting-started"] != "Getting Started" {
		t.Errorf("getting-started link section: expected 'Getting Started', got '%s'", sectionMap["/getting-started"])
	}
	if sectionMap["/install"] != "Installation" {
		t.Errorf("install link section: expected 'Installation', got '%s'", sectionMap["/install"])
	}
	if sectionMap["/api"] != "API Reference" {
		t.Errorf("api link section: expected 'API Reference', got '%s'", sectionMap["/api"])
	}
}

func TestExtractLinksFromHTML_RelativeURLs(t *testing.T) {
	html := `<!DOCTYPE html>
<html>
<body>
<a href="/absolute">Absolute</a>
<a href="relative">Relative</a>
<a href="../parent">Parent</a>
<a href="https://other.com/external">External</a>
</body>
</html>`

	links, err := extractLinksFromHTML(strings.NewReader(html), "https://example.com/docs/page")
	if err != nil {
		t.Fatalf("extractLinksFromHTML failed: %v", err)
	}

	if len(links) != 4 {
		t.Fatalf("expected 4 links, got %d", len(links))
	}

	expectedHrefs := map[string]bool{
		"https://example.com/absolute":      true,
		"https://example.com/docs/relative": true,
		"https://example.com/parent":        true,
		"https://other.com/external":        true,
	}

	for _, link := range links {
		if !expectedHrefs[link.Href] {
			t.Errorf("unexpected href: %s", link.Href)
		}
	}
}

func TestExtractLinksFromHTML_SkipsInvalid(t *testing.T) {
	html := `<!DOCTYPE html>
<html>
<body>
<a href="/valid">Valid</a>
<a href="#">Anchor</a>
<a href="javascript:alert('hi')">JavaScript</a>
<a href="mailto:test@example.com">Email</a>
<a>No href</a>
</body>
</html>`

	links, err := extractLinksFromHTML(strings.NewReader(html), "https://example.com")
	if err != nil {
		t.Fatalf("extractLinksFromHTML failed: %v", err)
	}

	if len(links) != 1 {
		t.Fatalf("expected 1 valid link, got %d", len(links))
	}

	if !strings.HasSuffix(links[0].Href, "/valid") {
		t.Errorf("expected valid link, got %s", links[0].Href)
	}
}

func TestExtractLinksFromHTML_Deduplication(t *testing.T) {
	html := `<!DOCTYPE html>
<html>
<body>
<a href="/docs">Docs 1</a>
<a href="/docs">Docs 2</a>
<a href="/docs">Docs 3</a>
</body>
</html>`

	links, err := extractLinksFromHTML(strings.NewReader(html), "https://example.com")
	if err != nil {
		t.Fatalf("extractLinksFromHTML failed: %v", err)
	}

	if len(links) != 1 {
		t.Fatalf("expected 1 deduplicated link, got %d", len(links))
	}
}

func TestExtractLinksFromHTML_ImageAltText(t *testing.T) {
	html := `<!DOCTYPE html>
<html>
<body>
<a href="/image-link"><img src="logo.png" alt="Company Logo"></a>
</body>
</html>`

	links, err := extractLinksFromHTML(strings.NewReader(html), "https://example.com")
	if err != nil {
		t.Fatalf("extractLinksFromHTML failed: %v", err)
	}

	if len(links) != 1 {
		t.Fatalf("expected 1 link, got %d", len(links))
	}

	if links[0].Text != "Company Logo" {
		t.Errorf("expected text 'Company Logo' from alt, got '%s'", links[0].Text)
	}
}

func TestExtractLinksCommand_JSONOutput(t *testing.T) {
	// Create test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<body>
<h1>Test</h1>
<a href="/link1">Link One</a>
<a href="/link2">Link Two</a>
</body>
</html>`))
	}))
	defer server.Close()

	cmd := newExtractLinksCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--url", server.URL, "--json"})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("command failed: %v", err)
	}

	var result ExtractLinksResult
	if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}

	if result.URL != server.URL {
		t.Errorf("expected URL %s, got %s", server.URL, result.URL)
	}
	if *result.Total != 2 {
		t.Errorf("expected 2 links, got %d", *result.Total)
	}
	if len(result.Links) != 2 {
		t.Errorf("expected 2 links in array, got %d", len(result.Links))
	}
}

func TestExtractLinksCommand_MinimalOutput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<body>
<a href="/test">Test Link</a>
</body>
</html>`))
	}))
	defer server.Close()

	cmd := newExtractLinksCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--url", server.URL, "--json", "--min"})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("command failed: %v", err)
	}

	var result ExtractLinksResult
	if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}

	// Minimal output uses short keys
	if result.U != server.URL {
		t.Errorf("expected U (url) %s, got %s", server.URL, result.U)
	}
	if result.N == nil || *result.N != 1 {
		t.Errorf("expected N (total) 1")
	}
	if len(result.L) != 1 {
		t.Errorf("expected 1 link in L array, got %d", len(result.L))
	}
	if result.L[0].H == "" {
		t.Error("expected H (href) to be set in minimal output")
	}
}

func TestExtractLinksCommand_HTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	cmd := newExtractLinksCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--url", server.URL, "--json"})

	// The output carries the error and the command still fails: a 404 is not
	// a success (EST-3861).
	if err := cmd.Execute(); err == nil {
		t.Fatal("a 404 returned no error, so the process would exit 0")
	}

	var result ExtractLinksResult
	if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}

	if result.Error == "" {
		t.Error("expected error in result for 404 response")
	}
}

func TestGetParentContext(t *testing.T) {
	html := `<!DOCTYPE html>
<html>
<body>
<nav><a id="nav-link" href="/nav">Nav</a></nav>
<main><a id="main-link" href="/main">Main</a></main>
<article><a id="article-link" href="/article">Article</a></article>
<footer><a id="footer-link" href="/footer">Footer</a></footer>
<p><a id="p-link" href="/p">Paragraph</a></p>
<li><a id="li-link" href="/li">List Item</a></li>
</body>
</html>`

	links, err := extractLinksFromHTML(strings.NewReader(html), "https://example.com")
	if err != nil {
		t.Fatalf("extractLinksFromHTML failed: %v", err)
	}

	contextMap := make(map[string]string)
	for _, link := range links {
		for _, suffix := range []string{"/nav", "/main", "/article", "/footer", "/p", "/li"} {
			if strings.HasSuffix(link.Href, suffix) {
				contextMap[suffix] = link.Context
			}
		}
	}

	expected := map[string]string{
		"/nav":     "nav",
		"/main":    "main",
		"/article": "article",
		"/footer":  "footer",
		"/p":       "p",
		"/li":      "li",
	}

	for suffix, expectedContext := range expected {
		if contextMap[suffix] != expectedContext {
			t.Errorf("link %s: expected context '%s', got '%s'", suffix, expectedContext, contextMap[suffix])
		}
	}
}

func TestCalculateLinkScore(t *testing.T) {
	tests := []struct {
		context  string
		expected int
	}{
		{"h1", 100},
		{"h2", 85},
		{"h3", 70},
		{"h4", 55},
		{"h5", 55},
		{"h6", 55},
		{"main", 50},
		{"article", 50},
		{"p", 40},
		{"li", 35},
		{"nav", 30},
		{"header", 25},
		{"aside", 20},
		{"footer", 10},
		{"body", 30},
		{"unknown", 30}, // default
	}

	for _, tt := range tests {
		t.Run(tt.context, func(t *testing.T) {
			// Create a minimal selection for testing
			html := `<a href="/test">Test</a>`
			doc, _ := goquery.NewDocumentFromReader(strings.NewReader(html))
			link := doc.Find("a").First()

			score := calculateLinkScore(link, tt.context)
			if score != tt.expected {
				t.Errorf("calculateLinkScore(%s) = %d, want %d", tt.context, score, tt.expected)
			}
		})
	}
}

func TestResolveURL(t *testing.T) {
	base, _ := url.Parse("https://example.com/docs/page")

	tests := []struct {
		href     string
		expected string
	}{
		{"/absolute", "https://example.com/absolute"},
		{"relative", "https://example.com/docs/relative"},
		{"../parent", "https://example.com/parent"},
		{"https://other.com/external", "https://other.com/external"},
		{"//cdn.example.com/resource", "https://cdn.example.com/resource"},
	}

	for _, tt := range tests {
		t.Run(tt.href, func(t *testing.T) {
			result := resolveURL(tt.href, base)
			if result != tt.expected {
				t.Errorf("resolveURL(%s) = %s, want %s", tt.href, result, tt.expected)
			}
		})
	}
}

func TestSortLinksByScore(t *testing.T) {
	links := []LinkInfo{
		{Href: "/low", Score: 10},
		{Href: "/high", Score: 100},
		{Href: "/mid", Score: 50},
	}

	sortLinksByScore(links)

	if links[0].Score != 100 {
		t.Errorf("first link should have highest score, got %d", links[0].Score)
	}
	if links[1].Score != 50 {
		t.Errorf("second link should have middle score, got %d", links[1].Score)
	}
	if links[2].Score != 10 {
		t.Errorf("third link should have lowest score, got %d", links[2].Score)
	}
}

func TestLinkInfoJSON(t *testing.T) {
	link := LinkInfo{
		Href:    "https://example.com/docs",
		Text:    "Documentation",
		Context: "h2",
		Score:   85,
		Section: "Getting Started",
	}

	data, err := json.Marshal(link)
	if err != nil {
		t.Fatalf("failed to marshal: %v", err)
	}

	var parsed LinkInfo
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	if parsed.Href != link.Href {
		t.Errorf("Href mismatch: got %s, want %s", parsed.Href, link.Href)
	}
	if parsed.Section != link.Section {
		t.Errorf("Section mismatch: got %s, want %s", parsed.Section, link.Section)
	}
}

func TestExtractLinksCommand_TextOutput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<body>
<h1>Test Page</h1>
<h2>Getting Started</h2>
<p><a href="/docs">Documentation</a></p>
</body>
</html>`))
	}))
	defer server.Close()

	cmd := newExtractLinksCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--url", server.URL}) // No --json flag = text output

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("command failed: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "URL:") {
		t.Error("expected 'URL:' in text output")
	}
	if !strings.Contains(output, "Total Links:") {
		t.Error("expected 'Total Links:' in text output")
	}
	if !strings.Contains(output, "Documentation") {
		t.Error("expected link text in output")
	}
	// context is not a default field any more; section still is.
	if !strings.Contains(output, "Section:") || strings.Contains(output, "Context:") {
		t.Errorf("expected Section: and no Context: in default text output:\n%s", output)
	}
}

func TestExtractLinksCommand_TextOutputNoSection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<body>
<p><a href="/simple">Simple Link</a></p>
</body>
</html>`))
	}))
	defer server.Close()

	cmd := newExtractLinksCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	t.Cleanup(func() { extractLinksFields = "" })
	cmd.SetArgs([]string{"--url", server.URL, "--fields", "context,href"})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("command failed: %v", err)
	}

	output := buf.String()
	// When no section, should just show context
	if !strings.Contains(output, "Context:") {
		t.Error("expected 'Context:' in text output")
	}
}

func TestExtractLinksCommand_TextOutputError(t *testing.T) {
	// Test with unreachable URL
	cmd := newExtractLinksCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--url", "http://localhost:99999/unreachable"})

	// The text output carries the error and the command still fails: an
	// unreachable URL is not a success (EST-3861).
	if err := cmd.Execute(); err == nil {
		t.Fatal("an unreachable URL returned no error, so the process would exit 0")
	}

	output := buf.String()
	if !strings.Contains(output, "ERROR:") {
		t.Error("expected 'ERROR:' in text output for failed request")
	}
}

// LLM Ranking Tests

func TestParseLLMRankings_ValidJSON(t *testing.T) {
	response := `{"rankings":[{"index":0,"score":95},{"index":1,"score":45},{"index":2,"score":10}]}`

	rankings, err := parseLLMRankings(response, 3)
	if err != nil {
		t.Fatalf("parseLLMRankings failed: %v", err)
	}

	if len(rankings) != 3 {
		t.Fatalf("expected 3 rankings, got %d", len(rankings))
	}

	expected := []LLMRanking{
		{Index: 0, Score: 95},
		{Index: 1, Score: 45},
		{Index: 2, Score: 10},
	}

	for i, r := range rankings {
		if r.Index != expected[i].Index || r.Score != expected[i].Score {
			t.Errorf("ranking %d: expected %+v, got %+v", i, expected[i], r)
		}
	}
}

func TestParseLLMRankings_WithExtraText(t *testing.T) {
	// LLM sometimes adds text before/after JSON
	response := `Here are the rankings:
{"rankings":[{"index":0,"score":80},{"index":1,"score":20}]}

I've ranked these based on relevance.`

	rankings, err := parseLLMRankings(response, 2)
	if err != nil {
		t.Fatalf("parseLLMRankings failed: %v", err)
	}

	if len(rankings) != 2 {
		t.Fatalf("expected 2 rankings, got %d", len(rankings))
	}

	if rankings[0].Score != 80 {
		t.Errorf("expected first score 80, got %d", rankings[0].Score)
	}
}

func TestParseLLMRankings_ScoreClamping(t *testing.T) {
	// Scores outside 0-100 should be clamped
	response := `{"rankings":[{"index":0,"score":150},{"index":1,"score":-10}]}`

	rankings, err := parseLLMRankings(response, 2)
	if err != nil {
		t.Fatalf("parseLLMRankings failed: %v", err)
	}

	if rankings[0].Score != 100 {
		t.Errorf("expected score clamped to 100, got %d", rankings[0].Score)
	}
	if rankings[1].Score != 0 {
		t.Errorf("expected score clamped to 0, got %d", rankings[1].Score)
	}
}

func TestParseLLMRankings_InvalidJSON(t *testing.T) {
	tests := []struct {
		name     string
		response string
	}{
		{"no json", "This is just text without any JSON"},
		{"malformed json", `{"rankings": [{"index": 0, "score": `},
		{"empty response", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseLLMRankings(tt.response, 1)
			if err == nil {
				t.Error("expected error for invalid JSON")
			}
		})
	}
}

func TestRankLinksWithLLM_EmptyLinks(t *testing.T) {
	links := []LinkInfo{}

	result, _, err := rankLinksWithLLM(context.Background(), links, "test context", 30, maxRankedLinks)
	if err != nil {
		t.Fatalf("rankLinksWithLLM failed: %v", err)
	}

	if len(result) != 0 {
		t.Errorf("expected empty result, got %d links", len(result))
	}
}

func TestLLMRankRequest_JSON(t *testing.T) {
	req := LLMRankRequest{
		Context: "authentication",
		Links: []LLMLinkInput{
			{Index: 0, Href: "https://example.com/auth", Text: "Auth Docs", Section: "Security"},
			{Index: 1, Href: "https://example.com/api", Text: "API Reference", Section: ""},
		},
	}

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("failed to marshal: %v", err)
	}

	var parsed LLMRankRequest
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	if parsed.Context != "authentication" {
		t.Errorf("context mismatch: got %s", parsed.Context)
	}
	if len(parsed.Links) != 2 {
		t.Errorf("expected 2 links, got %d", len(parsed.Links))
	}
	if parsed.Links[0].Section != "Security" {
		t.Errorf("section mismatch: got %s", parsed.Links[0].Section)
	}
}

func TestLLMRankResponse_JSON(t *testing.T) {
	jsonStr := `{"rankings":[{"index":0,"score":95},{"index":1,"score":30}]}`

	var resp LLMRankResponse
	if err := json.Unmarshal([]byte(jsonStr), &resp); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	if len(resp.Rankings) != 2 {
		t.Fatalf("expected 2 rankings, got %d", len(resp.Rankings))
	}
	if resp.Rankings[0].Index != 0 || resp.Rankings[0].Score != 95 {
		t.Errorf("first ranking mismatch: %+v", resp.Rankings[0])
	}
}

func TestExtractLinksCommand_ContextFlag(t *testing.T) {
	cmd := newExtractLinksCmd()

	if cmd.Flag("context") == nil {
		t.Error("expected --context flag")
	}

	contextFlag := cmd.Flag("context")
	if contextFlag.DefValue != "" {
		t.Errorf("expected default context to be empty, got %s", contextFlag.DefValue)
	}
}

func TestApplyLLMScoresToLinks(t *testing.T) {
	// Test that scores are properly applied and sorted
	links := []LinkInfo{
		{Href: "/first", Text: "First", Score: 50},
		{Href: "/second", Text: "Second", Score: 30},
		{Href: "/third", Text: "Third", Score: 70},
	}

	rankings := []LLMRanking{
		{Index: 0, Score: 10}, // First becomes lowest
		{Index: 1, Score: 90}, // Second becomes highest
		{Index: 2, Score: 50}, // Third stays middle
	}

	// Apply scores
	for _, ranking := range rankings {
		if ranking.Index >= 0 && ranking.Index < len(links) {
			links[ranking.Index].Score = ranking.Score
		}
	}

	// Sort by new scores
	sortLinksByScore(links)

	// Verify order: second (90) > third (50) > first (10)
	if links[0].Href != "/second" {
		t.Errorf("expected /second first, got %s", links[0].Href)
	}
	if links[1].Href != "/third" {
		t.Errorf("expected /third second, got %s", links[1].Href)
	}
	if links[2].Href != "/first" {
		t.Errorf("expected /first last, got %s", links[2].Href)
	}
}

func TestParseLLMRankings_OutOfBoundsIndex(t *testing.T) {
	// Rankings with out-of-bounds indices should still parse
	response := `{"rankings":[{"index":0,"score":80},{"index":99,"score":50}]}`

	rankings, err := parseLLMRankings(response, 2)
	if err != nil {
		t.Fatalf("parseLLMRankings failed: %v", err)
	}

	// Should parse both, even though index 99 is out of bounds
	if len(rankings) != 2 {
		t.Errorf("expected 2 rankings, got %d", len(rankings))
	}
}

func TestLLMLinkInput_OmitsEmptySection(t *testing.T) {
	link := LLMLinkInput{
		Index:   0,
		Href:    "https://example.com/test",
		Text:    "Test Link",
		Section: "",
	}

	data, err := json.Marshal(link)
	if err != nil {
		t.Fatalf("failed to marshal: %v", err)
	}

	// Empty section should be omitted
	if strings.Contains(string(data), "section") {
		t.Error("expected empty section to be omitted from JSON")
	}
}

func linksFieldsServer(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><h2>Start</h2><p><a href="/docs">Documentation</a></p></body></html>`))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func runLinksFields(t *testing.T, args ...string) (string, error) {
	t.Helper()
	// The flag variables are package globals; a stray --fields would leak
	// into every later test that goes through run().
	t.Cleanup(func() { extractLinksFields = "" })
	cmd := newExtractLinksCmd()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(new(bytes.Buffer))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

// Defends the cut from five fields to four: with no --fields, context must be
// absent and the other four present, in text, --json and --axi.
func TestExtractLinksDefaultRowHasFourFields(t *testing.T) {
	u := linksFieldsServer(t)
	for _, mode := range []string{"", "--json", "--axi"} {
		args := []string{"--url", u}
		if mode == "--json" {
			args = append(args, mode)
		}
		if mode == "--axi" {
			prev := GlobalAXIOutput
			GlobalAXIOutput = true
			t.Cleanup(func() { GlobalAXIOutput = prev })
			output.SetDefaultAXI(true)
			t.Cleanup(func() { output.SetDefaultAXI(false) })
		}
		out, err := runLinksFields(t, args...)
		if err != nil {
			t.Fatalf("%q: %v", mode, err)
		}
		if mode != "" && (strings.Contains(out, `"context"`) || strings.Contains(out, "context}") || strings.Contains(out, ",context")) {
			t.Errorf("%q: context leaked into default row:\n%s", mode, out)
		}
		if mode == "" && strings.Contains(out, "Context:") {
			t.Errorf("text: context leaked:\n%s", out)
		}
		for _, want := range []string{"Documentation", "/docs", "Start"} {
			if !strings.Contains(out, want) {
				t.Errorf("%q: missing %q:\n%s", mode, want, out)
			}
		}
		if mode != "" && !strings.Contains(out, "score") {
			t.Errorf("%q: score missing:\n%s", mode, out)
		}
	}
}

// Defends --fields narrowing the row in --json, and context staying reachable.
func TestExtractLinksFieldsSelectsOnlyThose(t *testing.T) {
	u := linksFieldsServer(t)
	out, err := runLinksFields(t, "--url", u, "--json", "--fields", "href,text")
	if err != nil {
		t.Fatal(err)
	}
	var r ExtractLinksResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	l := r.Links[0]
	if l.Href == "" || l.Text == "" || l.ShownScore != nil || l.Section != "" || l.Context != "" {
		t.Errorf("row is not exactly href,text: %+v", l)
	}
	out, err = runLinksFields(t, "--url", u, "--json", "--fields", "context,href")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"context": "p"`) || strings.Contains(out, `"text"`) {
		t.Errorf("--fields context,href wrong:\n%s", out)
	}
	out, _ = runLinksFields(t, "--url", u, "--fields", "href,text")
	if strings.Contains(out, "Section:") || strings.Contains(out, "[") && strings.Contains(out, "] ") {
		t.Errorf("text output not narrowed:\n%s", out)
	}
}

// Defends the usage contract: an unknown field is exit 2 and lists the valid ones.
func TestExtractLinksUnknownFieldIsUsageError(t *testing.T) {
	_, err := runLinksFields(t, "--url", "http://127.0.0.1:1", "--fields", "href,bogus")
	if err == nil {
		t.Fatal("unknown field returned no error")
	}
	if code := output.ExitCodeFor(err); code != 2 {
		t.Errorf("exit code = %d, want 2 (%v)", code, err)
	}
	for _, f := range []string{"href", "text", "score", "section", "context"} {
		if !strings.Contains(err.Error(), f) {
			t.Errorf("error does not list %q: %v", f, err)
		}
	}
}

// Defends the "drop href" branch: --fields text must print no href in text,
// --json, --axi, and --min --json must omit s unless score is selected.
func TestExtractLinksFieldsWithoutHrefAndScore(t *testing.T) {
	u := linksFieldsServer(t)
	out, err := runLinksFields(t, "--url", u, "--fields", "text")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Documentation") || strings.Contains(out, "/docs") {
		t.Errorf("text --fields text wrong:\n%s", out)
	}
	out, err = runLinksFields(t, "--url", u, "--json", "--fields", "text")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, `"href"`) || strings.Contains(out, "/docs") || !strings.Contains(out, `"text"`) {
		t.Errorf("--json --fields text wrong:\n%s", out)
	}
	out, err = runLinksFields(t, "--url", u, "--json", "--min", "--fields", "text")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, `"s"`) || strings.Contains(out, `"h"`) || !strings.Contains(out, `"t"`) {
		t.Errorf("--min --fields text wrong:\n%s", out)
	}
	out, err = runLinksFields(t, "--url", u, "--json", "--min", "--fields", "text,score")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"s"`) {
		t.Errorf("--min with score lost s:\n%s", out)
	}
}

// Defends --axi --fields href,text carrying exactly those two columns.
func TestExtractLinksAXIFieldsSelection(t *testing.T) {
	u := linksFieldsServer(t)
	prev := GlobalAXIOutput
	GlobalAXIOutput = true
	output.SetDefaultAXI(true)
	t.Cleanup(func() { GlobalAXIOutput = prev; output.SetDefaultAXI(false) })
	out, err := runLinksFields(t, "--url", u, "--fields", "href,text")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "links[1]{href,text}:") {
		t.Errorf("--axi columns are not exactly href,text:\n%s", out)
	}
}

func smallLinksPage(t *testing.T, n int) string {
	t.Helper()
	var page strings.Builder
	page.WriteString("<html><body>")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&page, `<p><a href="/%03d">link %d</a></p>`, i, i)
	}
	page.WriteString("</body></html>")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(page.String()))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Defends --max-links as a caller-controlled count bound: lowering and raising
// it must change the actual prompt, not just the result's truncation wording.
func TestExtractLinksMaxLinksControlsRankingPrompt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pageLinks int
		maxLinks  int
	}{
		{name: "lower", pageLinks: 12, maxLinks: 5},
		{name: "raise", pageLinks: 120, maxLinks: 120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, prompts := promptRecorder(t, `{"rankings":[]}`)
			pointExtractRelevantAt(t, model)
			code, out, stderr := runCLI(t, "extract-links", "--url", smallLinksPage(t, tc.pageLinks), "--context", "c", "--max-links", fmt.Sprint(tc.maxLinks), "--json")
			if code != 0 || stderr != "" {
				t.Fatalf("exit %d, stderr %q:\n%s", code, stderr, out)
			}
			sent := prompts()
			if len(sent) != 1 {
				t.Fatalf("model calls = %d, want 1", len(sent))
			}
			if got := strings.Count(sent[0], `"index":`); got != tc.maxLinks {
				t.Errorf("prompt holds %d links, want %d", got, tc.maxLinks)
			}
			var result ExtractLinksResult
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatal(err)
			}
			if result.Total == nil || *result.Total != tc.maxLinks {
				t.Errorf("ranked total = %v, want %d", result.Total, tc.maxLinks)
			}
		})
	}
}

// Defends the 25,000-byte hard bound when --max-links is raised: the prompt
// must contain fewer than N links and the result must name the byte cut.
func TestExtractLinksMaxLinksKeepsPromptByteCap(t *testing.T) {
	model, prompts := promptRecorder(t, `{"rankings":[]}`)
	pointExtractRelevantAt(t, model)
	const maxLinks = 120
	code, out, _ := runCLI(t, "extract-links", "--url", manyLinksPage(t, maxLinks), "--context", "c", "--max-links", fmt.Sprint(maxLinks), "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	sent := prompts()
	if len(sent) != 1 {
		t.Fatalf("model calls = %d, want 1", len(sent))
	}
	if got := strings.Count(sent[0], `"index":`); got >= maxLinks {
		t.Errorf("prompt holds %d links despite the byte cap, want fewer than %d", got, maxLinks)
	}
	var result ExtractLinksResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Truncated, "25000 bytes") {
		t.Errorf("truncation note does not name the byte cut: %q", result.Truncated)
	}
}

// Defends fail-fast validation: bad --max-links values and --max-links without
// --context are usage errors before either the page fetch or a model call.
func TestExtractLinksMaxLinksUsageErrorsDoNoWork(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "zero", args: []string{"--max-links", "0", "--context", "c"}, want: []string{"--max-links"}},
		{name: "without context", args: []string{"--max-links", "5"}, want: []string{"--max-links", "--context"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fetches atomic.Int64
			page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fetches.Add(1)
			}))
			t.Cleanup(page.Close)
			model, prompts := promptRecorder(t, `{"rankings":[]}`)
			pointExtractRelevantAt(t, model)
			args := append([]string{"extract-links", "--url", page.URL, "--plain"}, tc.args...)
			code, out, stderr := runCLI(t, args...)
			if code != 2 {
				t.Errorf("exit = %d, want 2:\n%s", code, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("error does not name %s: %q", want, out)
				}
			}
			if stderr != "" {
				t.Errorf("stderr = %q", stderr)
			}
			if fetches.Load() != 0 || len(prompts()) != 0 {
				t.Errorf("usage error did work: %d fetches, %d model calls", fetches.Load(), len(prompts()))
			}
		})
	}
}

// Defends a blank --context against both of its old outcomes: an empty one was
// ignored and exited 0 with position ranking the caller did not ask for, and a
// whitespace one paid for a model call with no question in it. --max-links
// beside it must not answer with its own "requires --context" error, since the
// caller did pass --context.
func TestExtractLinksBlankContextIsUsageErrorAndDoesNoWork(t *testing.T) {
	const want = "--context needs text to rank links by; drop --context to rank by page position without a model"
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "empty", args: []string{"--context", ""}},
		{name: "spaces", args: []string{"--context", "   "}},
		{name: "tab and newline", args: []string{"--context", "\t\n"}},
		{name: "empty with max-links", args: []string{"--context", "", "--max-links", "5"}},
		{name: "spaces with max-links", args: []string{"--context", "   ", "--max-links", "5"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fetches atomic.Int64
			page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fetches.Add(1)
				_, _ = w.Write([]byte(`<html><body><p><a href="/a">a</a></p></body></html>`))
			}))
			t.Cleanup(page.Close)
			model, prompts := promptRecorder(t, `{"rankings":[]}`)
			pointExtractRelevantAt(t, model)
			args := append([]string{"extract-links", "--url", page.URL, "--plain"}, tc.args...)
			code, out, stderr := runCLI(t, args...)
			if code != 2 {
				t.Errorf("exit = %d, want 2:\n%s", code, out)
			}
			if got := strings.TrimSpace(out); got != "Error: "+want {
				t.Errorf("output = %q, want only the error %q", got, want)
			}
			if stderr != "" {
				t.Errorf("stderr = %q", stderr)
			}
			if fetches.Load() != 0 || len(prompts()) != 0 {
				t.Errorf("usage error did work: %d fetches, %d model calls", fetches.Load(), len(prompts()))
			}
		})
	}
}

// Defends the run without --context: refusing a blank one must not turn the
// flag into a required one, and position ranking must stay free of model calls
// even when a model is configured.
func TestExtractLinksWithoutContextRanksByPositionWithoutAModel(t *testing.T) {
	model, prompts := promptRecorder(t, `{"rankings":[]}`)
	pointExtractRelevantAt(t, model)
	code, out, stderr := runCLI(t, "extract-links", "--url", linksPage(t), "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q:\n%s", code, stderr, out)
	}
	var result ExtractLinksResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Links) != 2 || result.Links[0].Text != "Start here" || result.Links[1].Text != "More" {
		t.Fatalf("links = %+v, want the h1 link then the paragraph link", result.Links)
	}
	for i, want := range []int{100, 40} {
		if got := result.Links[i].ShownScore; got == nil || *got != want {
			t.Errorf("link %d score = %v, want the position score %d", i, got, want)
		}
	}
	if len(prompts()) != 0 || result.Model != "" {
		t.Errorf("a run without --context used a model: %d calls, model %q", len(prompts()), result.Model)
	}
}

// Defends the flag's compatibility default and the truncated AXI next step:
// 250 links exceed the default 100, whose help must offer only a raised count
// bound while leaving the byte cap hard.
func TestExtractLinksMaxLinksDefaultAndAXIHelp(t *testing.T) {
	cmd := newExtractLinksCmd()
	flag := cmd.Flag("max-links")
	if flag == nil {
		t.Fatal("expected --max-links flag")
	}
	if flag.DefValue != "100" {
		t.Errorf("default --max-links = %s, want 100", flag.DefValue)
	}

	model, _ := promptRecorder(t, `{"rankings":[]}`)
	pointExtractRelevantAt(t, model)
	code, out, _ := runCLI(t, "extract-links", "--url", smallLinksPage(t, 250), "--context", "c", "--axi")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	doc, err := goaxi.Decode(strings.NewReader(out))
	if err != nil {
		t.Fatalf("not TOON: %v\n%s", err, out)
	}
	payload := doc.(map[string]any)
	if truncated, _ := payload["truncated"].(string); !strings.Contains(truncated, "100 of 250") {
		t.Errorf("truncation does not name found and ranked counts: %q", truncated)
	}
	help, _ := payload["help"].([]any)
	joined := fmt.Sprint(help...)
	if !strings.Contains(joined, "--max-links 200") {
		t.Errorf("help[] does not name a raised --max-links: %v", help)
	}
	if !strings.Contains(joined, "25000-byte prompt cap still applies") {
		t.Errorf("help[] does not keep the byte cap explicit: %v", help)
	}
}

// Defends the raise step's ceiling: at or above maxLinksCeiling the step must
// be omitted rather than repeat or lower the value the caller gave, and just
// under it the step must name exactly the ceiling. Called directly with
// countBoundCut set, because a page with that many links cannot be served here.
func TestExtractLinksHelpCapsRaiseAtCeiling(t *testing.T) {
	saved := extractLinksMaxLinks
	t.Cleanup(func() { extractLinksMaxLinks = saved })
	result := ExtractLinksResult{
		URL:           "https://example.com",
		Links:         []LinkInfo{{Href: "https://example.com/a"}},
		Truncated:     "cut",
		countBoundCut: true,
	}
	for _, given := range []int{maxLinksCeiling, maxLinksCeiling + 1} {
		extractLinksMaxLinks = given
		if joined := fmt.Sprint(extractLinksHelp(result, nil)); strings.Contains(joined, "--max-links") {
			t.Errorf("--max-links %d: help suggests a raise at or above the ceiling: %s", given, joined)
		}
	}
	extractLinksMaxLinks = maxLinksCeiling - 1
	help := extractLinksHelp(result, nil)
	if last := help[len(help)-1]; !strings.HasSuffix(last, fmt.Sprintf("--max-links %d", maxLinksCeiling)) {
		t.Errorf("--max-links %d: help does not raise to exactly the ceiling %d: %v", maxLinksCeiling-1, maxLinksCeiling, help)
	}
}

// Defends the byte-only truncation next step: raising --max-links cannot help
// when the count bound did not cut, so help[] must not suggest that retry.
func TestExtractLinksMaxLinksHelpOmitsCountRaiseForByteOnlyCut(t *testing.T) {
	var page strings.Builder
	page.WriteString("<html><body>")
	for i := 0; i < 3; i++ {
		fmt.Fprintf(&page, `<a href="/%d/%s">link %d</a>`, i, strings.Repeat("x", 12000), i)
	}
	page.WriteString("</body></html>")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(page.String()))
	}))
	t.Cleanup(srv.Close)

	model, _ := promptRecorder(t, `{"rankings":[]}`)
	pointExtractRelevantAt(t, model)
	code, out, _ := runCLI(t, "extract-links", "--url", srv.URL, "--context", "c", "--axi")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	doc, err := goaxi.Decode(strings.NewReader(out))
	if err != nil {
		t.Fatalf("not TOON: %v\n%s", err, out)
	}
	payload := doc.(map[string]any)
	if truncated, _ := payload["truncated"].(string); !strings.Contains(truncated, "25000 bytes") {
		t.Fatalf("test did not exercise the byte cut: %q", truncated)
	}
	if total := fmt.Sprint(payload["total"]); total != "3" {
		t.Fatalf("found links = %s, want 3 below the default count bound", total)
	}
	help, _ := payload["help"].([]any)
	if joined := fmt.Sprint(help...); strings.Contains(joined, "--max-links") {
		t.Errorf("byte-only cut suggests an ineffective count raise: %v", help)
	}
}

// Defends Epic 35 T1: a zero-link JavaScript shell read by a plain fetch was
// reported as "no links found" with a step sending the agent to
// extract-relevant, which refuses such a page with exit 1. The shell must say
// it may build its links with JavaScript and name --via flaresolverr, still
// exit 0 with total 0; a text page with no links and a page with links must
// keep their message and step unchanged.
func TestExtractLinksJavaScriptShellSuggestsFlareSolverr(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	cases := []struct {
		name     string
		body     string
		total    int
		wantMsg  string
		wantHelp string
		noHelp   string
	}{
		{
			name:     "javascript shell",
			body:     `<html><head><title>App</title><script src="/app.js"></script></head><body><div id="app"></div><script>render()</script></body></html>`,
			wantMsg:  noLinksJSShellMessage,
			wantHelp: "--via flaresolverr",
			noHelp:   "extract-relevant",
		},
		{
			name:     "text page with no links",
			body:     `<html><head><title>Plain</title></head><body><p>Nothing to follow here.</p></body></html>`,
			wantMsg:  noLinksMessage,
			wantHelp: "Read the page text instead: llm-extract extract-relevant --path <url>",
			noHelp:   "flaresolverr",
		},
		{
			name:     "text page with a script and no links",
			body:     `<html><head><title>Plain</title><script>track()</script></head><body><p>Nothing to follow here.</p></body></html>`,
			wantMsg:  noLinksMessage,
			wantHelp: "Read the page text instead: llm-extract extract-relevant --path <url>",
			noHelp:   "flaresolverr",
		},
		{
			name:     "empty page with no script",
			body:     `<html><head><title>Blank</title></head><body><div id="app"></div></body></html>`,
			wantMsg:  noLinksMessage,
			wantHelp: "Read the page text instead: llm-extract extract-relevant --path <url>",
			noHelp:   "flaresolverr",
		},
		{
			name:     "page with links",
			body:     `<html><head><title>Docs</title><script>track()</script></head><body><h1><a href="/top">Top</a></h1></body></html>`,
			total:    1,
			wantHelp: "Read the top link: llm-extract extract-relevant --path <links[0].href>",
			noHelp:   "flaresolverr",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := helpPageServer(t, tc.body)
			withAXI(t)
			cmd := newExtractLinksCmd()
			buf := new(bytes.Buffer)
			cmd.SetOut(buf)
			cmd.SetErr(new(bytes.Buffer))
			cmd.SetArgs([]string{"--url", srv.URL})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("exit is not 0: %v\n%s", err, buf.String())
			}
			doc, err := goaxi.Decode(strings.NewReader(buf.String()))
			if err != nil {
				t.Fatalf("not TOON: %v\n%s", err, buf.String())
			}
			m := doc.(map[string]any)
			if got := fmt.Sprint(m["total"]); got != fmt.Sprint(tc.total) {
				t.Errorf("total = %s, want %d\n%s", got, tc.total, buf.String())
			}
			if got, _ := m["message"].(string); got != tc.wantMsg {
				t.Errorf("message = %q, want %q", got, tc.wantMsg)
			}
			h, _ := m["help"].([]any)
			if len(h) != 1 {
				t.Fatalf("help = %v, want one step", h)
			}
			step := h[0].(string)
			if !strings.Contains(step, tc.wantHelp) || strings.Contains(step, tc.noHelp) {
				t.Errorf("help step = %q, want %q and no %q", step, tc.wantHelp, tc.noHelp)
			}
			if tc.wantMsg == noLinksJSShellMessage && !strings.Contains(step, "FETCH_FLARESOLVERR_URL") {
				t.Errorf("shell help step does not name FETCH_FLARESOLVERR_URL: %q", step)
			}
		})
	}
}

// jsShellPage is a zero-link JavaScript shell: scripts and no readable text.
const jsShellPage = `<html><head><title>App</title><script src="/app.js"></script></head><body><div id="app"></div><script>render()</script></body></html>`

// jsShellForm is one output form of extract-links: its flags, how to decode
// the payload, and the key the message is carried under.
type jsShellForm struct {
	name    string
	args    []string
	asJSON  bool
	plain   bool
	msgKey  string
	wantHlp bool
}

var jsShellForms = []jsShellForm{
	{name: "toon", msgKey: "message", wantHlp: true},
	{name: "toon-min", args: []string{"--min"}, msgKey: "msg", wantHlp: true},
	{name: "json", args: []string{"--json"}, asJSON: true, msgKey: "message"},
	{name: "json-min", args: []string{"--json", "--min"}, asJSON: true, msgKey: "msg"},
	{name: "plain", args: []string{"--plain"}, plain: true},
}

// Defends Epic 35 T2: the JavaScript-shell message reaches every output form
// -- TOON, --json, --plain, and --min as msg -- while the --via flaresolverr
// help[] step appears under --axi only. --json must never carry help[]
// (extract_links.go:141), so a form that dropped the message or leaked the
// step would pass T1's TOON-only test unnoticed.
func TestExtractLinksJavaScriptShellEveryOutputForm(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	srv := helpPageServer(t, jsShellPage)
	for _, f := range jsShellForms {
		t.Run(f.name, func(t *testing.T) {
			args := append([]string{"extract-links", "--url", srv.URL}, f.args...)
			code, out, errOut := runCLI(t, args...)
			if code != 0 {
				t.Fatalf("exit %d, want 0: out=%s err=%s", code, out, errOut)
			}
			if f.plain {
				if !strings.Contains(out, "Total Links: 0\n") || !strings.Contains(out, noLinksJSShellMessage+"\n") {
					t.Errorf("--plain lacks total 0 or the shell message:\n%s", out)
				}
				if strings.Contains(out, "--via flaresolverr") || strings.Contains(out, "help") {
					t.Errorf("--plain carries a help step:\n%s", out)
				}
				return
			}
			doc := schemaDoc(t, out, f.asJSON)
			if got, _ := doc[f.msgKey].(string); got != noLinksJSShellMessage {
				t.Errorf("%s = %q, want %q\n%s", f.msgKey, got, noLinksJSShellMessage, out)
			}
			h, hasHelp := doc["help"].([]any)
			if !f.wantHlp {
				if _, ok := doc["help"]; ok {
					t.Errorf("--json carries help[]: %s", out)
				}
				return
			}
			if !hasHelp || len(h) != 1 {
				t.Fatalf("help = %v, want one step\n%s", doc["help"], out)
			}
			if step, _ := h[0].(string); !strings.Contains(step, "--via flaresolverr") || !strings.Contains(step, "FETCH_FLARESOLVERR_URL") {
				t.Errorf("help step does not name --via flaresolverr and FETCH_FLARESOLVERR_URL: %q", step)
			}
		})
	}
}

// Defends Epic 35 T2: a page the flaresolverr tier already rendered in a
// browser and that still has no links must keep the plain "no links found"
// in every form, with no step suggesting --via flaresolverr: telling the
// agent the page needs a browser, after a browser read it, would mislead.
// Covers both the forced tier and the auto ladder falling through to it.
func TestExtractLinksFlareSolverrReadKeepsPlainNoLinks(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("blocked"))
	}))
	t.Cleanup(blocked.Close)
	for _, route := range []struct {
		name string
		args []string
	}{
		{name: "forced", args: []string{"--via", "flaresolverr"}},
		{name: "auto", args: nil},
	} {
		for _, f := range jsShellForms {
			t.Run(route.name+"/"+f.name, func(t *testing.T) {
				flareHit := false
				flare := flareJSONStub(t, &flareHit, jsShellPage)
				t.Cleanup(flare.Close)
				t.Setenv("FETCH_FLARESOLVERR_URL", flare.URL)
				args := append([]string{"extract-links", "--url", blocked.URL}, route.args...)
				args = append(args, f.args...)
				code, out, errOut := runCLI(t, args...)
				if code != 0 {
					t.Fatalf("exit %d, want 0: out=%s err=%s", code, out, errOut)
				}
				if !flareHit {
					t.Fatalf("the FlareSolverr fake was not hit:\n%s", out)
				}
				if strings.Contains(out, "JavaScript") || strings.Contains(out, "--via flaresolverr") || strings.Contains(out, "FETCH_FLARESOLVERR_URL") {
					t.Errorf("a FlareSolverr read still suggests a browser:\n%s", out)
				}
				if f.plain {
					if !strings.Contains(out, "Total Links: 0\n"+noLinksMessage+"\n") {
						t.Errorf("--plain lacks the plain no-links line:\n%s", out)
					}
					return
				}
				doc := schemaDoc(t, out, f.asJSON)
				if got := doc["tier"]; got != "flaresolverr" {
					t.Errorf("tier = %v, want flaresolverr\n%s", got, out)
				}
				if got, _ := doc[f.msgKey].(string); got != noLinksMessage {
					t.Errorf("%s = %q, want %q\n%s", f.msgKey, got, noLinksMessage, out)
				}
				if _, ok := doc["help"]; ok != f.wantHlp {
					t.Errorf("help present = %v, want %v\n%s", ok, f.wantHlp, out)
				}
			})
		}
	}
}

// Defends Epic 37 T1: extract-links handed every body to the HTML parser, so a
// PDF, an image or JSON read as "no links found" with exit 0 -- a fact about
// the tool passed off as a fact about the page. A body that is not HTML must
// exit 1 naming its content type, keep the tier that fetched it, point to
// fetch --output, and never reach the model under --context. A header-less
// body is sniffed: HTML is read as before, anything else is refused.
func TestExtractLinksRefusesNonHTMLBody(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	const htmlPage = `<html><head><title>Docs</title></head><body><h1><a href="/top">Top</a></h1></body></html>`
	pdf := "%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\n"
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01"
	cases := []struct {
		name        string
		contentType []string // nil sends no Content-Type header at all
		body        string
		wantErr     string // "" means the page is read
	}{
		{name: "pdf", contentType: []string{"application/pdf"}, body: pdf, wantErr: `the body is not HTML: content type "application/pdf"`},
		{name: "png", contentType: []string{"image/png"}, body: png, wantErr: `the body is not HTML: content type "image/png"`},
		// The JSON carries an anchor the HTML parser would find, so a refusal
		// that came after parsing would rank it and call the model.
		{name: "json", contentType: []string{"application/json"}, body: `{"html":"<a href=\"/a\">a</a>"}`, wantErr: `the body is not HTML: content type "application/json"`},
		{name: "header-less pdf", body: pdf, wantErr: `the body is not HTML: content type "none sent; the body reads as application/pdf"`},
		{name: "header-less html", body: htmlPage},
		{name: "html with charset", contentType: []string{"text/html; charset=utf-8"}, body: htmlPage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// nil, not Del: Go's server sniffs a type when the key is absent.
				w.Header()["Content-Type"] = tc.contentType
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(page.Close)
			model, prompts := promptRecorder(t, `{"rankings":[{"index":0,"score":90}]}`)
			pointExtractRelevantAt(t, model)
			for _, ranked := range []bool{false, true} {
				args := []string{"extract-links", "--url", page.URL}
				if ranked {
					args = append(args, "--context", "top")
				}
				code, out, stderr := runCLI(t, args...)
				doc := schemaDoc(t, out, false)
				if got := doc["tier"]; got != "direct" {
					t.Errorf("context=%v: tier = %v, want direct\n%s", ranked, got, out)
				}
				help, _ := doc["help"].([]any)
				if tc.wantErr == "" {
					if code != 0 || stderr != "" {
						t.Fatalf("context=%v: exit %d, stderr %q, want a read page:\n%s", ranked, code, stderr, out)
					}
					if _, ok := doc["error"]; ok {
						t.Errorf("context=%v: an HTML page carries an error:\n%s", ranked, out)
					}
					if got := fmt.Sprint(doc["total"]); got != "1" {
						t.Errorf("context=%v: total = %s, want the page's one link\n%s", ranked, got, out)
					}
					if len(help) != 1 || !strings.Contains(fmt.Sprint(help[0]), "Read the top link") {
						t.Errorf("context=%v: help = %v, want the read-the-top-link step", ranked, help)
					}
					continue
				}
				if code != 1 {
					t.Errorf("context=%v: exit %d, want 1:\n%s", ranked, code, out)
				}
				if got, _ := doc["error"].(string); got != tc.wantErr {
					t.Errorf("context=%v: error = %q, want %q", ranked, got, tc.wantErr)
				}
				if _, ok := doc["total"]; ok {
					t.Errorf("context=%v: a refused body carries a total, as if it were read:\n%s", ranked, out)
				}
				if _, ok := doc["links"]; ok {
					t.Errorf("context=%v: a refused body carries links:\n%s", ranked, out)
				}
				want := []any{"Save the body to a file instead: llm-extract fetch <url> --output <file>", "Run 'llm-extract extract-links --help' for usage"}
				if fmt.Sprint(help) != fmt.Sprint(want) {
					t.Errorf("context=%v: help = %q, want %q", ranked, help, want)
				}
			}
			if tc.wantErr != "" && len(prompts()) != 0 {
				t.Errorf("a refused body reached the model: %d calls", len(prompts()))
			}
			if tc.wantErr == "" && len(prompts()) != 1 {
				t.Errorf("an HTML page with --context made %d model calls, want 1", len(prompts()))
			}
		})
	}
}

// serveTyped serves body with contentType, or with no Content-Type header at
// all when contentType is nil.
func serveTyped(t *testing.T, contentType []string, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// nil, not Del: Go's server sniffs a type when the key is absent.
		w.Header()["Content-Type"] = contentType
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Defends Epic 37 T2: the not-HTML refusal reaches every output form. TOON
// and --min carry it (as e under --min) with the tier and the fetch --output
// help[] step; --json and --json --min carry it with the tier and no help[];
// --plain prints the ERROR line alone. T1's test reads TOON only, so a form
// that dropped the message, the tier or the step, or printed a link count as
// if the body were read, would pass it unnoticed. --plain carries no tier for
// any result, so it is checked for the message alone.
func TestExtractLinksNonHTMLRefusalEveryOutputForm(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	bodies := []struct {
		name        string
		contentType []string
		body        string
		named       string
	}{
		{name: "pdf", contentType: []string{"application/pdf"}, body: "%PDF-1.4\n1 0 obj\n", named: "application/pdf"},
		{name: "json", contentType: []string{"application/json"}, body: `{"html":"<a href=\"/a\">a</a>"}`, named: "application/json"},
		{name: "header-less pdf", body: "%PDF-1.4\n1 0 obj\n", named: "none sent; the body reads as application/pdf"},
	}
	const step = "Save the body to a file instead: llm-extract fetch <url> --output <file>"
	for _, b := range bodies {
		for _, f := range jsShellForms {
			t.Run(b.name+"/"+f.name, func(t *testing.T) {
				url := serveTyped(t, b.contentType, b.body)
				wantErr := fmt.Sprintf("the body is not HTML: content type %q", b.named)
				args := append([]string{"extract-links", "--url", url}, f.args...)
				code, out, _ := runCLI(t, args...)
				if code != 1 {
					t.Errorf("exit %d, want 1:\n%s", code, out)
				}
				if f.plain {
					if out != "ERROR: "+wantErr+"\n" {
						t.Errorf("--plain = %q, want only the ERROR line", out)
					}
					return
				}
				errKey := "error"
				if f.msgKey == "msg" {
					errKey = "e"
				}
				doc := schemaDoc(t, out, f.asJSON)
				if got := doc[errKey]; got != wantErr {
					t.Errorf("%s = %v, want %q\n%s", errKey, got, wantErr, out)
				}
				if got := doc["tier"]; got != "direct" {
					t.Errorf("tier = %v, want direct on the refused read\n%s", got, out)
				}
				for _, k := range []string{"total", "n", "links", "l", "message", "msg"} {
					if _, ok := doc[k]; ok {
						t.Errorf("a refused body carries %s, as if it were read:\n%s", k, out)
					}
				}
				h, hasHelp := doc["help"].([]any)
				if !f.wantHlp {
					if _, ok := doc["help"]; ok {
						t.Errorf("--json carries help[]: %s", out)
					}
					return
				}
				if !hasHelp || len(h) == 0 || h[0] != step {
					t.Errorf("help = %v, want %q first\n%s", doc["help"], step, out)
				}
			})
		}
	}
}

// Defends Epic 37 T2: the refusal must not catch an HTML page that has no
// links. With or without a Content-Type header it is read as before in every
// output form: exit 0, total 0, "no links found", the tier, and the
// read-the-page-text step where help[] belongs.
func TestExtractLinksHTMLWithNoLinksEveryOutputForm(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	const page = `<html><head><title>Plain</title></head><body><p>Nothing to follow here.</p></body></html>`
	const step = "Read the page text instead: llm-extract extract-relevant --path <url> --context '<what you need>'"
	for _, ct := range []struct {
		name        string
		contentType []string
	}{
		{name: "text/html", contentType: []string{"text/html; charset=utf-8"}},
		{name: "header-less", contentType: nil},
	} {
		for _, f := range jsShellForms {
			t.Run(ct.name+"/"+f.name, func(t *testing.T) {
				url := serveTyped(t, ct.contentType, page)
				args := append([]string{"extract-links", "--url", url}, f.args...)
				code, out, errOut := runCLI(t, args...)
				if code != 0 {
					t.Fatalf("exit %d, want 0: out=%s err=%s", code, out, errOut)
				}
				if strings.Contains(out, "not HTML") {
					t.Errorf("an HTML page was refused:\n%s", out)
				}
				if f.plain {
					if !strings.Contains(out, "Total Links: 0\n"+noLinksMessage+"\n") {
						t.Errorf("--plain lacks the no-links lines:\n%s", out)
					}
					return
				}
				doc := schemaDoc(t, out, f.asJSON)
				if got, _ := doc[f.msgKey].(string); got != noLinksMessage {
					t.Errorf("%s = %q, want %q\n%s", f.msgKey, got, noLinksMessage, out)
				}
				totalKey := "total"
				if f.msgKey == "msg" {
					totalKey = "n"
				}
				if got := fmt.Sprint(doc[totalKey]); got != "0" {
					t.Errorf("%s = %s, want 0\n%s", totalKey, got, out)
				}
				if got := doc["tier"]; got != "direct" {
					t.Errorf("tier = %v, want direct\n%s", got, out)
				}
				h, hasHelp := doc["help"].([]any)
				if !f.wantHlp {
					if _, ok := doc["help"]; ok {
						t.Errorf("--json carries help[]: %s", out)
					}
					return
				}
				if !hasHelp || len(h) != 1 || h[0] != step {
					t.Errorf("help = %v, want [%q]\n%s", doc["help"], step, out)
				}
			})
		}
	}
}

// linksRetriesIn reads retries from an extract-links run's stdout in the given
// form: the number, or "" when the form carries none. plain is the
// "Retries: N" part of the model line, or a line of its own when the call
// failed and no model line is printed.
func linksRetriesIn(t *testing.T, out string, f jsShellForm) string {
	t.Helper()
	if f.plain {
		for _, line := range strings.Split(out, "\n") {
			if _, n, ok := strings.Cut(line, "Retries: "); ok && !strings.HasPrefix(line, "    ") {
				return n
			}
		}
		return ""
	}
	key := "retries"
	if f.msgKey == "msg" {
		key = "rt"
	}
	doc := schemaDoc(t, out, f.asJSON)
	if _, ok := doc[key]; !ok {
		return ""
	}
	return docNumber(doc, key)
}

// linksBytesSentIn reads bytes_sent (bs under --min) from a run's stdout, or
// "" when the form carries none.
func linksBytesSentIn(t *testing.T, out string, f jsShellForm) string {
	t.Helper()
	if f.plain {
		for _, line := range strings.Split(out, "\n") {
			if _, rest, ok := strings.Cut(line, "Bytes sent: "); ok {
				n, _, _ := strings.Cut(rest, " ")
				return n
			}
		}
		return ""
	}
	key := "bytes_sent"
	if f.msgKey == "msg" {
		key = "bs"
	}
	doc := schemaDoc(t, out, f.asJSON)
	if _, ok := doc[key]; !ok {
		return ""
	}
	return docNumber(doc, key)
}

// rankingReply answers every ranking prompt with a ranking of link 0.
func rankingReply(string) (string, int) {
	return `{"rankings":[{"index":0,"score":90}]}`, http.StatusOK
}

// Defends epic 39 T4: a --context ranking call the client retried says how
// many requests were sent beyond the first, in every output form, and the
// retried request does not add its prompt to bytes_sent a second time. A 429
// the client retried silently cost a request no output named.
func TestExtractLinksReportsRetries(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	for _, f := range jsShellForms {
		t.Run(f.name, func(t *testing.T) {
			page := smallLinksPage(t, 3)
			limit := rateLimitOnce()
			rec := newMapRecorder(t, func(user string) (string, int) {
				if _, status := limit(user); status != http.StatusOK {
					return "", status
				}
				return rankingReply(user)
			})
			args := append([]string{"extract-links", "--url", page, "--context", "c"}, f.args...)
			code, out, _ := runCLI(t, args...)
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			if rec.calls.Load() != 2 {
				t.Fatalf("%d requests, want 2", rec.calls.Load())
			}
			if got := linksRetriesIn(t, out, f); got != "1" {
				t.Errorf("retries = %q, want 1:\n%s", got, out)
			}
			// One prompt was answered; the refused one is not in bytes_sent.
			if got, want := linksBytesSentIn(t, out, f), fmt.Sprint(rec.bytes.Load()); got != want {
				t.Errorf("bytes_sent = %q, want %s (one prompt):\n%s", got, want, out)
			}
		})
	}
}

// Defends epic 39 T4: retries is absent, not 0, when no ranking request was
// retried, and when no request was written at all, so a run claims no retry
// it did not make. A failed ranking call whose retried requests reached the
// model still names them: they cost.
func TestExtractLinksRetriesAbsentWithoutARetry(t *testing.T) {
	t.Setenv("FETCH_PROXY_URL", "")
	t.Setenv("FETCH_FLARESOLVERR_URL", "")
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	cases := []struct {
		name  string
		setup func(t *testing.T)
		code  int
		want  string
	}{
		{"no retry", func(t *testing.T) { newMapRecorder(t, rankingReply) }, 0, ""},
		{"no request written", func(t *testing.T) {
			pointExtractRelevantAt(t, closed)
			noRetryDelay(t)
		}, 1, ""},
		// The first request and three retries, all refused.
		{"failed after retries", func(t *testing.T) { failingLLM(t, http.StatusTooManyRequests) }, 1, "3"},
	}
	for _, tc := range cases {
		for _, f := range jsShellForms {
			t.Run(tc.name+"/"+f.name, func(t *testing.T) {
				page := smallLinksPage(t, 3)
				tc.setup(t)
				args := append([]string{"extract-links", "--url", page, "--context", "c"}, f.args...)
				code, out, _ := runCLI(t, args...)
				if code != tc.code {
					t.Fatalf("exit %d, want %d:\n%s", code, tc.code, out)
				}
				if got := linksRetriesIn(t, out, f); got != tc.want {
					t.Errorf("retries = %q, want %q:\n%s", got, tc.want, out)
				}
			})
		}
	}
}
