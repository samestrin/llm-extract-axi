package commands

import (
	"fmt"
	"strings"
	"testing"
)

// The article block a paywalled news page carries: the full text the
// visible page does not show, sent as one line with its paragraphs glued.
const (
	artHeadline  = "Seagrass recovery outpaces harbour forecast"
	artAuthor    = "Mara Okonkwo"
	artPublished = "2026-03-04T09:00:00Z"
	artGlued     = "The survey covered the whole inner harbour.Divers counted twice the meadow area of 2021."
	artRestored  = "The survey covered the whole inner harbour.\n\nDivers counted twice the meadow area of 2021."
)

func articleLD(free string) string {
	return `<script type="application/ld+json">{"@context":"https://schema.org","@type":"NewsArticle",` +
		`"headline":"` + artHeadline + `","author":{"@type":"Person","name":"` + artAuthor + `"},` +
		`"datePublished":"` + artPublished + `","isAccessibleForFree":` + free + `,` +
		`"articleBody":"` + artGlued + `"}</script>`
}

// withLD puts a JSON-LD block into a fixture's head.
func withLD(t *testing.T, page []byte, block string) []byte {
	t.Helper()
	s := string(page)
	if !strings.Contains(s, "</head>") {
		t.Fatal("fixture has no </head>")
	}
	return []byte(strings.Replace(s, "</head>", block+"</head>", 1))
}

// Defends the --format article default: the body is the visible main
// content (the same Markdown --format markdown gives), never the metadata
// body, and the envelope adds what the page's JSON-LD says: source visible,
// free, published, metadata_body_bytes, and the headline and author as
// title and byline. Printing the hidden full text by default, or dropping
// the paywall flag, turns a cell red.
func TestFetchArticleDefaultIsVisibleText(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	p := serveMarkdownPage(t, "text/html; charset=utf-8", withLD(t, readFixture(t, mdFixture), articleLD("false")))
	md := wantMarkdown(t, p)
	for _, asJSON := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", asJSON), func(t *testing.T) {
			args := []string{"fetch", p.url, "--format", "article", "--full"}
			if asJSON {
				args = append(args, "--json")
			}
			code, stdout, stderr := runCLI(t, args...)
			if code != 0 {
				t.Fatalf("exit %d; stdout=%q stderr=%q", code, stdout, stderr)
			}
			doc := decodeFetchDoc(t, stdout, asJSON)
			if doc["format"] != "article" || doc["source"] != "visible" {
				t.Errorf("format=%v source=%v, want article/visible", doc["format"], doc["source"])
			}
			if doc["body"] != md {
				t.Errorf("body is not the visible Markdown:\n%v", doc["body"])
			}
			if strings.Contains(fmt.Sprint(doc["body"]), "Divers counted") {
				t.Errorf("metadata body leaked into the default body")
			}
			if fmt.Sprint(doc["free"]) != "false" || doc["published"] != artPublished {
				t.Errorf("free=%v published=%v", doc["free"], doc["published"])
			}
			if docNumber(doc, "metadata_body_bytes") != fmt.Sprint(len(artRestored)) {
				t.Errorf("metadata_body_bytes = %v, want %d", doc["metadata_body_bytes"], len(artRestored))
			}
			if doc["title"] != artHeadline || doc["byline"] != artAuthor {
				t.Errorf("title=%v byline=%v", doc["title"], doc["byline"])
			}
			if docNumber(doc, "bytes") != fmt.Sprint(len(md)) || docNumber(doc, "source_bytes") != fmt.Sprint(len(p.html)) {
				t.Errorf("bytes=%v source_bytes=%v", doc["bytes"], doc["source_bytes"])
			}
		})
	}
}

// Defends --metadata-body: the body becomes the JSON-LD articleBody with its
// paragraphs restored, source says metadata, and bytes sizes that body.
func TestFetchArticleMetadataBody(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	p := serveMarkdownPage(t, "text/html", withLD(t, readFixture(t, mdFixture), articleLD("false")))
	code, stdout, stderr := runCLI(t, "fetch", p.url, "--format", "article", "--metadata-body", "--json")
	if code != 0 {
		t.Fatalf("exit %d; stdout=%q stderr=%q", code, stdout, stderr)
	}
	doc := decodeFetchDoc(t, stdout, true)
	if doc["body"] != artRestored || doc["source"] != "metadata" {
		t.Errorf("body=%q source=%v", doc["body"], doc["source"])
	}
	if docNumber(doc, "bytes") != fmt.Sprint(len(artRestored)) {
		t.Errorf("bytes = %v, want %d", doc["bytes"], len(artRestored))
	}
}

