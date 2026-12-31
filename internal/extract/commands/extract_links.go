package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/spf13/cobra"

	"github.com/samestrin/llm-extract-axi/v2/internal/support/fetch"
	"github.com/samestrin/llm-extract-axi/v2/pkg/llmapi"
	"github.com/samestrin/llm-extract-axi/v2/pkg/output"
)

var (
	extractLinksURL        string
	extractLinksContext    string
	extractLinksTimeout    int
	extractLinksMaxLinks   int
	extractLinksJSON       bool
	extractLinksMinimal    bool
	extractLinksFields     string
	extractLinksVia        string
	extractLinksNoFallback bool
)

// linkFields are the fields a link row can carry, in print order.
var linkFields = []string{"href", "text", "score", "section", "context"}

// defaultLinkFields is the row without --fields. context is left out because
// it is the least useful of the five per token; --fields context brings it back.
var defaultLinkFields = []string{"href", "text", "score", "section"}

// parseLinkFields turns the --fields value into a set. An unknown name is a
// usage error that lists the valid ones; the wording matches the marker
// output.ExitCodeFor reads, so the exit code is 2.
func parseLinkFields(spec string) (map[string]bool, error) {
	names := defaultLinkFields
	if spec != "" {
		names = strings.Split(spec, ",")
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		valid := false
		for _, f := range linkFields {
			if f == n {
				valid = true
			}
		}
		if !valid {
			return nil, fmt.Errorf("invalid argument %q for \"--fields\" flag: unknown field; valid fields: %s", n, strings.Join(linkFields, ", "))
		}
		set[n] = true
	}
	return set, nil
}

// selectLinkFields blanks every field the caller did not ask for. Each field
// is omitempty, so a blanked field is absent from text, --json and --axi alike.
// The score is printed through ShownScore, a pointer, so a score of 0 that was
// asked for is printed rather than dropped as empty.
func selectLinkFields(links []LinkInfo, set map[string]bool) []LinkInfo {
	out := make([]LinkInfo, len(links))
	for i, l := range links {
		if set["score"] {
			score := l.Score
			l.ShownScore = &score
		}
		if !set["href"] {
			l.Href = ""
		}
		if !set["text"] {
			l.Text = ""
		}
		if !set["score"] {
			l.Score = 0
		}
		if !set["section"] {
			l.Section = ""
		}
		if !set["context"] {
			l.Context = ""
		}
		out[i] = l
	}
	return out
}

// LinkInfo represents a single extracted link with context
type LinkInfo struct {
	Href    string `json:"href,omitempty"`
	H       string `json:"h,omitempty"`
	Text    string `json:"text,omitempty"`
	T       string `json:"t,omitempty"`
	Context string `json:"context,omitempty"`
	C       string `json:"c,omitempty"`
	// Score is the ranking score; ShownScore is what is printed as "score",
	// set only when the score was asked for.
	Score      int    `json:"-"`
	ShownScore *int   `json:"score,omitempty"`
	S          *int   `json:"s,omitempty"`
	Section    string `json:"section,omitempty"`
	Sec        string `json:"sec,omitempty"`
}

// ExtractLinksResult holds the extraction result
type ExtractLinksResult struct {
	URL   string     `json:"url,omitempty"`
	U     string     `json:"u,omitempty"`
	Tier  string     `json:"tier,omitempty"`
	Links []LinkInfo `json:"links,omitempty"`
	L     []LinkInfo `json:"l,omitempty"`
	// Total is a pointer so a successful run that found nothing prints
	// "total":0, while a failed run, which has no total, omits it.
	Total *int `json:"total,omitempty"`
	N     *int `json:"n,omitempty"`
	// Message says outright that a run succeeded and found no links, so an
	// empty result cannot be mistaken for a failed one.
	Message string `json:"message,omitempty"`
	Msg     string `json:"msg,omitempty"`
	// Model and BytesSent are set only when a model was called.
	Model     string `json:"model,omitempty"`
	M         string `json:"m,omitempty"`
	BytesSent *int64 `json:"bytes_sent,omitempty"`
	BS        *int64 `json:"bs,omitempty"`
	// PromptTokens and CompletionTokens are the ranking reply's counts, set
	// only when it reported both.
	PromptTokens     *int64 `json:"prompt_tokens,omitempty"`
	PT               *int64 `json:"pt,omitempty"`
	CompletionTokens *int64 `json:"completion_tokens,omitempty"`
	CT               *int64 `json:"ct,omitempty"`
	// Retries counts the ranking requests sent beyond the first: the
	// client's retries of a 429 or 5xx. A failed ranking call counts its
	// retries too, since they reached the model. Absent when none.
	Retries *int64 `json:"retries,omitempty"`
	RT      *int64 `json:"rt,omitempty"`
	Error   string `json:"error,omitempty"`
	E       string `json:"e,omitempty"`
	// Truncated says the model ranked a cut-down input (only the first
	// --max-links links, or a prompt cut at maxLinksPromptBytes), or that the
	// model's ranking reply was cut at its output limit.
	Truncated string `json:"truncated,omitempty"`
	Tr        string `json:"tr,omitempty"`
	// Help is next steps, set only under --axi; --json never carries it.
	Help []string `json:"help,omitempty"`

	countBoundCut bool
	// jsShell is a zero-link page read by a tier that does not run JavaScript
	// and that looks like a JavaScript shell; see isJavaScriptShell.
	jsShell bool
}

