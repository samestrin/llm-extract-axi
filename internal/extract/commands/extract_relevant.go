package commands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/spf13/cobra"

	"github.com/samestrin/llm-extract-axi/v2/internal/support/fetch"
	"github.com/samestrin/llm-extract-axi/v2/pkg/llmapi"
	"github.com/samestrin/llm-extract-axi/v2/pkg/output"
)

var (
	extractRelevantContext     string
	extractRelevantConcurrency int
	extractRelevantOutput      string
	extractRelevantTimeout     int
	extractRelevantJSON        bool
	extractRelevantMinimal     bool
	extractRelevantPath        string
	extractRelevantMaxChunks   int
	extractRelevantVia         string
	extractRelevantNoFallback  bool
)

// newLLMClient builds the model client for both commands. It is a variable so
// a test can drop the retry backoff, which costs 14s against a fake 500.
var newLLMClient = llmapi.NewLLMClientFromConfig

// ExtractRelevantResult holds the extraction result
type ExtractRelevantResult struct {
	Path            string   `json:"path,omitempty"`
	P               string   `json:"p,omitempty"`
	URL             string   `json:"url,omitempty"`
	U               string   `json:"u,omitempty"`
	Tier            string   `json:"tier,omitempty"`
	Context         string   `json:"context,omitempty"`
	Ctx             string   `json:"ctx,omitempty"`
	ExtractedParts  []string `json:"extracted_parts,omitempty"`
	EP              []string `json:"ep,omitempty"`
	TotalFiles      int      `json:"total_files,omitempty"`
	TF              *int     `json:"tf,omitempty"`
	ProcessedFiles  int      `json:"processed_files,omitempty"`
	PF              *int     `json:"pf,omitempty"`
	Error           string   `json:"error,omitempty"`
	E               string   `json:"e,omitempty"`
	ProcessingTimeS float64  `json:"processing_time_s,omitempty"`
	PTS             *float64 `json:"pts,omitempty"`
	// Total counts the extracted parts. It is a pointer so a successful run
	// that found nothing prints "total":0; a failed run omits it.
	Total *int `json:"total,omitempty"`
	N     *int `json:"n,omitempty"`
	// Message says outright that the run succeeded and found nothing, or
	// that an input's parts were returned unreduced, and why.
	Message string `json:"message,omitempty"`
	Msg     string `json:"msg,omitempty"`
	// Model and BytesSent describe the model calls made.
	Model     string `json:"model,omitempty"`
	M         string `json:"m,omitempty"`
	BytesSent *int64 `json:"bytes_sent,omitempty"`
	BS        *int64 `json:"bs,omitempty"`
	// ModelCalls counts the model requests sent: one per chunk read, one
	// reduce per multi-chunk input whose parts fit one prompt, and each
	// --schema retry, failed calls and retries included. A request refused
	// with 400 for response_format never reached the model and is not
	// counted. BytesSent is the sum of the counted prompts.
	ModelCalls *int64 `json:"model_calls,omitempty"`
	MC         *int64 `json:"mc,omitempty"`
	// PromptTokens and CompletionTokens total the replies received when every
	// reply reported both counts. Requests that got no reply are ignored; one
	// reply without usage suppresses both fields.
	PromptTokens     *int64 `json:"prompt_tokens,omitempty"`
	PT               *int64 `json:"pt,omitempty"`
	CompletionTokens *int64 `json:"completion_tokens,omitempty"`
	CT               *int64 `json:"ct,omitempty"`
	// Retries counts the requests sent beyond the first of each model call:
	// the client's retries of a 429 or 5xx. They are in model_calls too.
	// Absent when no request was retried.
	Retries *int64 `json:"retries,omitempty"`
	RT      *int64 `json:"rt,omitempty"`
	// Truncated says the model did not read the whole input: chunks past
	// --max-chunks were not sent, so the content past that bound is unread.
	// No prompt is cut; maxRelevantPromptBytes sizes each chunk instead.
	Truncated string `json:"truncated,omitempty"`
	Tr        string `json:"tr,omitempty"`
	// Skipped counts, by reason, the files a directory run did not read, so a
	// file left out is never left out silently.
	Skipped map[string]int `json:"skipped,omitempty"`
	SK      map[string]int `json:"sk,omitempty"`
	// InvalidOutput is the answer that still broke --schema, as validated,
	// with one surrounding code fence removed if it had one: the run failed,
	// and this is what the model said, never data. For a chunked input it is
	// the first such chunk's answer, or, when the merge does not validate,
	// the merged answer as validated.
	InvalidOutput string `json:"invalid_output,omitempty"`
	IO            string `json:"io,omitempty"`
	// Conflicts lists, for a chunked --schema input, each property whose
	// chunks gave differing values: the value kept and the others.
	Conflicts []schemaConflict `json:"conflicts,omitempty"`
	CF        []schemaConflict `json:"cf,omitempty"`
	// Data is the one validated --schema answer, as the JSON value it is:
	// TOON and --json carry it beside model_calls and bytes_sent, and
	// --plain prints it. It is set only on a successful --schema run; a
	// failed run's answer is invalid_output, never data. ExtractedParts
	// still carries the answer as text.
	Data json.RawMessage `json:"data,omitempty"`
	D    json.RawMessage `json:"d,omitempty"`
	// Help is next steps, set only under --axi; --json never carries it.
	Help []string `json:"help,omitempty"`

	// chunkCuts holds a note per input whose chunks past --max-chunks were
	// not read; it becomes part of Truncated.
	chunkCuts []string
	// replyCuts holds a note per model reply that ended at its output limit;
	// it becomes part of Truncated without adding the --max-chunks explanation.
	replyCuts []string
	// reduceNotes holds a note per input whose parts were left unreduced; it
	// becomes Message.
	reduceNotes []string
	// cause is the run's error, kept so help[] can name the fix for it.
	cause error
}

// noRelevantMessage is the explicit zero-result message.
const noRelevantMessage = "no relevant content found"

// llmBytesSent totals the prompt bytes sent to the model in one run. Both
// commands share it; each resets it at the start of a run.
var llmBytesSent atomic.Int64

// llmPrompts and llmPromptsCut count the prompts sent in one run and how many
// of them were cut to the size limit, so a result built from a cut input says
// so. Only extract-links cuts; extract-relevant chunks every prompt under the
// cap. Reset with llmBytesSent.
var llmPrompts, llmPromptsCut atomic.Int64

// llmCalls counts the extract-relevant model calls sent in one run:
// model_calls. Reset with llmBytesSent.
var llmCalls atomic.Int64

// llmRetries counts the requests sent in one run beyond the first of each
// model call: retries. Reset with llmBytesSent.
var llmRetries atomic.Int64

// llmPromptTokens and llmCompletionTokens sum usage over replies received in
// one run. llmUsageReplies distinguishes measured zero totals from no replies;
// llmUsageIncomplete suppresses both totals when any reply omitted usage.
var llmPromptTokens, llmCompletionTokens, llmUsageReplies atomic.Int64
var llmUsageIncomplete atomic.Bool

