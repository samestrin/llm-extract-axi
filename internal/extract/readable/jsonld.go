package readable

import (
	"encoding/json"
	"io"
	"mime"
	"strings"
	"unicode"

	"github.com/go-shiori/dom"
	"golang.org/x/net/html"
)

// Metadata is what a page says about its article in schema.org JSON-LD. It
// is the publisher's own claim, not what the page shows: Body can hold the
// full text of an article whose visible page is only a teaser.
type Metadata struct {
	Headline  string
	Authors   []string
	Published string
	// Free is isAccessibleForFree; nil when the page does not say.
	Free *bool
	// Body is articleBody. A body sent as one line with its paragraphs glued
	// together has them split again (see restoreParagraphs).
	Body string
}

// ArticleMetadata reads the schema.org article block from a page's JSON-LD.
// It looks through every application/ld+json script, top-level arrays and
// @graph lists included, for an object whose @type is an Article (any type
// ending in Article) or a BlogPosting. The first such object with a body
// wins; without one, the first article object. A block that is not valid
// JSON is skipped. ok is false when the page has no article block. The page
// is decoded by its declared charset, as Extract decodes it.
func ArticleMetadata(r io.Reader) (m Metadata, ok bool) {
	return articleMetadata(r, dom.Parse)
}

// ArticleMetadataUTF8 reads article metadata from a page already decoded to
// UTF-8 by its caller.
func ArticleMetadataUTF8(r io.Reader) (m Metadata, ok bool) {
	return articleMetadata(r, dom.FastParse)
}

func articleMetadata(r io.Reader, parse func(io.Reader) (*html.Node, error)) (m Metadata, ok bool) {
	doc, err := parse(r)
	if err != nil {
		return Metadata{}, false
	}
	var first map[string]any
	for _, raw := range ldScripts(doc) {
		var v any
		if json.Unmarshal([]byte(raw), &v) != nil {
			continue
		}
		for _, obj := range ldObjects(v) {
			if !isArticleType(obj["@type"]) {
				continue
			}
			if first == nil {
				first = obj
			}
			if strings.TrimSpace(str(obj["articleBody"])) != "" {
				return toMetadata(obj), true
			}
		}
	}
	if first == nil {
		return Metadata{}, false
	}
	return toMetadata(first), true
}

// ldScripts returns the text of every JSON-LD script in the document.
func ldScripts(n *html.Node) []string {
	var out []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "script" {
			for _, a := range n.Attr {
				if a.Key != "type" {
					continue
				}
				if mt, _, err := mime.ParseMediaType(a.Val); err == nil && mt == "application/ld+json" && n.FirstChild != nil {
					out = append(out, n.FirstChild.Data)
				}
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return out
}

// ldObjects flattens a JSON-LD value into its objects: the value itself, the
// items of an array, and the items of an @graph.
func ldObjects(v any) []map[string]any {
	switch t := v.(type) {
	case []any:
		var out []map[string]any
		for _, item := range t {
			out = append(out, ldObjects(item)...)
		}
		return out
	case map[string]any:
		out := []map[string]any{t}
		if g, ok := t["@graph"]; ok {
			out = append(out, ldObjects(g)...)
		}
		return out
	}
	return nil
}

func isArticleType(v any) bool {
	var types []any
	switch t := v.(type) {
	case string:
		types = []any{t}
	case []any:
		types = t
	}
	for _, x := range types {
		s := str(x)
		if strings.HasSuffix(s, "Article") || strings.HasSuffix(s, "BlogPosting") {
			return true
		}
	}
	return false
}

func toMetadata(obj map[string]any) Metadata {
	m := Metadata{
		Headline:  strings.TrimSpace(str(obj["headline"])),
		Authors:   authors(obj["author"]),
		Published: strings.TrimSpace(str(obj["datePublished"])),
		Body:      strings.TrimSpace(str(obj["articleBody"])),
	}
	switch f := obj["isAccessibleForFree"].(type) {
	case bool:
		m.Free = &f
	case string:
		switch strings.ToLower(strings.TrimSpace(f)) {
		case "true":
			m.Free = new(bool)
			*m.Free = true
		case "false":
			m.Free = new(bool)
		}
	}
	if m.Body != "" && !strings.Contains(m.Body, "\n") {
		m.Body = restoreParagraphs(m.Body)
	}
	return m
}

// authors reads an author given as a name, an object with a name, or an
// array of either.
func authors(v any) []string {
	var out []string
	switch t := v.(type) {
	case string:
		if s := strings.TrimSpace(t); s != "" {
			out = append(out, s)
		}
	case map[string]any:
		out = append(out, authors(t["name"])...)
	case []any:
		for _, item := range t {
			out = append(out, authors(item)...)
		}
	}
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// restoreParagraphs splits a one-line body where paragraphs were glued
// together with no space: a sentence end (a run of . ! or ?, after a
// lowercase letter or a digit, with any closing quotes or bracket) directly
// followed by a capital letter or an opening quote. A real sentence break has
// a space, and "U.S." or "3.5" never match, so only the glue points split. A
// straight quote closes the sentence only while one is open (an odd count
// so far); otherwise it opens the next paragraph.
func restoreParagraphs(s string) string {
	rs := []rune(s)
	var b strings.Builder
	open := false
	for i := 0; i < len(rs); i++ {
		b.WriteRune(rs[i])
		if rs[i] == '"' {
			open = !open
		}
		if !strings.ContainsRune(".!?", rs[i]) || i == 0 {
			continue
		}
		k := i - 1
		for k > 0 && strings.ContainsRune(".!?", rs[k]) {
			k--
		}
		if !unicode.IsLower(rs[k]) && !unicode.IsDigit(rs[k]) {
			continue
		}
		j := i + 1
		closed := open
		for j < len(rs) && strings.ContainsRune("”\"’)", rs[j]) {
			if rs[j] == '"' {
				if !closed {
					break
				}
				closed = false
			}
			j++
		}
		if j >= len(rs) || (!unicode.IsUpper(rs[j]) && !strings.ContainsRune("“\"‘", rs[j])) {
			continue
		}
		b.WriteString(string(rs[i+1 : j]))
		b.WriteString("\n\n")
		open = closed
		i = j - 1
	}
	return b.String()
}