// noLinksMessage is the explicit zero-result message.
const noLinksMessage = "no links found"

// noLinksJSShellMessage replaces noLinksMessage for a JavaScript shell: the
// run did succeed, but "no links found" would read as a fact about the page
// rather than about what a plain fetch could see.
const noLinksJSShellMessage = "no links found; the page may build its links with JavaScript, which this fetch does not run"

// maxRankedLinks is the default --max-links count bound. maxLinksPromptBytes
// is the hard byte bound on what --context ranking sends the model.
// maxLinksCeiling is the largest --max-links the help[] raise step suggests:
// every link costs at least 32 bytes of prompt JSON ({"index":0,"href":"",
// "text":""},), so 10,000 links cannot fit in maxLinksPromptBytes and a higher
// count bound cannot rank more.
const (
	maxRankedLinks      = 100
	maxLinksPromptBytes = 25000
	maxLinksCeiling     = 10000
)

// newExtractLinksCmd creates the extract-links command
func newExtractLinksCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "extract-links",
		Short: "Extract and rank links from a URL",
		Long: `Extract links from a URL with intelligent ranking.

RANKING MODES:

1. Heuristic Mode (default - no --context flag):
   Links are scored based on their position in the document hierarchy:
     - h1: 100, h2: 85, h3: 70, h4-h6: 55
     - main/article: 50, p: 40, li: 35
     - nav: 30, aside: 20, footer: 10
   
   Modifiers add bonus points:
     - bold/strong: +15, em/i: +10
     - button role or .btn class: +10
     - has title attribute: +5

2. LLM Mode (when --context is provided):
   Uses an LLM to rank links by relevance to the specified context.
   Scores range from 0-100 based on semantic relevance.
   --max-links (default 100) bounds how many links are sent, within the
   hard 25,000-byte prompt cap.
   Requires OpenAI-compatible API configuration.

Each link includes its parent section heading when available.

Examples:
  # Heuristic ranking (default)
  llm-extract extract-links --url https://example.com/docs
  llm-extract extract-links --url https://example.com --json

  # LLM-based ranking
  llm-extract extract-links --url https://example.com/docs --context "authentication"
  llm-extract extract-links --url https://api.example.com --context "rate limiting" --json`,
		Args: noArgs,
		// Load-bearing, not redundant: cobra (command.go:1132) silences usage
		// only when cmd.SilenceUsage || c.SilenceUsage, where c is the command
		// Execute() was called on. The unit tests build this command fresh with
		// newExtractLinksCmd() and call cmd.Execute() directly, so there is no
		// parent root and c == cmd -- the field is the only thing standing
		// between a runtime failure and a Usage dump after the JSON. The root's
		// own flag silences usage for the shipped binary; it cannot reach a
		// parentless run. Do not remove.
		SilenceUsage: true,
		RunE:         runExtractLinks,
	}

	cmd.Flags().StringVar(&extractLinksURL, "url", "", "URL to extract links from (required)")
	cmd.Flags().StringVar(&extractLinksContext, "context", "", "Context for LLM-based ranking (enables LLM mode)")
	cmd.Flags().IntVar(&extractLinksTimeout, "timeout", 30, "HTTP timeout in seconds")
	cmd.Flags().IntVar(&extractLinksMaxLinks, "max-links", maxRankedLinks, "Most links sent for ranking with --context, within the 25,000-byte prompt cap")
	cmd.Flags().BoolVar(&extractLinksJSON, "json", false, "Output as JSON")
	cmd.Flags().BoolVar(&extractLinksMinimal, "min", false, "Output in minimal/token-optimized format")
	cmd.Flags().StringVar(&extractLinksFields, "fields", "", "Comma-separated link fields to print: href,text,score,section,context (default href,text,score,section)")
	cmd.Flags().StringVar(&extractLinksVia, "via", fetch.ViaAuto, "Routing: auto, direct, proxy, or flaresolverr")
	cmd.Flags().BoolVar(&extractLinksNoFallback, "no-fallback", false, "Direct fetch only (alias for --via direct)")

	_ = cmd.MarkFlagRequired("url")

	return cmd
}

