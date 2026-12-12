package readable

import (
	"strings"
	"testing"
)

// page wraps JSON-LD blocks in a minimal HTML page.
func ldPage(blocks ...string) string {
	var b strings.Builder
	b.WriteString("<html><head><title>t</title>")
	for _, s := range blocks {
		b.WriteString(`<script type="application/ld+json">` + s + `</script>`)
	}
	b.WriteString("</head><body><p>visible</p></body></html>")
	return b.String()
}

// Defends the article metadata read: headline, every author form, the
// publish date, isAccessibleForFree as a bool or a string, and the body.
// Dropping an author form, misreading "False" as free, or losing the body
// turns a case red.
func TestArticleMetadataFields(t *testing.T) {
	cases := []struct {
		name    string
		block   string
		authors []string
		free    *bool
	}{
		{"author object, bool false", `{"@type":"NewsArticle","headline":"H","author":{"@type":"Person","name":"Ann Lee"},"datePublished":"2026-12-10","isAccessibleForFree":false,"articleBody":"Body text."}`, []string{"Ann Lee"}, ptr(false)},
		{"author string, string True", `{"@type":"Article","headline":"H","author":"Ann Lee","datePublished":"2026-12-10","isAccessibleForFree":"True","articleBody":"Body text."}`, []string{"Ann Lee"}, ptr(true)},
		{"author array, no free flag", `{"@type":["BlogPosting"],"headline":"H","author":[{"name":"Ann Lee"},"Bo Chan"],"datePublished":"2026-12-10","articleBody":"Body text."}`, []string{"Ann Lee", "Bo Chan"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, ok := ArticleMetadata(strings.NewReader(ldPage(c.block)))
			if !ok {
				t.Fatal("no article metadata found")
			}
			if m.Headline != "H" || m.Published != "2026-12-10" || m.Body != "Body text." {
				t.Errorf("got %+v", m)
			}
			if strings.Join(m.Authors, "|") != strings.Join(c.authors, "|") {
				t.Errorf("authors = %q, want %q", m.Authors, c.authors)
			}
			if (m.Free == nil) != (c.free == nil) || (m.Free != nil && *m.Free != *c.free) {
				t.Errorf("free = %v, want %v", deref(m.Free), deref(c.free))
			}
		})
	}
}

// Defends finding the article among other blocks: an @graph, a top-level
// array, a non-article block first, and two article blocks where only the
// second has a body. Reading only the first block, or ignoring @graph and
// arrays, finds nothing or the wrong headline.
func TestArticleMetadataFindsArticleBlock(t *testing.T) {
	org := `{"@type":"Organization","name":"Paper"}`
	cases := map[string]string{
		"graph":          `{"@context":"https://schema.org","@graph":[` + org + `,{"@type":"NewsArticle","headline":"Found","articleBody":"B."}]}`,
		"array":          `[` + org + `,{"@type":"ReportageNewsArticle","headline":"Found","articleBody":"B."}]`,
		"second block":   org + `</script><script type="application/ld+json">{"@type":"Article","headline":"Found","articleBody":"B."}`,
		"body preferred": `{"@type":"Article","headline":"Stub"}</script><script type="application/ld+json">{"@type":"Article","headline":"Found","articleBody":"B."}`,
	}
	for name, block := range cases {
		t.Run(name, func(t *testing.T) {
			m, ok := ArticleMetadata(strings.NewReader(ldPage(block)))
			if !ok || m.Headline != "Found" || m.Body != "B." {
				t.Errorf("ok=%v got %+v", ok, m)
			}
		})
	}
}

// Defends a page with no article metadata, or a broken block: it reports
// none, never a zero Metadata passed off as found, and a bad block does not
// hide a good one after it.
func TestArticleMetadataNoneOrBroken(t *testing.T) {
	if _, ok := ArticleMetadata(strings.NewReader(ldPage())); ok {
		t.Error("a page with no JSON-LD reported article metadata")
	}
	if _, ok := ArticleMetadata(strings.NewReader(ldPage(`{"@type":"Organization","name":"x"}`))); ok {
		t.Error("an Organization block reported article metadata")
	}
	m, ok := ArticleMetadata(strings.NewReader(ldPage(`{not json`, `{"@type":"Article","headline":"Ok","articleBody":"B."}`)))
	if !ok || m.Headline != "Ok" {
		t.Errorf("a broken block hid the good one: ok=%v %+v", ok, m)
	}
}

// Defends the paragraph restore: a body with no newlines whose paragraphs
// were glued together ("...past.Just to...") is split where a sentence ends
// right before a capital letter or an opening quote, but not inside "U.S."
// or "3.5", and a body that already has newlines is left as it is.
func TestArticleMetadataRestoresParagraphs(t *testing.T) {
	glued := `He spoke in the U.S. Senate on 3.5 percent growth.Just to be clear, it was big!“Yes,” he said.” Then more.Over Black Friday sales rose.`
	m, _ := ArticleMetadata(strings.NewReader(ldPage(`{"@type":"Article","articleBody":` + jsonString(glued) + `}`)))
	want := "He spoke in the U.S. Senate on 3.5 percent growth.\n\nJust to be clear, it was big!\n\n“Yes,” he said.” Then more.\n\nOver Black Friday sales rose."
	if m.Body != want {
		t.Errorf("body =\n%q\nwant\n%q", m.Body, want)
	}
	kept := "First line.Second\nthird."
	m, _ = ArticleMetadata(strings.NewReader(ldPage(`{"@type":"Article","articleBody":` + jsonString(kept) + `}`)))
	if m.Body != kept {
		t.Errorf("a body with newlines was changed: %q", m.Body)
	}
}

// Defends the glue points restoreParagraphs must not miss or misplace: a
// run of stops ("?!", "...") splits after the last one, and a straight
// quote after a stop closes the sentence only when a quote is open;
// otherwise it opens the next paragraph.
func TestRestoreParagraphsRunsAndStraightQuotes(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`Really?!Then he left.`, "Really?!\n\nThen he left."},
		{`He trailed off...Then he left.`, "He trailed off...\n\nThen he left."},
		{`The meadow grew."Divers counted twice."`, "The meadow grew.\n\n\"Divers counted twice.\""},
		{`She said "stop."Then he left.`, "She said \"stop.\"\n\nThen he left."},
		{`In the U.S.Senate.`, `In the U.S.Senate.`},
	} {
		if got := restoreParagraphs(c.in); got != c.want {
			t.Errorf("restoreParagraphs(%q) =\n%q\nwant\n%q", c.in, got, c.want)
		}
	}
}

func ptr(b bool) *bool { return &b }

func deref(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}

func jsonString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}