// relevantFormatRefused remembers an endpoint's 400 to response_format for the
// rest of the run. Concurrent chunk calls may read and set it at the same time.
var relevantFormatRefused atomic.Bool

// maxRelevantPromptBytes caps every prompt extract-relevant sends the model:
// chunkContent sizes each chunk so the chunk plus its header fits, and a
// reduce prompt over it is not sent. No prompt is cut.
const maxRelevantPromptBytes = 30000

// resetModelUse clears the per-run model counters.
func resetModelUse() {
	llmBytesSent.Store(0)
	llmPrompts.Store(0)
	llmPromptsCut.Store(0)
	llmCalls.Store(0)
	llmRetries.Store(0)
	llmPromptTokens.Store(0)
	llmCompletionTokens.Store(0)
	llmUsageReplies.Store(0)
	llmUsageIncomplete.Store(false)
	relevantFormatRefused.Store(false)
}

// modelUse returns the model and byte count to report, or nothing when no
// prompt was sent, so a run that never reached a model does not claim one.
func modelUse(model string) (string, *int64) {
	sent := llmBytesSent.Load()
	if sent <= 0 {
		return "", nil
	}
	return model, &sent
}

// modelTokenUse returns complete reply totals, or nothing when no reply arrived
// or any reply omitted either count. Failed requests are absent by design:
// these are tokens of replies received, not a bill for every request sent.
func modelTokenUse() (prompt, completion *int64) {
	if llmUsageReplies.Load() == 0 || llmUsageIncomplete.Load() {
		return nil, nil
	}
	promptTotal := llmPromptTokens.Load()
	completionTotal := llmCompletionTokens.Load()
	return &promptTotal, &completionTotal
}

// countReplyUsage adds one successful reply's usage. A reply without both
// counts makes the run's usage incomplete without discarding the other totals.
func countReplyUsage(reply llmapi.Reply) {
	if reply.Usage == nil {
		llmUsageIncomplete.Store(true)
		return
	}
	llmUsageReplies.Add(1)
	llmPromptTokens.Add(int64(reply.Usage.PromptTokens))
	llmCompletionTokens.Add(int64(reply.Usage.CompletionTokens))
}

// isNone reports whether the model answered that nothing was relevant.
func isNone(s string) bool {
	t := strings.TrimSpace(s)
	return t == "" || t == "NONE"
}

// newExtractRelevantCmd creates the extract-relevant command
func newExtractRelevantCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "extract-relevant",
		Short: "Extract relevant content using LLM API",
		Long: `Extract relevant content from files, directories, or URLs using an LLM API.

The command sends content to the LLM with a context describing what
to extract, and returns only the relevant portions.

Supports:
  - Local files and directories
  - URLs (HTTP/HTTPS) - HTML is automatically converted to clean text

Large inputs are read in chunks: each chunk plus the context header fits
one 30,000-byte prompt, and --max-chunks (default 8) bounds how many
chunks of each input are sent, one model call per chunk. One reduce call
per multi-chunk input then merges its parts, unless they exceed one
prompt; a skipped reduce is named in the result. Chunks past the bound
are not read; the result says so in a truncated note, and model_calls
counts the requests sent, failed ones and retries included. Raise
--max-chunks to read more of a large input; each extra chunk costs one
more model call.

--schema asks for one JSON value that follows a JSON Schema instead of
passages. The value is the schema itself when, trimmed, it starts with {,
and the path of a file holding one otherwise. The schema is checked before
any model call: invalid JSON, a root that is not an object, a $ref that is
not local ("#..."), a schema the validator cannot use, and --schema with a
directory --path are usage errors (exit 2). Each request sends the schema
with response_format json_schema and in the prompt; once an endpoint answers
400 to it, that request is sent once more without response_format and later
requests omit it too. The refused request does not count in model_calls. An
answer that does not validate is asked for once more with the errors in the
prompt; one still invalid fails the run (exit 1), the answer as validated,
with one surrounding code fence removed if it had one (for a chunked input's
merge, the merged answer as validated), in invalid_output, never as data.
The chunks of one input merge in code, per top-level property, and a later
differing value is listed in conflicts.

Examples:
  # Local files and directories
  llm-extract extract-relevant --path ./src --context "API endpoint definitions"
  llm-extract extract-relevant --path ./docs --context "Configuration options" --concurrency 4
  llm-extract extract-relevant --path ./file.md --context "Code examples" -o output.md

  # JSON that follows a schema (inline here, or a file path)
  llm-extract extract-relevant --path ./product.md --context "price and release date" --schema ./product.schema.json

  # URLs (HTML automatically stripped)
  llm-extract extract-relevant --path https://example.com/docs --context "Installation steps"
  llm-extract extract-relevant --path https://api.example.com/openapi.json --context "Authentication endpoints"

API Configuration:
  Set the OPENAI_API_KEY or ANTHROPIC_API_KEY environment variable.
  Optionally set OPENAI_BASE_URL and OPENAI_MODEL for custom endpoints.
  ANTHROPIC_API_KEY needs OPENAI_BASE_URL: the client speaks the
  OpenAI-compatible API and never sends that key to the OpenAI default.`,
		Args: noArgs,
		// Load-bearing, not redundant: cobra (command.go:1132) silences usage
		// only when cmd.SilenceUsage || c.SilenceUsage, where c is the command
		// Execute() was called on. The unit tests build this command fresh with
		// newExtractRelevantCmd() and call cmd.Execute() directly, so there is
		// no parent root and c == cmd -- the field is the only thing standing
		// between a runtime failure and a Usage dump after the JSON. The root's
		// own flag silences usage for the shipped binary; it cannot reach a
		// parentless run. Do not remove.
		SilenceUsage: true,
		RunE:         runExtractRelevant,
	}

	// No default: "." sent whatever directory the caller stood in to a model.
	cmd.Flags().StringVar(&extractRelevantPath, "path", "", "File, directory or URL to process (required)")
	cmd.Flags().StringVar(&extractRelevantContext, "context", "", "Context describing what content to extract (required)")
	cmd.Flags().IntVar(&extractRelevantConcurrency, "concurrency", 2, "Bounds concurrent model calls in one run; a directory's files and chunks share the bound")
	cmd.Flags().StringVarP(&extractRelevantOutput, "output", "o", "", "Output file (default: stdout)")
	cmd.Flags().IntVar(&extractRelevantTimeout, "timeout", 60, "API call timeout in seconds")
	cmd.Flags().IntVar(&extractRelevantMaxChunks, "max-chunks", 8, "Most chunks of each input sent to the model, one call each, plus one reduce call per multi-chunk input")
	cmd.Flags().StringVar(&extractRelevantSchema, "schema", "", "JSON Schema the answer must follow: inline JSON (starts with {) or a file path; not with a directory --path")
	cmd.Flags().BoolVar(&extractRelevantJSON, "json", false, "Output as JSON")
	cmd.Flags().BoolVar(&extractRelevantMinimal, "min", false, "Output in minimal/token-optimized format")
	cmd.Flags().StringVar(&extractRelevantVia, "via", fetch.ViaAuto, "URL routing: auto, direct, proxy, or flaresolverr")
	cmd.Flags().BoolVar(&extractRelevantNoFallback, "no-fallback", false, "Direct URL fetch only (alias for --via direct)")

	_ = cmd.MarkFlagRequired("path")
	_ = cmd.MarkFlagRequired("context")

	return cmd
}