func runExtractLinks(cmd *cobra.Command, args []string) error {
	if extractLinksURL == "" {
		return output.UsageError(fmt.Errorf("--url is required"))
	}

	// Validate URL
	if !isURL(extractLinksURL) {
		return errInvalidURL
	}

	if _, err := parseLinkFields(extractLinksFields); err != nil {
		return err
	}
	if err := atLeast("timeout", extractLinksTimeout, 1); err != nil {
		return err
	}
	if err := atLeast("max-links", extractLinksMaxLinks, 1); err != nil {
		return err
	}
	// Before the --max-links check, which would say the caller left --context out.
	if cmd.Flags().Changed("context") && strings.TrimSpace(extractLinksContext) == "" {
		return output.UsageError(errors.New("--context needs text to rank links by; drop --context to rank by page position without a model"))
	}
	if cmd.Flags().Changed("max-links") && extractLinksContext == "" {
		return output.UsageError(errors.New("--max-links requires --context"))
	}
	resolvedVia, err := resolveFetchVia(extractLinksVia, extractLinksNoFallback, fetch.LoadConfig(), false)
	if err != nil {
		return err
	}

	result := ExtractLinksResult{
		URL: extractLinksURL,
	}

	resetModelUse()
	// cause keeps the original error chain, so a usage-marked configuration
	// error still exits 2 after it has been printed as part of the result.
	// Rebuilding it with errors.New(result.Error) dropped the marker and
	// exited 1, telling an agent a retry might fix a broken key configuration.
	var cause error
	links, tier, shell, err := fetchAndExtractLinks(cmd.Context(), extractLinksURL, extractLinksTimeout, resolvedVia)
	result.Tier = string(tier)
	if err != nil {
		cause = err
		result.Error = err.Error()
	} else {
		// If context is provided, use LLM ranking instead of heuristic
		if extractLinksContext != "" {
			// On failure the heuristic links are kept: they are printed as a
			// partial result alongside the error, and the exit is non-zero.
			// All of them: rankLinksWithLLM may return only the first --max-links.
			found := len(links)
			result.countBoundCut = found > extractLinksMaxLinks
			ranked, replyCut, err := rankLinksWithLLM(cmd.Context(), links, extractLinksContext, extractLinksTimeout, extractLinksMaxLinks)
			if err != nil {
				cause = fmt.Errorf("LLM ranking failed: %w", err)
				result.Error = cause.Error()
				result.Truncated = failedRankingTruncation(found, extractLinksMaxLinks, replyCut)
			} else {
				links = ranked
				result.Truncated = rankingTruncation(found, extractLinksMaxLinks, replyCut)
			}
		}
		result.Links = links
		total := len(links)
		result.Total = &total
		if total == 0 {
			result.Message = noLinksMessage
			// The flaresolverr tier already rendered the page in a browser, so
			// suggesting one there would mislead.
			if shell && tier != fetch.TierFlareSolverr {
				result.jsShell = true
				result.Message = noLinksJSShellMessage
			}
		}
	}
	result.Model, result.BytesSent = modelUse(llmapi.GetAPIConfig().Model)
	result.PromptTokens, result.CompletionTokens = modelTokenUse()
	if retries := llmRetries.Load(); retries > 0 {
		result.Retries = &retries
	}
	if GlobalAXIOutput {
		result.Help = extractLinksHelp(result, cause)
	}

	if err := outputExtractLinksResult(cmd, result); err != nil {
		return err
	}
	// The output already carries the error; returning it as well is what makes
	// the exit code non-zero. The cause keeps the chain, so a configuration
	// error's usage marker survives to output.ExitCodeFor.
	if result.Error != "" {
		return reportedError{cause}
	}
	return nil
}