// Defends the fallbacks: a page with no visible main content but a
// metadata body is an error by default whose help[] names --metadata-body,
// and succeeds with it; a page with no JSON-LD under --metadata-body falls
// back to the visible text and says so in source.
func TestFetchArticleFallbacks(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	empty := serveMarkdownPage(t, "text/html", withLD(t, readFixture(t, "../readable/testdata/no-article-login.html"), articleLD(`"False"`)))
	code, doc, out := runDoc(t, "fetch", empty.url, "--format", "article")
	if code != 1 || doc["error"] != true || !strings.Contains(fmt.Sprint(doc["message"]), "no main content") {
		t.Fatalf("exit %d, want a no-main-content error:\n%s", code, out)
	}
	if !strings.Contains(fmt.Sprint(doc["help"]), "--metadata-body") {
		t.Errorf("help[] does not name --metadata-body:\n%s", out)
	}
	code, stdout, stderr := runCLI(t, "fetch", empty.url, "--format", "article", "--metadata-body", "--json")
	if code != 0 {
		t.Fatalf("exit %d; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if d := decodeFetchDoc(t, stdout, true); d["body"] != artRestored || fmt.Sprint(d["free"]) != "false" {
		t.Errorf("body=%q free=%v", d["body"], d["free"])
	}

	plain := serveMarkdownPage(t, "text/html", readFixture(t, mdFixture))
	code, stdout, stderr = runCLI(t, "fetch", plain.url, "--format", "article", "--metadata-body", "--full", "--json")
	if code != 0 {
		t.Fatalf("exit %d; stdout=%q stderr=%q", code, stdout, stderr)
	}
	d := decodeFetchDoc(t, stdout, true)
	if d["source"] != "visible" || d["body"] != wantMarkdown(t, plain) || d["title"] != mdTitle {
		t.Errorf("no-metadata fallback: source=%v title=%v", d["source"], d["title"])
	}
	for _, k := range []string{"free", "published", "metadata_body_bytes"} {
		if _, ok := d[k]; ok {
			t.Errorf("page without JSON-LD carries %s: %v", k, d[k])
		}
	}
}

// Defends the article fields staying out of other formats, and the flag
// checks: --metadata-body without --format article is a usage error refused
// before any request; a page that is not HTML is an exit-1 error whose help
// names --format article, not markdown.
func TestFetchArticleFlagsAndScope(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	p := serveMarkdownPage(t, "text/html", withLD(t, readFixture(t, mdFixture), articleLD("true")))
	for _, format := range []string{"raw", "markdown"} {
		code, stdout, _ := runCLI(t, "fetch", p.url, "--format", format, "--json")
		if code != 0 {
			t.Fatalf("%s exit %d", format, code)
		}
		d := decodeFetchDoc(t, stdout, true)
		for _, k := range []string{"source", "free", "published", "metadata_body_bytes"} {
			if _, ok := d[k]; ok {
				t.Errorf("%s result carries %s", format, k)
			}
		}
	}
	before := p.hits.Load()
	for _, args := range [][]string{
		{"--metadata-body"},
		{"--format", "markdown", "--metadata-body"},
		{"--format", "Article"},
	} {
		code, _, out := runDoc(t, append([]string{"fetch", p.url}, args...)...)
		if code != 2 {
			t.Errorf("%v exited %d, want 2:\n%s", args, code, out)
		}
	}
	if n := p.hits.Load() - before; n != 0 {
		t.Errorf("%d request(s) sent for refused invocations", n)
	}

	j := serveMarkdownPage(t, "application/json", []byte(`{"a":1}`))
	code, doc, out := runDoc(t, "fetch", j.url, "--format", "article")
	if code != 1 || !strings.Contains(fmt.Sprint(doc["message"]), "--format article") {
		t.Errorf("exit %d, want 1 naming --format article:\n%s", code, out)
	}
	if !strings.Contains(fmt.Sprint(doc["help"]), "without --format article") {
		t.Errorf("help[] does not point at plain fetch:\n%s", out)
	}
}

// Defends the --fields names this format adds: under --format article they
// select like any field, and under --format markdown a selection of only
// them exits 1 with the reason each one is absent.
func TestFetchArticleFields(t *testing.T) {
	t.Setenv("FETCH_MAX_RETRIES", "0")
	p := serveMarkdownPage(t, "text/html", withLD(t, readFixture(t, mdFixture), articleLD("false")))
	code, stdout, stderr := runCLI(t, "fetch", p.url, "--format", "article", "--json", "--fields", "source,metadata_body_bytes")
	if code != 0 {
		t.Fatalf("exit %d; stderr=%q", code, stderr)
	}
	d := decodeFetchDoc(t, stdout, true)
	if d["source"] != "visible" || d["metadata_body_bytes"] == nil || len(d) != 2 {
		t.Errorf("article --fields gave %v, want only source and metadata_body_bytes", d)
	}
	code, doc, out := runDoc(t, "fetch", p.url, "--format", "markdown", "--fields", "source,free")
	if code != 1 {
		t.Fatalf("markdown --fields source,free exited %d, want 1:\n%s", code, out)
	}
	for _, why := range []string{fetchArticleOnly, fetchArticleMeta} {
		if !strings.Contains(fmt.Sprint(doc), why) {
			t.Errorf("error does not say %q:\n%s", why, out)
		}
	}
}