func runExtractRelevant(cmd *cobra.Command, args []string) error {
	startTime := time.Now()
	targetPath := extractRelevantPath

	// An empty --path is as missing as an absent one: refused, never ".".
	if targetPath == "" {
		return output.UsageError(fmt.Errorf("--path is required"))
	}
	// A blank --context is as missing as an absent one: refused before a model is
	// paid to answer no question.
	if strings.TrimSpace(extractRelevantContext) == "" {
		return output.UsageError(fmt.Errorf("--context is required"))
	}
	if (cmd.Flags().Changed("via") || extractRelevantNoFallback) && !isURL(targetPath) {
		return output.UsageError(errors.New("--via and --no-fallback require --path to be an HTTP/HTTPS URL"))
	}
	resolvedVia, err := resolveFetchVia(extractRelevantVia, extractRelevantNoFallback, fetch.LoadConfig(), false)
	if err != nil {
		return err
	}
	// Bad numbers and an unwritable -o are refused before any model call:
	// --timeout 0 used to fail every call, and a bad -o failed after them all.
	if err := atLeast("timeout", extractRelevantTimeout, 1); err != nil {
		return err
	}
	if err := atLeast("concurrency", extractRelevantConcurrency, 1); err != nil {
		return err
	}
	if err := atLeast("max-chunks", extractRelevantMaxChunks, 1); err != nil {
		return err
	}
	if extractRelevantOutput != "" {
		if err := checkWritable("-o", extractRelevantOutput); err != nil {
			return err
		}
	}

	// The schema is checked before the API key: a bad one never works.
	if err := checkSchemaRun(cmd.Flags().Changed("schema"), targetPath); err != nil {
		return err
	}
	// A test may call the prompt builders directly after a run.
	defer func() { relevantSchema, relevantResolved = nil, nil }()

	// Load API configuration
	config := llmapi.GetAPIConfig()
	if err := config.Validate(); err != nil {
		return err
	}

	// Create LLM client
	client := newLLMClient(config)

	result := ExtractRelevantResult{
		Context: extractRelevantContext,
	}

	resetModelUse()
	relevantCallSlots = make(chan struct{}, extractRelevantConcurrency)

	// Check if target is a URL
	if isURL(targetPath) {
		result.URL = targetPath
		err = processURL(cmd, client, targetPath, resolvedVia, &result)
	} else {
		result.Path = targetPath

		// Check if target exists
		info, statErr := os.Stat(targetPath)
		if os.IsNotExist(statErr) {
			return fmt.Errorf("path not found: %s", targetPath)
		}
		if statErr != nil {
			return fmt.Errorf("cannot access path: %w", statErr)
		}

		switch {
		case info.IsDir():
			err = processDirectory(cmd, client, targetPath, &result)
		case info.Mode().IsRegular():
			err = processSingleFile(cmd, client, targetPath, &result)
		default:
			// Opening a FIFO blocks until a writer appears, and /dev/zero
			// never ends.
			return fmt.Errorf("cannot read --path %s: not a regular file or directory", targetPath)
		}
	}

	if err != nil {
		result.Error = err.Error()
		result.cause = err
		var invalid *invalidOutputError
		if errors.As(err, &invalid) {
			result.InvalidOutput = invalid.output
		}
	}

	result.ProcessingTimeS = time.Since(startTime).Seconds()
	result.Model, result.BytesSent = modelUse(config.Model)
	result.PromptTokens, result.CompletionTokens = modelTokenUse()
	if calls := llmCalls.Load(); calls > 0 {
		result.ModelCalls = &calls
	}
	if retries := llmRetries.Load(); retries > 0 {
		result.Retries = &retries
	}
	var cuts []string
	if len(result.chunkCuts) > 0 {
		sort.Strings(result.chunkCuts)
		cuts = append(cuts, fmt.Sprintf("%s; the content past --max-chunks %d was not read (raise --max-chunks to read more)", strings.Join(result.chunkCuts, "; "), extractRelevantMaxChunks))
	}
	if len(result.replyCuts) > 0 {
		sort.Strings(result.replyCuts)
		cuts = append(cuts, result.replyCuts...)
	}
	result.Truncated = strings.Join(cuts, "; ")
	if result.Error == "" {
		total := len(result.ExtractedParts)
		result.Total = &total
		if total == 0 {
			result.Message = noRelevantMessage
		}
		// A skipped reduce leaves parts, so it never meets the empty message.
		if len(result.reduceNotes) > 0 {
			result.Message = strings.Join(result.reduceNotes, "; ")
		}
		// A successful --schema run has one part, the validated answer (a
		// chunked input's merge is validated again). It is the run's data.
		if relevantSchema != nil && len(result.ExtractedParts) == 1 {
			result.Data = json.RawMessage(result.ExtractedParts[0])
		}
	}

	if GlobalAXIOutput {
		result.Help = extractRelevantHelp(result)
	}

	if err := outputExtractResult(cmd, result); err != nil {
		return err
	}
	// The output already carries the error; returning it as well is what makes
	// the exit code non-zero. Only a result printed on stdout counts as
	// reported: --json prints it even with -o, but otherwise -o sends it to
	// the file, so run() prints the error (under --axi the -o branch is silent).
	if result.Error != "" {
		err := errors.New(result.Error)
		if extractRelevantOutput == "" || extractRelevantJSON {
			return reportedError{err}
		}
		return err
	}
	return nil
}

// checkWritable reports whether path can be written as the file that flag
// (-o, --output) names, without writing it: an existing file is opened for
// writing and left as it was, and for a new file its directory is tested with
// a temporary file that is removed at once. Failure is a usage error: the
// same path never works.
func checkWritable(flag, path string) error {
	refuse := func(err error) error {
		return output.UsageError(fmt.Errorf("cannot write %s %s: %w", flag, path, err))
	}
	refuseDirectory := func(err error) error {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		dir := filepath.Dir(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return output.UsageError(fmt.Errorf("cannot write %s %s: directory %s does not exist", flag, path, dir))
		case errors.Is(err, fs.ErrPermission):
			return output.UsageError(fmt.Errorf("cannot write %s %s: directory %s is not writable", flag, path, dir))
		default:
			return output.UsageError(fmt.Errorf("cannot write %s %s: directory %s: %w", flag, path, dir, err))
		}
	}
	info, err := os.Stat(path)
	switch {
	case err == nil && info.IsDir():
		return refuse(errors.New("it is a directory"))
	case err == nil && !info.Mode().IsRegular():
		// Opening a FIFO for writing blocks until a reader appears.
		return refuse(errors.New("not a regular file"))
	case err == nil:
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return refuse(err)
		}
		return f.Close()
	case !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR):
		return refuse(err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".llm-extract-check-*")
	if err != nil {
		return refuseDirectory(err)
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

// readCapped reads at most limit+1 bytes of the file at path: one past the
// limit, so a caller can tell the file ran over it.
func readCapped(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, limit+1))
}