// extractLinksHelp is the help[] block under --axi: what to run next after an
// error, an empty result, a list, or truncated ranking input. cause is the
// error behind result.Error.
func extractLinksHelp(result ExtractLinksResult, cause error) []string {
	const usage = "Run 'llm-extract extract-links --help' for usage"
	var help []string
	switch {
	case result.Error != "" && isKeyProblem(cause):
		help = []string{"Check the key configuration: OPENAI_API_KEY, or ANTHROPIC_API_KEY with OPENAI_BASE_URL; or drop --context to rank by page position without a model", usage}
	case result.Error != "" && isUnknownCharset(cause):
		help = []string{unknownCharsetHelp, usage}
	// Any other ranking failure, such as a reply that is not JSON or a server
	// error, says nothing about the key; sending the caller to fix a key that
	// works wastes the retry.
	case result.Error != "" && strings.HasPrefix(result.Error, "LLM ranking failed"):
		help = []string{"The model call or its reply failed; run the command again, or drop --context to rank by page position without a model", usage}
	// A page over the size cap is not fixed by a longer timeout.
	case result.Error != "" && errors.Is(cause, fetch.ErrTooLarge):
		help = []string{"The page is larger than the size cap; raise FETCH_MAX_BYTES if the whole page is wanted, then run the command again", usage}
	// A retry or a longer timeout reads the same body; fetch can save it.
	case result.Error != "" && errors.Is(cause, errNotHTMLLinks):
		help = []string{"Save the body to a file instead: llm-extract fetch " + pathArg("url") + " --output <file>", usage}
	case result.Error != "":
		help = []string{"Check the URL is reachable, or raise --timeout, then run the command again", usage}
	// The generic step would send the agent to extract-relevant, which refuses
	// a page with no readable text.
	case len(result.Links) == 0 && result.jsShell:
		help = []string{"The page may build its links with JavaScript; set FETCH_FLARESOLVERR_URL to a FlareSolverr endpoint, then run: llm-extract extract-links --url " + pathArg("url") + " --via flaresolverr"}
	case len(result.Links) == 0:
		help = []string{"Read the page text instead: llm-extract extract-relevant --path " + pathArg("url") + " --context '<what you need>'"}
	default:
		help = []string{"Read the top link: llm-extract extract-relevant --path " + pathArg("links[0].href") + " --context '<what you need>'"}
	}
	// At or above the ceiling a raise cannot rank more, and suggesting the given
	// value or a lower one would not be a raise at all.
	if result.Truncated != "" && result.countBoundCut && extractLinksMaxLinks < maxLinksCeiling {
		raised := min(2*extractLinksMaxLinks, maxLinksCeiling)
		help = append(help, fmt.Sprintf("Rank more links (the 25000-byte prompt cap still applies): llm-extract extract-links --url %s --context '<what you need>' --max-links %d", pathArg("url"), raised))
	}
	return help
}

// isKeyProblem reports whether err is about the model key: a configuration
// that cannot be used, or a key the endpoint rejected (401 or 403).
func isKeyProblem(err error) bool {
	if errors.Is(err, llmapi.ErrAPIKeyRequired) || errors.Is(err, llmapi.ErrBaseURLRequired) {
		return true
	}
	var apiErr *llmapi.APIError
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden)
}

// rankingTruncation says how the model's ranking input or reply was cut, or
// returns "" when neither was.
func rankingTruncation(found, maxLinks int, replyCut bool) string {
	var notes []string
	if found > maxLinks {
		notes = append(notes, fmt.Sprintf("the model ranked only the first %d of %d links; the other %d are not in the result", maxLinks, found, found-maxLinks))
	}
	if llmPromptsCut.Load() > 0 {
		notes = append(notes, fmt.Sprintf("the ranking input was cut at %d bytes; links past the cut were not seen by the model and keep their page-position score", maxLinksPromptBytes))
	}
	if replyCut {
		notes = append(notes, "the model's reply ended at the model's output limit; the ranking was cut")
	}
	return strings.Join(notes, "; ")
}

