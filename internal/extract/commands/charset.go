package commands

import (
	"bytes"
	"errors"
	"fmt"
	"mime"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"

	"github.com/samestrin/llm-extract-axi/v2/internal/support/fetch"
)

const (
	charsetPrescanBytes = 1024
	unknownCharsetHelp  = "Save the body as received: llm-extract fetch <url> --output <file>"
)

type unknownCharsetError struct {
	label string
	where string
	tier  fetch.Tier
}

func (e *unknownCharsetError) Error() string {
	return fmt.Sprintf("%s tier: unknown charset %q declared in %s", e.tier, e.label, e.where)
}

func isUnknownCharset(err error) bool {
	var unknown *unknownCharsetError
	return errors.As(err, &unknown)
}

// fetchedBodyUTF8 decodes a fetched text or HTML body from its declared
// charset. Other content types keep their bytes for the caller's content-type
// refusal. A missing declaration means no conversion; an unknown one is an
// error rather than a guess. FlareSolverr returns a Go string, so its body is
// already UTF-8.
func fetchedBodyUTF8(res *fetch.Result) ([]byte, error) {
	if !isTextType(res.ContentType) {
		return res.Body, nil
	}
	label, where := declaredCharset(res.ContentType, res.Body)
	if label == "" {
		return res.Body, nil
	}
	enc, name := charset.Lookup(label)
	if enc == nil {
		return nil, &unknownCharsetError{label: label, where: where, tier: res.Tier}
	}
	if name == "utf-8" || res.Tier == fetch.TierFlareSolverr {
		return res.Body, nil
	}
	body, err := enc.NewDecoder().Bytes(res.Body)
	if err != nil {
		return nil, fmt.Errorf("%s tier: cannot decode charset %q declared in %s: %w", res.Tier, label, where, err)
	}
	return body, nil
}

func declaredCharset(contentType string, body []byte) (label, where string) {
	if _, params, err := mime.ParseMediaType(contentType); err == nil {
		if label := params["charset"]; label != "" {
			return label, "Content-Type header"
		}
	}
	if len(body) > charsetPrescanBytes {
		body = body[:charsetPrescanBytes]
	}
	if label := metaCharset(body); label != "" {
		return label, "<meta>"
	}
	return "", ""
}

func metaCharset(body []byte) string {
	tokens := html.NewTokenizer(bytes.NewReader(body))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return ""
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := tokens.TagName()
			if !strings.EqualFold(string(name), "meta") {
				continue
			}
			var label, httpEquiv, content string
			for hasAttr {
				var key, value []byte
				key, value, hasAttr = tokens.TagAttr()
				switch strings.ToLower(string(key)) {
				case "charset":
					label = string(value)
				case "http-equiv":
					httpEquiv = string(value)
				case "content":
					content = string(value)
				}
			}
			if label != "" {
				return label
			}
			if strings.EqualFold(strings.TrimSpace(httpEquiv), "content-type") {
				if _, params, err := mime.ParseMediaType(content); err == nil && params["charset"] != "" {
					return params["charset"]
				}
			}
		}
	}
}