// binaryLocalFile reports whether the first 8 KiB contain a NUL byte. Invalid
// UTF-8 alone is still text: local files have no charset conversion step.
func binaryLocalFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	prefix, err := io.ReadAll(io.LimitReader(f, 8*1024))
	if err != nil {
		return false, err
	}
	return bytes.IndexByte(prefix, 0) >= 0, nil
}

// emptyLocalFile reports whether a file contains only whitespace, reading far
// enough into a non-empty file to find its first non-whitespace rune.
func emptyLocalFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReader(f)
	for {
		c, _, err := r.ReadRune()
		if err == io.EOF {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if !unicode.IsSpace(c) {
			return false, nil
		}
	}
}

func processSingleFile(cmd *cobra.Command, client *llmapi.LLMClient, filePath string, result *ExtractRelevantResult) error {
	empty, err := emptyLocalFile(filePath)
	if err != nil {
		return fmt.Errorf("failed to read file: %w", err)
	}
	if empty {
		return fmt.Errorf("cannot read --path %s: file is empty", filePath)
	}
	binary, err := binaryLocalFile(filePath)
	if err != nil {
		return fmt.Errorf("failed to read file: %w", err)
	}
	if binary {
		return fmt.Errorf("cannot read --path %s: file is binary", filePath)
	}
	// The model reads no more than --max-chunks chunks, so neither does this.
	read, err := readChunked(cmd.Context(), client, filePath, extractRelevantContext)
	if err != nil {
		return fmt.Errorf("failed to read file: %w", err)
	}
	return keepChunkedRead(read, result)
}

// keepChunkedRead puts a single input's map and reduce passes into the
// result: the parts that answered, the truncation and reduce notes, and the
// error naming failed chunks or the failed reduce.
func keepChunkedRead(read chunkedRead, result *ExtractRelevantResult) error {
	result.ExtractedParts = append(result.ExtractedParts, read.parts...)
	if note := read.truncation(); note != "" {
		result.chunkCuts = append(result.chunkCuts, note)
	}
	result.replyCuts = append(result.replyCuts, read.replyTruncations()...)
	if read.reduceNote != "" {
		result.reduceNotes = append(result.reduceNotes, read.reduceNote)
	}
	result.Conflicts = append(result.Conflicts, read.conflicts...)
	result.TotalFiles = 1
	if read.err != nil {
		return read.err
	}
	result.ProcessedFiles = 1
	return nil
}

// isURL checks if the given path is an HTTP/HTTPS URL
func isURL(path string) bool {
	return strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://")
}

// processURL fetches and processes content from a URL
func processURL(cmd *cobra.Command, client *llmapi.LLMClient, url, via string, result *ExtractRelevantResult) error {
	content, tier, err := fetchURL(cmd.Context(), url, extractRelevantTimeout, via)
	result.Tier = string(tier)
	if err != nil {
		return err // bare, as extract-links gives it: one failure, one wording
	}

	// The page is whole up to the fetch cap, so its chunk total is exact.
	return keepChunkedRead(mapReduce(cmd.Context(), client, content, extractRelevantContext, extractRelevantMaxChunks, false), result)
}

// fetchCommandPage runs the URL commands through the same ladder as fetch.
// Their flags set the per-attempt timeout and routing mode; the other settings
// stay loaded from FETCH_* variables. The shared ladder accepts any 2xx, but
// these commands need a whole page, so only 200 crosses this command boundary.
func fetchCommandPage(ctx context.Context, rawURL string, timeout int, userAgent, via string) (*fetch.Result, error) {
	cfg := fetch.LoadConfig()
	cfg.Timeout = timeout
	if os.Getenv("FETCH_USER_AGENT") == "" {
		cfg.UserAgent = userAgent
	}
	res := fetch.New(cfg).FetchContext(ctx, rawURL, via)
	if res.Err != nil {
		return nil, res.Err
	}
	if res.Status != http.StatusOK {
		return nil, fmt.Errorf("%s tier: HTTP error: %d %s", res.Tier, res.Status, http.StatusText(res.Status))
	}
	return res, nil
}

// fetchURL fetches content from a URL and converts HTML to plain text. The
// request runs under ctx, so a cancelled run stops every fetch tier.
func fetchURL(ctx context.Context, url string, timeout int, via string) (string, fetch.Tier, error) {
	res, err := fetchCommandPage(ctx, url, timeout, "llm-extract/1.0 (extract-relevant)", via)
	if err != nil {
		return "", "", err
	}
	res.Body, err = fetchedBodyUTF8(res)
	if err != nil {
		return "", res.Tier, err
	}

	// Check if it's HTML content
	if strings.Contains(res.ContentType, "text/html") || strings.Contains(res.ContentType, "application/xhtml") {
		text, title, err := htmlToText(bytes.NewReader(res.Body))
		if err != nil {
			return "", res.Tier, err
		}
		if err := checkReadableText(text, title); err != nil {
			return "", res.Tier, err
		}
		return text, res.Tier, nil
	}

	// Any other body is read as-is, but only when it is text, and has some:
	// fetch's own test for a non-text body, refused here instead of blanked.
	if !isTextBody(res.ContentType, res.Body) {
		return "", res.Tier, fmt.Errorf("%w: content type %q", errNotTextBody, res.ContentType)
	}
	if len(bytes.TrimSpace(res.Body)) == 0 {
		return "", res.Tier, fmt.Errorf("%w (content type: %q)", errEmptyBody, res.ContentType)
	}
	return string(res.Body), res.Tier, nil
}

// errNotTextBody is a non-HTML body that is not a text type or not valid
// UTF-8: a PDF or an image, most often. The model cannot read its bytes.
var errNotTextBody = errors.New("the body is not text")

// errEmptyBody is a non-HTML text body that is empty or whitespace only: the
// server sent nothing, so no browser would find more. Kept apart from
// errNoReadableText, whose browser advice would mislead here.
var errEmptyBody = errors.New("the server returned no content")

// errNoReadableText is an HTML page that converted to no text, or only to the
// "# <title>" line htmlToText writes: a JavaScript shell, most often. Sending
// it to the model would pay for a call that reads nothing.
var errNoReadableText = errors.New("the page has no readable text; a page that builds its content with JavaScript needs a browser tool")

// checkReadableText refuses text from htmlToText that is empty, whitespace
// only, or only the "# <title>" line it writes for title. The error keeps the
// title for diagnosis.
func checkReadableText(text, title string) error {
	text = strings.TrimSpace(text)
	if text != "" && (title == "" || text != "# "+title) {
		return nil
	}
	if title != "" {
		return fmt.Errorf("%w (title: %q)", errNoReadableText, title)
	}
	return errNoReadableText
}