// pathArg is the --path argument of a suggested command. The value, a link
// the page controls or a path the caller gave, is never written into the
// command: it names the result field that holds it, <field>, for the caller to
// fill in. No quoting survives every route to a shell: cmd.exe and PowerShell
// each break a different quoting, and the TOON encoder doubles the backslash
// in a POSIX '\”, so a command pasted off the terminal ran what the page put
// in the link.
func pathArg(field string) string {
	return "<" + field + ">"
}

// failedRankingTruncation says how the input or reply of a ranking that failed
// was cut, or returns "" when neither was or no prompt was sent. Every found
// link is still in the result, unranked.
func failedRankingTruncation(found, maxLinks int, replyCut bool) string {
	if llmPrompts.Load() == 0 {
		return ""
	}
	var notes []string
	if found > maxLinks {
		notes = append(notes, fmt.Sprintf("the failed ranking sent the model only the first %d of %d links", maxLinks, found))
	}
	if llmPromptsCut.Load() > 0 {
		notes = append(notes, fmt.Sprintf("the failed ranking's input was cut at %d bytes", maxLinksPromptBytes))
	}
	if replyCut {
		notes = append(notes, "the failed ranking's reply ended at the model's output limit")
	}
	if len(notes) == 0 {
		return ""
	}
	return strings.Join(notes, "; ") + "; every link keeps its page-position score"
}

// fetchAndExtractLinks fetches a URL and extracts all links with ranking. The
// request runs under ctx, so a cancelled run stops every fetch tier. shell
// reports a page with no links that looks like a JavaScript shell.
func fetchAndExtractLinks(ctx context.Context, targetURL string, timeout int, via string) (links []LinkInfo, tier fetch.Tier, shell bool, err error) {
	res, err := fetchCommandPage(ctx, targetURL, timeout, "llm-extract/1.0 (extract-links)", via)
	if err != nil {
		return nil, "", false, err
	}
	res.Body, err = fetchedBodyUTF8(res)
	if err != nil {
		return nil, res.Tier, false, err
	}
	// goquery parses any bytes, so a PDF or JSON body would read as a page with
	// no links. A body sent with no type is sniffed, as pageMarkdown does.
	ct, named := res.ContentType, res.ContentType
	if strings.TrimSpace(ct) == "" {
		ct = http.DetectContentType(res.Body)
		named = "none sent; the body reads as " + ct
	}
	if !isHTMLType(ct) {
		return nil, res.Tier, false, fmt.Errorf("%w: content type %q", errNotHTMLLinks, named)
	}
	links, err = extractLinksFromHTML(bytes.NewReader(res.Body), targetURL)
	if err == nil && len(links) == 0 {
		shell = isJavaScriptShell(res.Body)
	}
	return links, res.Tier, shell, err
}

// errNotHTMLLinks is a fetched body that is not an HTML page, so it has no
// links to read. Not errNotTextBody: a JSON body is text.
var errNotHTMLLinks = errors.New("the body is not HTML")

// isJavaScriptShell reports whether body has <script> elements and no
// readable text: htmlToText gives nothing, or only its "# <title>" line, the
// same test extract-relevant refuses a page by.
func isJavaScriptShell(body []byte) bool {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil || doc.Find("script").Length() == 0 {
		return false
	}
	text, title, err := htmlToText(bytes.NewReader(body))
	return err == nil && checkReadableText(text, title) != nil
}

// extractLinksFromHTML parses HTML and extracts links with context and scoring
func extractLinksFromHTML(r io.Reader, baseURL string) ([]LinkInfo, error) {
	doc, err := goquery.NewDocumentFromReader(r)
	if err != nil {
		return nil, fmt.Errorf("failed to parse HTML: %w", err)
	}

	// Parse base URL for resolving relative links
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base URL: %w", err)
	}

	var links []LinkInfo
	seen := make(map[string]bool)

	// Track current section heading
	var currentSection string

	// Process the document in order to track sections
	doc.Find("h1, h2, h3, h4, h5, h6, a").Each(func(i int, s *goquery.Selection) {
		tagName := goquery.NodeName(s)

		// Update current section for headings
		if strings.HasPrefix(tagName, "h") {
			text := strings.TrimSpace(s.Text())
			if text != "" && (tagName == "h1" || tagName == "h2" || tagName == "h3") {
				currentSection = text
			}
			// Also check if heading contains a link
			s.Find("a").Each(func(j int, link *goquery.Selection) {
				if info := processLink(link, base, tagName, currentSection, seen); info != nil {
					links = append(links, *info)
				}
			})
			return
		}

		// Process standalone links
		if tagName == "a" {
			// Determine context from parent elements
			context := getParentContext(s)
			if info := processLink(s, base, context, currentSection, seen); info != nil {
				links = append(links, *info)
			}
		}
	})

	// Sort by score descending
	sortLinksByScore(links)

	return links, nil
}

// processLink extracts info from a link element
func processLink(s *goquery.Selection, base *url.URL, context, section string, seen map[string]bool) *LinkInfo {
	href, exists := s.Attr("href")
	if !exists || href == "" {
		return nil
	}

	// Skip anchors, javascript, and mailto
	if strings.HasPrefix(href, "#") || strings.HasPrefix(href, "javascript:") || strings.HasPrefix(href, "mailto:") {
		return nil
	}

	// Resolve relative URLs
	resolved := resolveURL(href, base)
	if resolved == "" {
		return nil
	}

	// Skip duplicates
	if seen[resolved] {
		return nil
	}
	seen[resolved] = true

	text := strings.TrimSpace(s.Text())
	if text == "" {
		// Try alt text from images
		if img := s.Find("img"); img.Length() > 0 {
			text, _ = img.Attr("alt")
		}
		// Try title attribute
		if text == "" {
			text, _ = s.Attr("title")
		}
	}

	// Calculate score
	score := calculateLinkScore(s, context)

	return &LinkInfo{
		Href:    resolved,
		Text:    text,
		Context: context,
		Score:   score,
		Section: section,
	}
}

// getParentContext determines the semantic context of a link
func getParentContext(s *goquery.Selection) string {
	// Check parents for context
	contexts := []string{"h1", "h2", "h3", "h4", "h5", "h6", "nav", "main", "article", "aside", "footer", "header", "li", "p"}

	for _, ctx := range contexts {
		if s.ParentsFiltered(ctx).Length() > 0 {
			return ctx
		}
	}

	return "body"
}

// calculateLinkScore calculates importance score for a link
func calculateLinkScore(s *goquery.Selection, context string) int {
	// Base scores by context
	baseScores := map[string]int{
		"h1":      100,
		"h2":      85,
		"h3":      70,
		"h4":      55,
		"h5":      55,
		"h6":      55,
		"main":    50,
		"article": 50,
		"p":       40,
		"li":      35,
		"nav":     30,
		"header":  25,
		"aside":   20,
		"footer":  10,
		"body":    30,
	}

	score := baseScores[context]
	if score == 0 {
		score = 30 // default
	}

	// Modifiers
	// Check if link or its parents have bold/strong
	if s.ParentsFiltered("strong, b").Length() > 0 || s.Find("strong, b").Length() > 0 {
		score += 15
	}

	// Check for emphasis
	if s.ParentsFiltered("em, i").Length() > 0 || s.Find("em, i").Length() > 0 {
		score += 10
	}

	// Check for button-like elements
	if role, _ := s.Attr("role"); role == "button" {
		score += 10
	}
	if class, _ := s.Attr("class"); strings.Contains(class, "btn") || strings.Contains(class, "button") {
		score += 10
	}

	// Has title attribute
	if title, _ := s.Attr("title"); title != "" {
		score += 5
	}

	return score
}

// resolveURL resolves a potentially relative URL against a base
func resolveURL(href string, base *url.URL) string {
	parsed, err := url.Parse(href)
	if err != nil {
		return ""
	}

	resolved := base.ResolveReference(parsed)
	return resolved.String()
}

// sortLinksByScore sorts links by score in descending order
func sortLinksByScore(links []LinkInfo) {
	for i := 0; i < len(links)-1; i++ {
		for j := i + 1; j < len(links); j++ {
			if links[j].Score > links[i].Score {
				links[i], links[j] = links[j], links[i]
			}
		}
	}
}

// LLMRankRequest represents the input for LLM ranking
type LLMRankRequest struct {
	Context string         `json:"context"`
	Links   []LLMLinkInput `json:"links"`
}

// LLMLinkInput represents a link for LLM input
type LLMLinkInput struct {
	Index   int    `json:"index"`
	Href    string `json:"href"`
	Text    string `json:"text"`
	Section string `json:"section,omitempty"`
}