// htmlToText converts HTML content to clean plain text. It also returns the
// title it wrote as the first line, on one line, or "" when there was none.
func htmlToText(r io.Reader) (text, title string, err error) {
	doc, err := goquery.NewDocumentFromReader(r)
	if err != nil {
		return "", "", fmt.Errorf("failed to parse HTML: %w", err)
	}

	// Remove script, style, and other non-content elements
	doc.Find("script, style, noscript, iframe, svg, nav, footer, header").Remove()

	// Extract text content with structure preservation
	var buf strings.Builder

	// Try to get the page title
	if title = strings.Join(strings.Fields(doc.Find("title").First().Text()), " "); title != "" {
		buf.WriteString("# ")
		buf.WriteString(title)
		buf.WriteString("\n\n")
	}
	titleLen := buf.Len()

	// Process main content (prefer article/main, fall back to body)
	var mainContent *goquery.Selection
	if article := doc.Find("article, main, [role='main']").First(); article.Length() > 0 {
		mainContent = article
	} else {
		mainContent = doc.Find("body")
	}

	// Extract text with basic structure
	mainContent.Find("h1, h2, h3, h4, h5, h6, p, li, pre, code, blockquote, td, th").Each(func(i int, s *goquery.Selection) {
		text := strings.TrimSpace(s.Text())
		if text == "" {
			return
		}

		tagName := goquery.NodeName(s)

		switch tagName {
		case "h1":
			buf.WriteString("\n# ")
			buf.WriteString(text)
			buf.WriteString("\n\n")
		case "h2":
			buf.WriteString("\n## ")
			buf.WriteString(text)
			buf.WriteString("\n\n")
		case "h3":
			buf.WriteString("\n### ")
			buf.WriteString(text)
			buf.WriteString("\n\n")
		case "h4", "h5", "h6":
			buf.WriteString("\n#### ")
			buf.WriteString(text)
			buf.WriteString("\n\n")
		case "li":
			buf.WriteString("- ")
			buf.WriteString(text)
			buf.WriteString("\n")
		case "pre", "code":
			buf.WriteString("\n```\n")
			buf.WriteString(text)
			buf.WriteString("\n```\n\n")
		case "blockquote":
			buf.WriteString("> ")
			buf.WriteString(text)
			buf.WriteString("\n\n")
		default:
			buf.WriteString(text)
			buf.WriteString("\n\n")
		}
	})

	if buf.Len() == titleLen {
		// Fallback: no element above held text, so get all text from body.
		buf.WriteString(strings.TrimSpace(doc.Find("body").Text()))
	}

	result := buf.String()

	// Clean up excessive whitespace
	result = strings.ReplaceAll(result, "\n\n\n", "\n\n")
	result = strings.TrimSpace(result)

	return result, title, nil
}

// Reasons a directory run skips a file, as counted in the result's skipped.
const (
	skipDotfile     = "dotfile"
	skipExcludedDir = "excluded_dir"
	skipCredential  = "credential_name"
	skipNotText     = "not_text"
	skipOutsidePath = "outside_path"
	skipNotRegular  = "not_regular"
	skipUnreadable  = "unreadable"
	skipEmpty       = "empty"
	skipBinary      = "binary"
)

// collectDirFiles walks root and returns the files a directory run reads,
// with a count of the rest by reason. root has been resolved through
// symlinks. A file is read only if it is a regular file whose real path is
// under root: a link out of the tree would send a file the caller never
// named, and a link to /dev/zero or a FIFO would never finish reading.
func collectDirFiles(root string) ([]string, map[string]int, error) {
	var files []string
	skipped := map[string]int{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			skipped[skipUnreadable]++
			return nil
		}

		// A dotfile or dot directory is skipped unless it is the path the
		// caller named: .env, .npmrc and .aws hold secrets, and a directory
		// run must not send them to a model unasked.
		if path != root && strings.HasPrefix(info.Name(), ".") {
			skipped[skipDotfile]++
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.IsDir() {
			if shouldExcludeDir(info.Name()) {
				skipped[skipExcludedDir]++
				return filepath.SkipDir
			}
			return nil
		}
		// Named before the extension test, so a skipped server.key counts as
		// a credential rather than as not text.
		if isCredentialName(info.Name()) {
			skipped[skipCredential]++
			return nil
		}
		// A *.env file is never collected: hasTextExtension leaves the
		// extension out, because those files hold secrets.
		if !hasTextExtension(path) {
			skipped[skipNotText]++
			return nil
		}

		// Walk reports a symlink itself, so its size is the link's length.
		// Resolve it, and judge the target it would read.
		if info.Mode()&os.ModeSymlink != 0 {
			real, err := filepath.EvalSymlinks(path)
			if err != nil {
				skipped[skipUnreadable]++
				return nil
			}
			if !within(root, real) {
				skipped[skipOutsidePath]++
				return nil
			}
			if info, err = os.Stat(real); err != nil {
				skipped[skipUnreadable]++
				return nil
			}
			// The name rules hold for the file the link leads to, so
			// notes.txt -> .env does not send .env under another name.
			rel, _ := filepath.Rel(root, real)
			if reason := targetNameSkip(rel); reason != "" && info.Mode().IsRegular() {
				skipped[reason]++
				return nil
			}
		}
		if !info.Mode().IsRegular() {
			skipped[skipNotRegular]++
			return nil
		}
		if binary, err := binaryLocalFile(path); err == nil && binary {
			skipped[skipBinary]++
			return nil
		}
		if empty, err := emptyLocalFile(path); err == nil && empty {
			skipped[skipEmpty]++
			return nil
		}
		files = append(files, path)
		return nil
	})
	return files, skipped, err
}

// targetNameSkip applies the walk's name rules to a link's target, given by
// its path under the root: a dot or excluded directory on the way, then the
// file's own name. It returns the skip reason, or "" to read the file.
func targetNameSkip(rel string) string {
	parts := strings.Split(rel, string(filepath.Separator))
	for _, dir := range parts[:len(parts)-1] {
		if strings.HasPrefix(dir, ".") {
			return skipDotfile
		}
		if shouldExcludeDir(dir) {
			return skipExcludedDir
		}
	}
	name := parts[len(parts)-1]
	switch {
	case strings.HasPrefix(name, "."):
		return skipDotfile
	case isCredentialName(name):
		return skipCredential
	case !hasTextExtension(name):
		return skipNotText
	}
	return ""
}

// within reports whether path is root or lies under it. Both are clean,
// absolute and resolved through symlinks.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// isCredentialName reports whether a file's name marks it as holding a
// credential: credentials*, secret*, *token*, *.key, *.pem, and service
// account files (*service-account*, *service_account*, *serviceaccount*).
// A directory run skips these; README "Limits" states the same list.
func isCredentialName(name string) bool {
	n := strings.ToLower(name)
	switch strings.ToLower(filepath.Ext(n)) {
	case ".key", ".pem":
		return true
	}
	for _, p := range []string{"credentials", "secret"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	for _, s := range []string{"token", "service-account", "service_account", "serviceaccount"} {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// errNoSuitableFiles is a directory run that found no file to read. The
// result's skipped counts say why, and help[] names the reason from them.
var errNoSuitableFiles = errors.New("no suitable files found in directory")

func processDirectory(cmd *cobra.Command, client *llmapi.LLMClient, dirPath string, result *ExtractRelevantResult) error {
	// Walk the real directory, so a --path that is itself a link to a
	// directory is read and the files under it are judged against it.
	root, err := filepath.Abs(dirPath)
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
		return fmt.Errorf("cannot resolve path: %w", err)
	}
	files, skipped, err := collectDirFiles(root)
	if err != nil {
		return fmt.Errorf("failed to walk directory: %w", err)
	}
	if len(skipped) > 0 {
		result.Skipped = skipped
	}
	dirPath = root

	result.TotalFiles = len(files)

	if len(files) == 0 {
		return errNoSuitableFiles
	}

	// Process files concurrently using batch processor
	processor := llmapi.NewBatchProcessor(client, extractRelevantConcurrency)

	items := make([]interface{}, len(files))
	for i, f := range files {
		items[i] = f
	}

	// The whole-run context is derived from the command's own context, so when
	// the caller supplies a cancellable or deadline-bound context (an embedding
	// caller or a test; the shipped CLI does not wire a signal handler today) a
	// cancel at the top aborts every chunk call too. It allows one --timeout
	// for every call the run may make; the per-call timeout is layered on
	// within extractRelevantContent. cobra guarantees cmd.Context() is non-nil.
	ctx, cancel := context.WithTimeout(cmd.Context(), runDeadline(extractRelevantTimeout, len(files), extractRelevantMaxChunks))
	defer cancel()

	results := processor.ProcessItems(ctx, items, func(ctx context.Context, c *llmapi.LLMClient, item interface{}) (interface{}, error) {
		filePath := item.(string)
		// Create context-aware prompt for this file
		relPath, _ := filepath.Rel(dirPath, filePath)
		fileContext := fmt.Sprintf("File: %s\n\nContext: %s", relPath, extractRelevantContext)

		read, err := readChunked(ctx, c, filePath, fileContext)
		if err != nil {
			return nil, fmt.Errorf("failed to read %s: %w", filePath, err)
		}
		// The parts of the chunks that answered are kept even when another
		// chunk of the file failed.
		out := dirFileRead{note: read.truncation(), replyCuts: read.replyTruncations(), reduceNote: read.reduceNote}
		if len(read.parts) > 0 {
			out.text = fmt.Sprintf("## %s\n\n%s", relPath, strings.Join(read.parts, "\n\n"))
		}
		return out, read.err
	})

	// Collect the results. A failed file is not dropped silently: whatever it
	// and the others answered is kept as a partial result and the run fails,
	// naming every failed file (with its chunk numbers), not just the first.
	var failed int
	var failures []string
	for _, r := range results {
		relPath, _ := filepath.Rel(dirPath, files[r.Index])
		if out, ok := r.Output.(dirFileRead); ok {
			if out.text != "" {
				result.ExtractedParts = append(result.ExtractedParts, out.text)
			}
			if out.note != "" {
				result.chunkCuts = append(result.chunkCuts, relPath+": "+out.note)
			}
			for _, note := range out.replyCuts {
				result.replyCuts = append(result.replyCuts, relPath+": "+note)
			}
			if out.reduceNote != "" {
				result.reduceNotes = append(result.reduceNotes, relPath+": "+out.reduceNote)
			}
		}
		if r.Error != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", relPath, r.Error))
			failed++
			continue
		}
		result.ProcessedFiles++
	}

	if failed > 0 {
		return fmt.Errorf("%d of %d files failed: %s", failed, len(files), dirFailureList(failed, failures))
	}
	return nil
}

// dirFailureCap is how many failed files a directory run's error names before
// it folds the rest into an "and N more" note, so a run that failed hard is
// not drowned in a list a caller cannot read.
const dirFailureCap = 5

// dirFailureList renders the failed-file list for a directory run's error: the
// first dirFailureCap files, each with its error (which already names the
// chunk numbers that failed), then a note naming how many more failed. The
// per-file error is the whole cause, kept unwrapped, so a caller sees each
// file and its chunks.
func dirFailureList(failed int, failures []string) string {
	if failed <= dirFailureCap {
		return strings.Join(failures, "; ")
	}
	return strings.Join(failures[:dirFailureCap], "; ") + fmt.Sprintf("; and %d more", failed-dirFailureCap)
}

// dirFileRead is what a directory run kept of one file: its parts under a
// heading naming it, its truncation notes and its reduce note.
type dirFileRead struct {
	text, note, reduceNote string
	replyCuts              []string
}

// runDeadline allows timeout seconds for each of up to files x (maxChunks+1)
// calls — maxChunks map calls and one reduce call per file — saturating instead
// of overflowing on a huge --max-chunks. The reduce call is the +1: without it
// the deadline could fire during a file's reduce and fail a file whose map
// parts were kept.
func runDeadline(timeout, files, maxChunks int) time.Duration {
	limit := time.Duration(math.MaxInt64)
	d := time.Duration(timeout) * time.Second
	for _, n := range []int{files, maxChunks + 1} {
		// When --max-chunks saturates an int, maxChunks+1 wraps to MinInt64
		// and limit/time.Duration(n) truncates to 0, so d > 0 holds and the
		// saturated limit is returned below.
		if d > limit/time.Duration(n) {
			return limit
		}
		d *= time.Duration(n)
	}
	return d
}

// extractRelevantContent sends one extraction prompt and returns the model's
// answer. It takes the caller's run context so a whole-run deadline or
// cancellation reaches the model request; the per-call timeout is layered on
// top with WithTimeout, so the effective bound is whichever fires first. Every
// caller passes a non-nil context: cobra defaults cmd.Context() to
// context.Background() on Execute, and processDirectory derives a child.
func extractRelevantContent(ctx context.Context, client *llmapi.LLMClient, content, contextText string, timeout int) (llmapi.Reply, error) {
	return extractRelevantContentAgainst(ctx, client, content, contextText, timeout, relevantResolved)
}

// extractRelevantContentAgainst uses resolved for schema validation while the
// prompt and response_format keep the run's real schema.
func extractRelevantContentAgainst(ctx context.Context, client *llmapi.LLMClient, content, contextText string, timeout int, resolved *jsonschema.Resolved) (llmapi.Reply, error) {
	systemPrompt := `You are a content extraction assistant. Your task is to extract only the parts of the provided content that are relevant to the given context.

Rules:
1. Only extract content that directly relates to the specified context
2. Preserve the original formatting (code blocks, headers, lists, etc.)
3. If no relevant content is found, respond with "NONE"
4. Do not add explanations or summaries - just extract the relevant portions
5. Keep extracted sections in their original order
6. Include enough surrounding context to make the extracted content understandable`
	if relevantSchema != nil {
		systemPrompt = relevantSchemaSystemPrompt
	}

	userPrompt := relevantPromptHeader(contextText) + content

	// chunkContent sized this content so the whole prompt fits
	// maxRelevantPromptBytes; nothing is cut here.
	llmPrompts.Add(1)

	if relevantSchema != nil {
		return sendSchemaPrompt(ctx, client, systemPrompt, userPrompt, timeout, resolved)
	}
	return sendRelevantPrompt(ctx, client, systemPrompt, userPrompt, timeout, nil)
}

// sendRelevantPrompt makes one extract-relevant model call, map or reduce,
// under the per-call timeout, and counts each request it sends in model_calls
// and bytes_sent, whether or not it answered. With a format it sends
// response_format; an endpoint that refuses that with a 400 is sent the same
// prompt once more without it, and the refusal is remembered so later schema
// calls omit it. The refused request is not counted: it was turned away before
// any model read it.
func sendRelevantPrompt(ctx context.Context, client *llmapi.LLMClient, systemPrompt, userPrompt string, timeout int, format *llmapi.ResponseFormat) (llmapi.Reply, error) {
	messages := []llmapi.Message{{Role: "system", Content: systemPrompt}, {Role: "user", Content: userPrompt}}
	promptBytes := int64(len(systemPrompt) + len(userPrompt))
	if format != nil {
		reply, sent, err := sendRelevantRequest(ctx, client, messages, format, timeout)
		var apiErr *llmapi.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
			countRelevantCalls(sent, promptBytes)
			return reply, err
		}
		relevantFormatRefused.Store(true)
		// The 400 answered the last request sent; any before it (a retried
		// 429 or 5xx) reached the endpoint and count.
		countRelevantCalls(sent-1, promptBytes)
	}
	reply, sent, err := sendRelevantRequest(ctx, client, messages, nil, timeout)
	countRelevantCalls(sent, promptBytes)
	return reply, err
}