// LLMRankResponse represents the LLM's ranking response
type LLMRankResponse struct {
	Rankings []LLMRanking `json:"rankings"`
}

// LLMRanking represents a single link's relevance score
type LLMRanking struct {
	Index int `json:"index"`
	Score int `json:"score"`
}

// rankLinksWithLLM uses an LLM to rank links by relevance to the given context.
// The model call runs under ctx with the per-call timeout as a child deadline,
// so whichever fires first ends it. replyCut reports a reply that ended at the
// model's output limit, including one whose content could not be parsed.
func rankLinksWithLLM(ctx context.Context, links []LinkInfo, contextText string, timeout, maxLinks int) (ranked []LinkInfo, replyCut bool, err error) {
	if len(links) == 0 {
		return links, false, nil
	}

	// Load API configuration
	config := llmapi.GetAPIConfig()
	if err := config.Validate(); err != nil {
		return links, false, fmt.Errorf("API configuration error: %w", err)
	}

	// Create LLM client
	client := newLLMClient(config)

	// Prepare links for LLM input (limit to avoid token limits). The run
	// reports the cut in its result's truncated field.
	if len(links) > maxLinks {
		links = links[:maxLinks]
	}

	llmLinks := make([]LLMLinkInput, len(links))
	for i, link := range links {
		llmLinks[i] = LLMLinkInput{
			Index:   i,
			Href:    link.Href,
			Text:    link.Text,
			Section: link.Section,
		}
	}

	// Build the prompt
	systemPrompt := `You are a link relevance analyzer. Given a context and a list of links, score each link's relevance to the context on a scale of 0-100.

Rules:
1. Score 90-100: Directly related, primary resource for the context
2. Score 70-89: Closely related, useful secondary resource
3. Score 50-69: Somewhat related, tangentially useful
4. Score 30-49: Loosely related, might be useful
5. Score 0-29: Not relevant to the context

Respond ONLY with valid JSON in this exact format:
{"rankings":[{"index":0,"score":85},{"index":1,"score":45},...]}

Do not include any explanation or text outside the JSON.`

	linksJSON, err := json.Marshal(llmLinks)
	if err != nil {
		return links, false, fmt.Errorf("failed to marshal links: %w", err)
	}

	userPrompt := fmt.Sprintf("Context: %s\n\nLinks to rank:\n%s", contextText, string(linksJSON))

	// Truncate if too long
	llmPrompts.Add(1)
	if len(userPrompt) > maxLinksPromptBytes {
		userPrompt = cutAtRuneBoundary(userPrompt, maxLinksPromptBytes) + "\n...(truncated)"
		llmPromptsCut.Add(1)
	}

	// Call the LLM. The bytes are counted once the call has answered, so a
	// model that was never reached is not reported as used, and once only:
	// a retried request is counted in retries, not bytes_sent.
	messages := []llmapi.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: userPrompt},
	}
	reply, _, err := sendRelevantRequest(ctx, client, messages, nil, timeout)
	if err != nil {
		return links, false, fmt.Errorf("LLM request failed: %w", err)
	}
	llmBytesSent.Add(int64(len(systemPrompt) + len(userPrompt)))
	replyCut = reply.FinishReason == "length"

	// Parse the response
	rankings, err := parseLLMRankings(reply.Content, len(links))
	if err != nil {
		if replyCut {
			return links, true, fmt.Errorf("failed to parse LLM response cut at the model's output limit: %w", err)
		}
		return links, false, fmt.Errorf("failed to parse LLM response: %w", err)
	}

	// Apply scores to links
	for _, ranking := range rankings {
		if ranking.Index >= 0 && ranking.Index < len(links) {
			links[ranking.Index].Score = ranking.Score
		}
	}

	// Re-sort by new scores
	sortLinksByScore(links)

	return links, replyCut, nil
}

// parseLLMRankings parses the LLM response into rankings
func parseLLMRankings(response string, linkCount int) ([]LLMRanking, error) {
	// Clean up response - find JSON object
	response = strings.TrimSpace(response)

	// Find the JSON object boundaries
	start := strings.Index(response, "{")
	end := strings.LastIndex(response, "}")
	if start == -1 || end == -1 || end <= start {
		return nil, fmt.Errorf("no valid JSON found in response")
	}
	response = response[start : end+1]

	var result LLMRankResponse
	if err := json.Unmarshal([]byte(response), &result); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}

	// Validate rankings
	for i, r := range result.Rankings {
		if r.Score < 0 {
			result.Rankings[i].Score = 0
		} else if r.Score > 100 {
			result.Rankings[i].Score = 100
		}
	}

	return result.Rankings, nil
}

func outputExtractLinksResult(cmd *cobra.Command, result ExtractLinksResult) error {
	var finalResult ExtractLinksResult
	// Selection happens here, after help[] was built from the full links.
	fields, _ := parseLinkFields(extractLinksFields)
	result.Links = selectLinkFields(result.Links, fields)

	if extractLinksMinimal {
		// Convert to minimal format
		minLinks := make([]LinkInfo, len(result.Links))
		for i, link := range result.Links {
			minLinks[i] = LinkInfo{
				H:   link.Href,
				T:   link.Text,
				C:   link.Context,
				Sec: link.Section,
			}
			if fields["score"] {
				score := link.Score
				minLinks[i].S = &score
			}
		}
		finalResult = ExtractLinksResult{
			U:    result.URL,
			Tier: result.Tier,
			L:    minLinks,
			N:    result.Total,
			Msg:  result.Message,
			M:    result.Model,
			BS:   result.BytesSent,
			PT:   result.PromptTokens,
			CT:   result.CompletionTokens,
			RT:   result.Retries,
			E:    result.Error,
			Tr:   result.Truncated,
			Help: result.Help,
		}
	} else {
		finalResult = result
	}

	formatter := output.New(extractLinksJSON, extractLinksMinimal, cmd.OutOrStdout())
	return formatter.Print(finalResult, func(w io.Writer, _ interface{}) {
		// The text prints the full result, never the minimal copy: under
		// --plain the minimal copy would only drop the `error` field (it is
		// carried as `e` there), printing a failure with no reason. --min has
		// no effect on --plain text, with or without an error.
		if result.Error != "" {
			_, _ = fmt.Fprintf(w, "ERROR: %s\n", result.Error)
			if len(result.Links) == 0 {
				return
			}
			_, _ = fmt.Fprintln(w)
		}

		_, _ = fmt.Fprintf(w, "URL: %s\n", result.URL)
		if result.Total != nil {
			_, _ = fmt.Fprintf(w, "Total Links: %d\n", *result.Total)
		}
		if result.Message != "" {
			_, _ = fmt.Fprintf(w, "%s\n", result.Message)
		}
		if result.Truncated != "" {
			_, _ = fmt.Fprintf(w, "Truncated: %s\n", result.Truncated)
		}
		if result.Model != "" {
			line := fmt.Sprintf("Model: %s | Bytes sent: %d", result.Model, *result.BytesSent)
			if result.PromptTokens != nil && result.CompletionTokens != nil {
				line += fmt.Sprintf(" | Prompt tokens: %d | Completion tokens: %d", *result.PromptTokens, *result.CompletionTokens)
			}
			if result.Retries != nil {
				line += fmt.Sprintf(" | Retries: %d", *result.Retries)
			}
			_, _ = fmt.Fprintln(w, line)
		} else if result.Retries != nil {
			// A failed ranking call has no model line, but its retries cost.
			_, _ = fmt.Fprintf(w, "Retries: %d\n", *result.Retries)
		}
		_, _ = fmt.Fprintln(w)

		for _, link := range result.Links {
			var head []string
			if fields["score"] {
				head = append(head, fmt.Sprintf("[%d]", link.Score))
			}
			if fields["text"] {
				head = append(head, link.Text)
			}
			if len(head) > 0 {
				_, _ = fmt.Fprintln(w, strings.Join(head, " "))
			}
			if fields["href"] {
				_, _ = fmt.Fprintf(w, "    %s\n", link.Href)
			}
			var meta []string
			if fields["section"] && link.Section != "" {
				meta = append(meta, "Section: "+link.Section)
			}
			if fields["context"] {
				meta = append(meta, "Context: "+link.Context)
			}
			if len(meta) > 0 {
				_, _ = fmt.Fprintf(w, "    %s\n", strings.Join(meta, " | "))
			}
			_, _ = fmt.Fprintln(w)
		}
	})
}

func init() {
	RootCmd.AddCommand(newExtractLinksCmd())
}