// sendRelevantRequest sends one request, with its retries, under the
// per-call timeout, and returns how many were written to the endpoint. A
// request written reached the model and may cost, even when it fails with a
// status or times out, and a retry sends the prompt again; one that never
// connected did not, so a model that was never reached is not reported as
// used. Every request written after the first is added to retries.
func sendRelevantRequest(ctx context.Context, client *llmapi.LLMClient, messages []llmapi.Message, format *llmapi.ResponseFormat, timeout int) (llmapi.Reply, int64, error) {
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	var sent atomic.Int64
	callCtx = httptrace.WithClientTrace(callCtx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				sent.Add(1)
			}
		},
	})
	reply, err := client.CompleteMessagesReply(callCtx, messages, format)
	if err == nil {
		countReplyUsage(reply)
	} else if llmapi.IsBadReply(err) {
		llmUsageIncomplete.Store(true)
	}
	n := sent.Load()
	if n > 1 {
		llmRetries.Add(n - 1)
	}
	return reply, n, err
}

// countRelevantCalls adds n requests of promptBytes each to model_calls and
// bytes_sent.
func countRelevantCalls(n, promptBytes int64) {
	if n <= 0 {
		return
	}
	llmCalls.Add(n)
	llmBytesSent.Add(n * promptBytes)
}

func shouldExcludeDir(name string) bool {
	excludedDirs := map[string]bool{
		".git":          true,
		"node_modules":  true,
		"vendor":        true,
		"dist":          true,
		"build":         true,
		"__pycache__":   true,
		".pytest_cache": true,
		"target":        true,
		"coverage":      true,
		".stryker-tmp":  true,
		".next":         true,
		".nuxt":         true,
		"out":           true,
		".vscode":       true,
		".idea":         true,
	}
	return excludedDirs[name]
}

func hasTextExtension(path string) bool {
	textExts := map[string]bool{
		".md": true, ".txt": true, ".go": true, ".py": true, ".js": true,
		".ts": true, ".jsx": true, ".tsx": true, ".html": true, ".css": true,
		".json": true, ".yaml": true, ".yml": true, ".toml": true, ".xml": true,
		".sh": true, ".bash": true, ".zsh": true, ".sql": true, ".rs": true,
		".java": true, ".kt": true, ".swift": true, ".c": true, ".cpp": true,
		".h": true, ".hpp": true, ".rb": true, ".php": true, ".vue": true,
		".svelte": true, ".astro": true, ".prisma": true, ".graphql": true,
		".proto": true, ".dockerfile": true,
	}

	ext := strings.ToLower(filepath.Ext(path))
	if ext == "" {
		// Check for known extensionless files
		base := strings.ToLower(filepath.Base(path))
		return base == "dockerfile" || base == "makefile" || base == "gemfile" ||
			base == "rakefile" || base == "readme" || base == "license"
	}

	return textExts[ext]
}

func outputExtractResult(cmd *cobra.Command, result ExtractRelevantResult) error {
	// Build the appropriate result struct
	var finalResult ExtractRelevantResult
	if extractRelevantMinimal {
		tf := result.TotalFiles
		pf := result.ProcessedFiles
		pts := result.ProcessingTimeS
		finalResult = ExtractRelevantResult{
			P:    result.Path,
			U:    result.URL,
			Tier: result.Tier,
			Ctx:  result.Context,
			EP:   result.ExtractedParts,
			TF:   &tf,
			PF:   &pf,
			E:    result.Error,
			PTS:  &pts,
			N:    result.Total,
			Msg:  result.Message,
			M:    result.Model,
			BS:   result.BytesSent,
			MC:   result.ModelCalls,
			PT:   result.PromptTokens,
			CT:   result.CompletionTokens,
			RT:   result.Retries,
			Tr:   result.Truncated,
			SK:   result.Skipped,
			IO:   result.InvalidOutput,
			CF:   result.Conflicts,
			D:    result.Data,
			Help: result.Help,
		}
	} else {
		finalResult = result
	}

	// Write to file if output is specified
	if extractRelevantOutput != "" {
		var outputContent string

		if extractRelevantJSON || extractRelevantMinimal {
			// Use formatter to get JSON output. A Print failure must stop the
			// run before the file is touched: writing an empty file and exiting
			// 0 is reporting success for a render that did not succeed.
			var buf bytes.Buffer
			formatter := output.New(true, extractRelevantMinimal, &buf)
			if printErr := formatter.Print(finalResult, nil); printErr != nil {
				return fmt.Errorf("failed to format output: %w", printErr)
			}
			outputContent = buf.String()
		} else {
			outputContent = plainExtractResult(result)
		}

		if err := os.WriteFile(extractRelevantOutput, []byte(outputContent), 0644); err != nil {
			return fmt.Errorf("failed to write output: %w", err)
		}
		// Under --axi or --json stdout is one structured document and nothing
		// else. The prose summary below would sit in front of the TOON error
		// run() appends on a failure, leaving a stream that decodes as neither.
		// The document printed instead is the result without the passages: those
		// are in the file, which is what -o is for, while the total, the empty
		// state and help[] still reach the caller.
		if GlobalAXIOutput || extractRelevantJSON {
			// A failed run under --axi is reported by run()'s error document;
			// printing the result as well would put two documents on stdout.
			if GlobalAXIOutput && result.Error != "" {
				return nil
			}
			ack := finalResult
			ack.ExtractedParts, ack.EP = nil, nil
			ack.Data, ack.D = nil, nil
			formatter := output.New(extractRelevantJSON, extractRelevantMinimal, cmd.OutOrStdout())
			return formatter.Print(ack, nil)
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Extracted content written to: %s\n", extractRelevantOutput)
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Files processed: %d/%d\n", result.ProcessedFiles, result.TotalFiles)
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Processing time: %.2fs\n", result.ProcessingTimeS)
		if cost := costLine(result); cost != "" {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), cost)
		}
		if result.Truncated != "" {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Truncated: %s\n", result.Truncated)
		}
		if result.Message != "" && result.Message != noRelevantMessage {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Note: %s\n", result.Message)
		}
		return nil
	}

	// Output to stdout
	formatter := output.New(extractRelevantJSON, extractRelevantMinimal, cmd.OutOrStdout())
	return formatter.Print(finalResult, func(w io.Writer, data interface{}) {
		_, _ = fmt.Fprint(w, plainExtractResult(result))
	})
}

// extractRelevantHelp is the help[] block under --axi: what to run next after
// an error, an empty result, or an extraction.
func extractRelevantHelp(result ExtractRelevantResult) []string {
	const usage = "Run 'llm-extract extract-relevant --help' for usage"
	field := "path"
	if result.URL != "" {
		field = "url"
	}
	var help []string
	switch {
	case isUnknownCharset(result.cause):
		help = []string{unknownCharsetHelp, usage}
	case errors.Is(result.cause, errNoReadableText):
		help = []string{"Open the page with a browser tool: it has no text without running JavaScript, which llm-extract does not do", usage}
	case errors.Is(result.cause, errEmptyBody):
		help = []string{"Check the URL and retry later: the server sent an empty body; 'llm-extract fetch <url>' shows the raw response", usage}
	case errors.Is(result.cause, errNoSuitableFiles) && contentlessReasons(result.Skipped) != "":
		help = []string{"Add a non-empty text file to the directory: every file was " + contentlessReasons(result.Skipped), usage}
	case result.Error != "":
		help = []string{"Fix the cause named in the error, then run the command again", usage}
	case len(result.ExtractedParts) == 0:
		help = []string{"Broaden the context: llm-extract extract-relevant --path " + pathArg(field) + " --context '<broader topic>'"}
	default:
		help = []string{"Narrow and save it: llm-extract extract-relevant --path " + pathArg(field) + " --context '<narrower topic>' -o <file>"}
	}
	// Chunks past --max-chunks were not read: say how to read them.
	if len(result.chunkCuts) > 0 {
		help = append(help, fmt.Sprintf("Read more of the input: llm-extract extract-relevant --path %s --context '<topic>' --max-chunks %d", pathArg(field), 2*extractRelevantMaxChunks))
	}
	if len(result.replyCuts) > 0 {
		help = append(help, "Narrow --context and run again: llm-extract extract-relevant --path "+pathArg(field)+" --context '<narrower topic>'")
	}
	return help
}

// contentlessReasons names why a directory run had nothing to read when every
// skipped file was empty or binary: "empty", "binary" or "empty or binary". It
// returns "" when nothing was skipped or any file was skipped for another
// reason, so help never names only part of the cause.
func contentlessReasons(skipped map[string]int) string {
	for reason := range skipped {
		if reason != skipEmpty && reason != skipBinary {
			return ""
		}
	}
	var reasons []string
	for _, reason := range []string{skipEmpty, skipBinary} {
		if skipped[reason] > 0 {
			reasons = append(reasons, reason)
		}
	}
	return strings.Join(reasons, " or ")
}

// costLine renders the run's model cost as one line for the text output,
// stdout and -o alike, or "" when no model call was made, so a run that never
// reached a model claims no cost. Retries follow only when there were some.
func costLine(result ExtractRelevantResult) string {
	if result.ModelCalls == nil || result.BytesSent == nil {
		return ""
	}
	line := fmt.Sprintf("model_calls: %d, bytes_sent: %d", *result.ModelCalls, *result.BytesSent)
	if result.PromptTokens != nil && result.CompletionTokens != nil {
		line += fmt.Sprintf(", prompt_tokens: %d, completion_tokens: %d", *result.PromptTokens, *result.CompletionTokens)
	}
	if result.Retries != nil {
		line += fmt.Sprintf(", retries: %d", *result.Retries)
	}
	return line
}

// plainExtractResult renders the text output for stdout and -o alike. An error
// and a truncation note lead, the cost line follows them, and any extraction
// kept from a partial directory run comes last, so text mode loses nothing
// --json carries.
func plainExtractResult(result ExtractRelevantResult) string {
	// Under --schema the one part is the validated JSON value (it is also
	// Data), so the join prints it unchanged. The lead lines below still
	// carry an error, a truncation or a conflict, so text mode hides nothing.
	parts := strings.Join(result.ExtractedParts, "\n\n---\n\n")
	var lead string
	if result.Error != "" {
		lead = fmt.Sprintf("ERROR: %s\n", result.Error)
	}
	if result.InvalidOutput != "" {
		lead += fmt.Sprintf("INVALID OUTPUT: %s\n", result.InvalidOutput)
	}
	if result.Truncated != "" {
		lead += fmt.Sprintf("TRUNCATED: %s\n", result.Truncated)
	}
	if len(result.Skipped) > 0 {
		lead += "SKIPPED: " + skippedSummary(result.Skipped) + "\n"
	}
	for _, c := range result.Conflicts {
		lead += "CONFLICT: " + conflictSummary(c) + "\n"
	}
	// The empty-result message is printed below on its own; any other
	// message sits beside parts and leads them.
	if result.Message != "" && result.Message != noRelevantMessage {
		lead += "NOTE: " + result.Message + "\n"
	}
	if cost := costLine(result); cost != "" {
		lead += cost + "\n"
	}
	switch {
	case lead != "" && parts != "":
		return lead + "\n" + parts
	case result.Error != "":
		return lead
	case parts == "":
		return lead + noRelevantMessage + "\n"
	default:
		return parts
	}
}

// skippedSummary renders the skip counts as "2 dotfile, 1 not_text", in
// reason order.
func skippedSummary(skipped map[string]int) string {
	reasons := make([]string, 0, len(skipped))
	for r := range skipped {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	for i, r := range reasons {
		reasons[i] = fmt.Sprintf("%d %s", skipped[r], r)
	}
	return strings.Join(reasons, ", ")
}

func init() {
	RootCmd.AddCommand(newExtractRelevantCmd())
}

// cutAtRuneBoundary returns at most limit bytes of s, cut on the last
// character boundary at or below limit, so a cut never sends the model half
// of a multi-byte character.
func cutAtRuneBoundary(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}
