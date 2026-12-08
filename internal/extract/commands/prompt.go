package commands

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/samestrin/llm-extract-axi/v2/pkg/llmapi"
	"github.com/samestrin/llm-extract-axi/v2/pkg/output"
)

// promptX holds the parsed --X flag of the prompt command. The names mirror
// the flag names, as the other commands' do.
var (
	promptText        string
	promptFile        string
	promptTemplate    string
	promptVars        []string
	promptStrip       bool
	promptInstruct    string
	promptOutput      string
	promptTimeout     int
	promptRetries     int
	promptRetryDelay  int
	promptMinLen      int
	promptMustContain []string
	promptNoErrorChk  bool
	promptCache       bool
	promptCacheTTL    int
	promptRefresh     bool
	promptFiles       []string
	promptGlob        string
	promptOutputDir   string
	promptOutputPat   string
	promptParallel    int
	promptSkipExist   bool
	promptJSON        bool
	promptMinimal     bool
)

// PromptResult is the single-prompt result: what was asked, how many attempts
// it took, whether it came from the cache, and the answer itself.
type PromptResult struct {
	Status string `json:"status,omitempty"`
	S      string `json:"s,omitempty"`
	// Attempts counts the model rounds tried, cache hits excluded.
	Attempts int   `json:"attempts,omitempty"`
	A        *int  `json:"a,omitempty"`
	Cached   bool  `json:"cached,omitempty"`
	Ca       *bool `json:"ca,omitempty"`
	CacheAge int   `json:"cache_age,omitempty"`
	CAg      *int  `json:"cag,omitempty"`
	// OutputFile is set when --output carried the answer; the response is
	// then in the file, not in Response.
	OutputFile   string `json:"output_file,omitempty"`
	OF           string `json:"of,omitempty"`
	OutputLength int    `json:"output_length,omitempty"`
	OL           *int   `json:"ol,omitempty"`
	Response     string `json:"response,omitempty"`
	R            string `json:"r,omitempty"`
	Error        string `json:"error,omitempty"`
	E            string `json:"e,omitempty"`
	// Model, ModelCalls and BytesSent describe the model calls made; a cache
	// hit made none and reports nothing.
	Model      string `json:"model,omitempty"`
	M          string `json:"m,omitempty"`
	ModelCalls *int64 `json:"model_calls,omitempty"`
	MC         *int64 `json:"mc,omitempty"`
	BytesSent  *int64 `json:"bytes_sent,omitempty"`
	BS         *int64 `json:"bs,omitempty"`
	// ProcessingTimeS bounds the whole run, cache reads and retries included.
	ProcessingTimeS float64  `json:"processing_time_s,omitempty"`
	PTS             *float64 `json:"pts,omitempty"`
	Help            []string `json:"help,omitempty"`
}

// PromptFileResult is one file of a batch run: its path, where its answer
// went, and its status. Status is success, skipped or failed.
type PromptFileResult struct {
	File       string `json:"file,omitempty"`
	F          string `json:"f,omitempty"`
	OutputFile string `json:"output_file,omitempty"`
	OF         string `json:"of,omitempty"`
	Status     string `json:"status,omitempty"`
	S          string `json:"s,omitempty"`
	Error      string `json:"error,omitempty"`
	E          string `json:"e,omitempty"`
}

// PromptBatchResult is the batch (--files / --glob) result: the per-file list
// plus the totals. Results keeps the input order, whatever --parallel ran.
type PromptBatchResult struct {
	TotalFiles      int                `json:"total_files,omitempty"`
	TF              *int               `json:"tf,omitempty"`
	ProcessedFiles  int                `json:"processed_files,omitempty"`
	PF              *int               `json:"pf,omitempty"`
	SkippedFiles    int                `json:"skipped_files,omitempty"`
	SF              *int               `json:"sf,omitempty"`
	FailedFiles     int                `json:"failed_files,omitempty"`
	FF              *int               `json:"ff,omitempty"`
	Results         []PromptFileResult `json:"results,omitempty"`
	R               []PromptFileResult `json:"r,omitempty"`
	Error           string             `json:"error,omitempty"`
	E               string             `json:"e,omitempty"`
	Model           string             `json:"model,omitempty"`
	M               string             `json:"m,omitempty"`
	ModelCalls      *int64             `json:"model_calls,omitempty"`
	MC              *int64             `json:"mc,omitempty"`
	BytesSent       *int64             `json:"bytes_sent,omitempty"`
	BS              *int64             `json:"bs,omitempty"`
	ProcessingTimeS float64            `json:"processing_time_s,omitempty"`
	PTS             *float64           `json:"pts,omitempty"`
	Help            []string           `json:"help,omitempty"`
}

// promptReqCount and promptReqBytes count the model requests one prompt run sent
// and the prompt bytes they carried, so the result's model_calls and
// bytes_sent report a spend the endpoint really saw. Reset per run.
var promptReqCount, promptReqBytes atomic.Int64

// resetPromptModelUse clears the per-run model counters.
func resetPromptModelUse() {
	promptReqCount.Store(0)
	promptReqBytes.Store(0)
}

// promptModelUse returns the model and byte count to report, or nothing when
// no request was written, so a cache hit or a run that never reached the
// model claims no spend.
func promptModelUse(model string) (string, *int64, *int64) {
	if promptReqCount.Load() <= 0 {
		return "", nil, nil
	}
	sent := promptReqBytes.Load()
	calls := promptReqCount.Load()
	return model, &calls, &sent
}

// newPromptCmd creates the prompt command: one command for a single prompt
// and for a batch over files, ported from llm-tools' prompt and foreach but
// speaking the model API directly instead of shelling out to a CLI.
func newPromptCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prompt",
		Short: "Run a prompt through the model API, with checks, retries and a cache",
		Long: `Run a prompt through the model API and return the answer.

One prompt: --prompt text, --file <file>, or --template <file>. [[var]]
placeholders in any of the three are filled from repeatable --var
key=value (or key=@file, whose value is the file's content; --strip trims
it); a placeholder nothing fills is a usage error before any model call, and
a value is substituted verbatim, never rescanned, so a value's own [[...]]
reaches the model as written. --instruction is the system prompt,
--output saves the answer to a file, --timeout bounds each attempt.

The answer is checked in code before it is accepted: --min-length,
repeatable --must-contain, and the error-pattern check (an answer whose
first 500 bytes look like an error report is refused; --no-error-check
turns that off). A failed check or model call is retried --retries times
with --retry-delay seconds doubling between attempts. A check still failed
after the last retry fails the run with a non-zero exit; it is never a
silent pass.

--cache stores the answer under the user cache directory, keyed by the model,
system and user prompt; --cache-ttl bounds its age and --refresh bypasses
it. A cached answer is checked again before it is returned.

Batch, replacing foreach: --files (repeatable or comma-separated, wildcards
expanded) or --glob runs the template once per file. Each file provides
CONTENT, FILEPATH, FILENAME, EXTENSION, DIRNAME, INDEX and TOTAL, beside the
--var values. Wildcard --files entries and --glob matches skip dotfiles and
credential-shaped names (a file named explicitly, without a wildcard, is
still read); each skipped match is a skipped row naming the reason.
--output-dir (required) receives each answer, named by
--output-pattern ({{name}}, {{ext}}, {{filename}}; default {{filename}}).
--parallel bounds the concurrent files, --skip-existing skips files whose
output already exists. The result is one list, per file: path, status,
output path and error. A failed file does not stop the others; the run
exits non-zero when any file failed.

Examples:
  llm-extract prompt --prompt "Summarize the AXI principles in one line"
  llm-extract prompt --file question.txt --instruction "Answer in JSON" -o answer.md
  llm-extract prompt --template review.md --var file=@src/main.go --strip --must-contain "verdict"
  llm-extract prompt --template review.md --var file=@src/main.go --retries 2 --retry-delay 0
  llm-extract prompt --template lint.md --files "src/*.go" --output-dir out --output-pattern "{{name}}-lint.md" --parallel 4
  llm-extract prompt --template lint.md --glob "docs/*.md" --output-dir out --skip-existing

API Configuration:
  Set the OPENAI_API_KEY or ANTHROPIC_API_KEY environment variable.
  Optionally set OPENAI_BASE_URL and OPENAI_MODEL for custom endpoints.
  ANTHROPIC_API_KEY needs OPENAI_BASE_URL: the client speaks the
  OpenAI-compatible API and never sends that key to the OpenAI default.`,
		Args:         noArgs,
		SilenceUsage: true,
		RunE:         runPrompt,
	}

	cmd.Flags().StringVar(&promptText, "prompt", "", "Direct prompt text")
	cmd.Flags().StringVar(&promptFile, "file", "", "Read the prompt from this file")
	cmd.Flags().StringVar(&promptTemplate, "template", "", "Template file with [[var]] placeholders")
	cmd.Flags().StringArrayVar(&promptVars, "var", nil, "Template variable, key=value or key=@file (repeatable)")
	cmd.Flags().BoolVar(&promptStrip, "strip", false, "Trim whitespace from @file variable values")
	cmd.Flags().StringVar(&promptInstruct, "instruction", "", "System prompt for the model")
	cmd.Flags().StringVarP(&promptOutput, "output", "o", "", "Save the answer to this file (default: stdout)")
	cmd.Flags().IntVar(&promptTimeout, "timeout", 60, "Timeout per model attempt in seconds")
	cmd.Flags().IntVar(&promptRetries, "retries", 0, "Retries after a failed attempt or failed check")
	cmd.Flags().IntVar(&promptRetryDelay, "retry-delay", 2, "Initial delay between attempts in seconds, doubling each attempt; 0 retries immediately")
	cmd.Flags().IntVar(&promptMinLen, "min-length", 0, "Minimum trimmed answer length in bytes")
	cmd.Flags().StringArrayVar(&promptMustContain, "must-contain", nil, "Text the answer must contain (repeatable)")
	cmd.Flags().BoolVar(&promptNoErrorChk, "no-error-check", false, "Skip the error-pattern check of the answer")
	cmd.Flags().BoolVar(&promptCache, "cache", false, "Cache the answer under the user cache directory")
	cmd.Flags().IntVar(&promptCacheTTL, "cache-ttl", 3600, "Cache entry lifetime in seconds")
	cmd.Flags().BoolVar(&promptRefresh, "refresh", false, "Bypass the cache and overwrite the entry")
	cmd.Flags().StringSliceVar(&promptFiles, "files", nil, "Files to run the template on (repeatable or comma-separated; wildcards expand)")
	cmd.Flags().StringVar(&promptGlob, "glob", "", "Glob pattern of files to run the template on")
	cmd.Flags().StringVar(&promptOutputDir, "output-dir", "", "Directory each batch answer is written to (required in batch mode)")
	cmd.Flags().StringVar(&promptOutputPat, "output-pattern", "", "Batch output file name, e.g. '{{name}}-out.md' ({{name}}, {{ext}}, {{filename}}; default {{filename}})")
	cmd.Flags().IntVar(&promptParallel, "parallel", 1, "Concurrent files in a batch run")
	cmd.Flags().BoolVar(&promptSkipExist, "skip-existing", false, "Skip batch files whose output file already exists")
	cmd.Flags().BoolVar(&promptJSON, "json", false, "Output as JSON")
	cmd.Flags().BoolVar(&promptMinimal, "min", false, "Output in minimal/token-optimized format")

	return cmd
}

func runPrompt(cmd *cobra.Command, args []string) error {
	start := time.Now()

	// Number and combination checks first: they decide which mode this run
	// is, and every later check is mode-specific.
	sources := 0
	for _, s := range []string{promptText, promptFile, promptTemplate} {
		if s != "" {
			sources++
		}
	}
	batch := promptGlob != "" || len(promptFiles) > 0
	if sources == 0 && !batch {
		return output.UsageError(errors.New("must specify one of: --prompt, --file, --template (or --files/--glob for a batch)"))
	}
	if sources > 1 {
		return output.UsageError(errors.New("cannot specify more than one prompt source: --prompt, --file or --template"))
	}
	if batch {
		if promptTemplate == "" {
			return output.UsageError(errors.New("--files/--glob needs --template"))
		}
		if promptText != "" || promptFile != "" {
			return output.UsageError(errors.New("--files/--glob runs the template per file, so --prompt and --file cannot be combined with it"))
		}
		if promptOutputDir == "" {
			return output.UsageError(errors.New("--output-dir is required with --files/--glob"))
		}
		if promptOutput != "" {
			return output.UsageError(errors.New("--output names one file and cannot be combined with --files/--glob; use --output-dir"))
		}
	} else if promptOutputDir != "" || promptOutputPat != "" || promptParallel != 1 || promptSkipExist {
		return output.UsageError(errors.New("--output-dir, --output-pattern, --parallel and --skip-existing belong to --files/--glob batch runs"))
	}
	// Bad numbers are refused before any model call, as the other commands
	// refuse theirs.
	if err := atLeast("timeout", promptTimeout, 1); err != nil {
		return err
	}
	if err := atLeast("parallel", promptParallel, 1); err != nil {
		return err
	}
	if err := atLeast("cache-ttl", promptCacheTTL, 1); err != nil {
		return err
	}
	for _, n := range []struct {
		flag string
		val  int
	}{{"retries", promptRetries}, {"retry-delay", promptRetryDelay}, {"min-length", promptMinLen}} {
		if n.val < 0 {
			return output.UsageError(fmt.Errorf("invalid argument %q for \"--%s\" flag: must be 0 or more", fmt.Sprint(n.val), n.flag))
		}
	}
	if promptOutput != "" {
		if err := checkWritable("-o", promptOutput); err != nil {
			return err
		}
	}

	// The variables are read and checked before any model call: a value
	// that cannot be read or a placeholder that is never filled is the
	// caller's to fix, not a run failure.
	vars, err := parsePromptVars(promptVars, promptStrip)
	if err != nil {
		return err
	}

	// Load API configuration; a missing key or a misrouted one is a usage
	// error, the same ErrAPIKeyRequired / ErrBaseURLRequired path the other
	// model commands take.
	config := llmapi.GetAPIConfig()
	if err := config.Validate(); err != nil {
		return err
	}
	client := newLLMClient(config)

	resetPromptModelUse()

	if batch {
		return runPromptBatch(cmd, config, client, vars, start)
	}
	return runPromptSingle(cmd, config, client, vars, start)
}

// runPromptSingle runs one prompt, with the cache, the retries and the
// checks, and prints the result.
func runPromptSingle(cmd *cobra.Command, config *llmapi.APIConfig, client *llmapi.LLMClient, vars map[string]string, start time.Time) error {
	prompt, err := buildSinglePrompt(vars)
	if err != nil {
		return err
	}

	result := PromptResult{}
	answer, attempts, cached, cacheAge, err := askPrompt(cmd.Context(), client, config, prompt)
	result.Attempts = attempts
	result.Cached = cached
	result.CacheAge = cacheAge
	if err != nil {
		result.Status = "failed"
		result.Error = err.Error()
	} else {
		result.Status = "success"
		result.Response = answer
		result.OutputLength = len(answer)
		if promptOutput != "" {
			if werr := os.WriteFile(promptOutput, []byte(answer), 0o644); werr != nil {
				return fmt.Errorf("failed to write output: %w", werr)
			}
			result.OutputFile = promptOutput
		}
	}
	result.ProcessingTimeS = time.Since(start).Seconds()
	result.Model, result.ModelCalls, result.BytesSent = promptModelUse(config.Model)
	if GlobalAXIOutput {
		result.Help = promptHelp(result)
	}

	if err := outputPromptResult(cmd, result); err != nil {
		return err
	}
	if result.Error != "" {
		err := errors.New(result.Error)
		// Only a result printed on stdout counts as reported: --json prints
		// it even with -o, but otherwise -o sends it to the file, so run()
		// prints the error (under --axi the -o branch is silent).
		if promptOutput == "" || promptJSON {
			return reportedError{err}
		}
		return err
	}
	return nil
}

// buildSinglePrompt assembles the user prompt from --prompt, --file or
// --template, then fills the --var values into it and refuses a placeholder
// nothing fills: --var applies to every source, so it is never parsed and
// then silently ignored, and no source is sent with an [[var]] its caller
// left unfilled.
func buildSinglePrompt(vars map[string]string) (string, error) {
	var source string
	switch {
	case promptText != "":
		source = promptText
	case promptFile != "":
		b, err := os.ReadFile(promptFile)
		if err != nil {
			return "", output.UsageError(fmt.Errorf("failed to read prompt file: %w", err))
		}
		source = string(b)
	default:
		b, err := os.ReadFile(promptTemplate)
		if err != nil {
			return "", output.UsageError(fmt.Errorf("failed to read template: %w", err))
		}
		source = string(b)
	}
	// The check runs on the text before substitution: a variable value that
	// itself holds [[...]] is data, not a placeholder to fill, so it reaches
	// the model as written, like a batch file's own placeholders do.
	if missing := unfilledPromptVars(source, vars); len(missing) > 0 {
		return "", output.UsageError(fmt.Errorf("prompt variable(s) not provided: %s", strings.Join(missing, ", ")))
	}
	return substitutePromptVars(source, vars), nil
}

// askPrompt answers one prompt: the cache first, then up to 1 + retries
// attempts, each answer checked in code. It returns the answer, how many
// attempts it took, whether it came from the cache and the cache's age.
func askPrompt(ctx context.Context, client *llmapi.LLMClient, config *llmapi.APIConfig, prompt string) (answer string, attempts int, cached bool, cacheAge int, err error) {
	var key string
	if promptCache {
		key = promptCacheKey(config.Model, promptInstruct, prompt)
		if !promptRefresh {
			if hit, age, ok := loadPromptCache(key, promptCacheTTL); ok {
				// A cached answer is checked again: the same key can be
				// asked with stricter checks than the run that filled it.
				if verr := validatePromptAnswer(hit); verr == nil {
					return hit, 0, true, age, nil
				}
			}
		}
	}

	lastErr := error(nil)
	for attempt := 0; attempt <= promptRetries; attempt++ {
		attempts++
		resp, cerr := sendPromptRequest(ctx, client, prompt, promptTimeout)
		if cerr != nil {
			lastErr = cerr
		} else if verr := validatePromptAnswer(resp); verr != nil {
			lastErr = verr
		} else {
			if promptCache {
				// A cache write that fails must not turn a good answer into
				// a failure: the answer is real, only the next run's shortcut
				// is lost. The cache is best effort and says so nowhere,
				// because it never changes what this run returns.
				_ = savePromptCache(key, resp)
			}
			return resp, attempts, false, 0, nil
		}
		if attempt < promptRetries {
			select {
			case <-ctx.Done():
				return "", attempts, false, 0, fmt.Errorf("run cancelled: %w", ctx.Err())
			case <-time.After(time.Duration(promptRetryDelay) * time.Duration(1<<attempt) * time.Second):
			}
		}
	}
	return "", attempts, false, 0, fmt.Errorf("prompt failed after %d attempt(s): %w", attempts, lastErr)
}

// validatePromptAnswer runs the deterministic answer checks: the error
// patterns, --min-length and --must-contain, in that order. nil means the
// answer is acceptable.
func validatePromptAnswer(answer string) error {
	if !promptNoErrorChk {
		if bad, pattern := answerLooksLikeAnError(answer); bad {
			return fmt.Errorf("answer contains error pattern %q in its first 500 bytes", pattern)
		}
	}
	trimmed := strings.TrimSpace(answer)
	if promptMinLen > 0 && len(trimmed) < promptMinLen {
		return fmt.Errorf("answer too short (%d < %d bytes)", len(trimmed), promptMinLen)
	}
	for _, required := range promptMustContain {
		if !strings.Contains(answer, required) {
			return fmt.Errorf("answer missing required text: %q", required)
		}
	}
	return nil
}

// answerErrorPatterns are the fragments the error check looks for, ported
// from llm-tools' checkErrorPatterns: the shape an error report takes when a
// model answers with one instead of the asked content.
var answerErrorPatterns = []string{
	"ERROR:",
	"FAILED:",
	"Exception:",
	"Traceback (most recent",
	"panic:",
	"fatal error:",
}

// answerLooksLikeAnError reports whether the first 500 bytes of answer hold
// one of the error patterns. Only the head is checked: an answer that quotes
// an error later in its body is content, not a failure.
func answerLooksLikeAnError(answer string) (bool, string) {
	head := strings.ToLower(answer)
	if len(head) > 500 {
		head = head[:500]
	}
	for _, pattern := range answerErrorPatterns {
		if strings.Contains(head, strings.ToLower(pattern)) {
			return true, pattern
		}
	}
	return false, ""
}

// sendPromptRequest makes one model attempt under the per-attempt timeout
// and counts it in model_calls and bytes_sent when the request was written
// to the endpoint: a request written may cost, one that never connected did
// not, so a model that was never reached is not reported as used.
func sendPromptRequest(ctx context.Context, client *llmapi.LLMClient, prompt string, timeout int) (string, error) {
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
	answer, err := client.CompleteWithContext(callCtx, promptInstruct, prompt)
	if n := sent.Load(); n > 0 {
		promptReqCount.Add(n)
		promptReqBytes.Add(n * int64(len(promptInstruct)+len(prompt)))
	}
	return answer, err
}

// parsePromptVars turns the --var arguments into a map, reading key=@file
// values from their files. A malformed entry or an unreadable file is a
// usage error: a prompt built without one of its values is not a prompt the
// caller asked for.
func parsePromptVars(raw []string, strip bool) (map[string]string, error) {
	vars := make(map[string]string, len(raw))
	for _, v := range raw {
		key, value, ok := strings.Cut(v, "=")
		if !ok || key == "" {
			return nil, output.UsageError(fmt.Errorf("--var %q must be key=value or key=@file", v))
		}
		if path, isFile := strings.CutPrefix(value, "@"); isFile {
			b, err := os.ReadFile(path)
			if err != nil {
				return nil, output.UsageError(fmt.Errorf("failed to read variable file %s: %w", path, err))
			}
			value = string(b)
			if strip {
				value = strings.TrimSpace(value)
			}
		}
		vars[key] = value
	}
	return vars, nil
}

// unsubstitutedVarRe matches a [[name]] placeholder.
var unsubstitutedVarRe = regexp.MustCompile(`\[\[(\w+)\]\]`)

// substitutePromptVars fills every [[key]] in template whose key is in vars,
// in one pass over the original text: each match is replaced with its value
// verbatim and a replacement is never rescanned, so a value that itself
// holds [[...]] (a file's content among them) reaches the model exactly as
// written, and the result never depends on map iteration order. A match with
// no value is copied unchanged, for the caller's unfilled check to find.
func substitutePromptVars(template string, vars map[string]string) string {
	var b strings.Builder
	last := 0
	for _, m := range unsubstitutedVarRe.FindAllStringSubmatchIndex(template, -1) {
		b.WriteString(template[last:m[0]])
		if value, ok := vars[template[m[2]:m[3]]]; ok {
			b.WriteString(value)
		} else {
			b.WriteString(template[m[0]:m[1]])
		}
		last = m[1]
	}
	b.WriteString(template[last:])
	return b.String()
}

// unfilledPromptVars lists the [[name]] placeholders in text that vars hold
// no value for, in order of first appearance, so the error names them
// without duplicates.
func unfilledPromptVars(text string, vars map[string]string) []string {
	seen := map[string]bool{}
	var missing []string
	for _, m := range unsubstitutedVarRe.FindAllStringSubmatch(text, -1) {
		if _, ok := vars[m[1]]; !ok && !seen[m[1]] {
			seen[m[1]] = true
			missing = append(missing, m[1])
		}
	}
	return missing
}

// promptCacheKey hashes the model, the system prompt and the user prompt:
// everything that changes the answer a cache entry holds.
func promptCacheKey(model, system, user string) string {
	sum := sha256.Sum256([]byte(model + "\x00" + system + "\x00" + user))
	return hex.EncodeToString(sum[:])
}

// promptCacheDir is the user cache directory this command caches answers
// under, never the repo: os.UserCacheDir honours XDG_CACHE_HOME on Linux,
// ~/Library/Caches on macOS and LocalAppData elsewhere.
func promptCacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("cannot find the user cache directory: %w", err)
	}
	dir := filepath.Join(base, "llm-extract", "prompt")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("cannot create the prompt cache directory: %w", err)
	}
	return dir, nil
}

// loadPromptCache returns the cached answer for key when it is present and
// no older than ttl seconds.
func loadPromptCache(key string, ttl int) (answer string, age int, ok bool) {
	dir, err := promptCacheDir()
	if err != nil || key == "" {
		return "", 0, false
	}
	info, err := os.Stat(filepath.Join(dir, key))
	if err != nil {
		return "", 0, false
	}
	age = int(time.Since(info.ModTime()).Seconds())
	if age > ttl {
		return "", 0, false
	}
	b, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil {
		return "", 0, false
	}
	return string(b), age, true
}

// savePromptCache stores answer under key.
func savePromptCache(key, answer string) error {
	dir, err := promptCacheDir()
	if err != nil || key == "" {
		return err
	}
	return os.WriteFile(filepath.Join(dir, key), []byte(answer), 0o644)
}

// promptBatchBuiltIns are the placeholders every batch file provides.
var promptBatchBuiltIns = map[string]bool{"CONTENT": true, "FILENAME": true, "FILEPATH": true, "EXTENSION": true, "DIRNAME": true, "INDEX": true, "TOTAL": true}

// promptBatchVars merges the --var values with the built-ins one file
// provides; the built-ins win, as they did when they were substituted
// first. promptFileTemplate fills them all in one pass over the template,
// so a file's content (inserted for [[CONTENT]]) is never rescanned and its
// own [[...]] placeholders reach the model as written.
func promptBatchVars(vars map[string]string, path, content string, index, total int) map[string]string {
	merged := make(map[string]string, len(vars)+len(promptBatchBuiltIns))
	for k, v := range vars {
		merged[k] = v
	}
	base := filepath.Base(path)
	merged["CONTENT"] = content
	merged["FILENAME"] = base
	merged["FILEPATH"] = path
	merged["EXTENSION"] = filepath.Ext(base)
	merged["DIRNAME"] = filepath.Dir(path)
	merged["INDEX"] = fmt.Sprintf("%d", index)
	merged["TOTAL"] = fmt.Sprintf("%d", total)
	return merged
}

// promptBatchMissingVars lists the custom placeholders a batch template
// needs that no --var fills: the built-ins each file provides are never
// missing, and a provided custom var is not missing either.
func promptBatchMissingVars(template string, vars map[string]string) []string {
	provided := make(map[string]string, len(vars)+len(promptBatchBuiltIns))
	for k, v := range vars {
		provided[k] = v
	}
	for k := range promptBatchBuiltIns {
		provided[k] = ""
	}
	return unfilledPromptVars(template, provided)
}

// runPromptBatch runs the template once per file, in parallel, and prints
// one result list. A failed file never stops the others.
func runPromptBatch(cmd *cobra.Command, config *llmapi.APIConfig, client *llmapi.LLMClient, vars map[string]string, start time.Time) error {
	b, err := os.ReadFile(promptTemplate)
	if err != nil {
		return output.UsageError(fmt.Errorf("failed to read template: %w", err))
	}
	template := string(b)

	files, err := promptBatchFiles()
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no files to process")
	}
	if missing := promptBatchMissingVars(template, vars); len(missing) > 0 {
		return output.UsageError(fmt.Errorf("prompt variable(s) not provided: %s", strings.Join(missing, ", ")))
	}
	// The output directory is created before any model call, so a path that
	// cannot hold the answers is the caller's to fix, not a per-file
	// failure after the model has been paid.
	if err := os.MkdirAll(promptOutputDir, 0o755); err != nil {
		return output.UsageError(fmt.Errorf("cannot create --output-dir: %w", err))
	}

	// The files the run processes: the entries the wildcard name guard did
	// not skip. INDEX and TOTAL count these, the files the template runs on;
	// a guard-skipped match is not one of them.
	var items []interface{}
	for _, e := range files {
		if e.skip == "" {
			items = append(items, e.path)
		}
	}
	// indexOf names each file's 1-based position for [[INDEX]]; the items
	// are unique after dedup, so the path is the key.
	indexOf := make(map[string]int, len(items))
	for i, item := range items {
		indexOf[item.(string)] = i + 1
	}
	processor := llmapi.NewBatchProcessor(client, promptParallel)
	results := processor.ProcessItems(cmd.Context(), items, func(ctx context.Context, c *llmapi.LLMClient, item interface{}) (interface{}, error) {
		path := item.(string)
		return processPromptFile(ctx, config, c, template, vars, path, indexOf[path], len(items))
	})

	// The entries keep the input order: a guard-skipped match is a skipped
	// row where it matched, and the processed rows follow the items' order,
	// which ProcessItems returns indexed, not finish order.
	batch := PromptBatchResult{TotalFiles: len(files), Results: make([]PromptFileResult, 0, len(files))}
	next := 0
	for _, e := range files {
		if e.skip != "" {
			batch.SkippedFiles++
			batch.Results = append(batch.Results, PromptFileResult{File: e.path, Status: "skipped", Error: "skipped: " + e.skip})
			continue
		}
		r := results[next]
		next++
		fileRes, _ := r.Output.(PromptFileResult)
		if r.Error != nil {
			// processPromptFile reports a failed file as an output value
			// and an error together, so the list keeps the file and its
			// reason while ProcessItems records the failure.
			if fileRes.Status == "" {
				fileRes.Status = "failed"
			}
			if fileRes.File == "" {
				fileRes.File = fmt.Sprint(r.Input)
			}
			fileRes.Error = r.Error.Error()
		}
		switch fileRes.Status {
		case "success":
			batch.ProcessedFiles++
		case "skipped":
			batch.SkippedFiles++
		default:
			batch.FailedFiles++
		}
		batch.Results = append(batch.Results, fileRes)
	}
	if batch.ProcessedFiles == 0 && batch.FailedFiles == 0 && batch.SkippedFiles > 0 {
		batch.Error = fmt.Sprintf("no files to process: all %d matched files were skipped as dotfiles, .env files or credential-named files; name a file explicitly in --files to read it", batch.SkippedFiles)
	}

	if batch.FailedFiles > 0 {
		var failures []string
		for _, r := range batch.Results {
			if r.Status == "failed" {
				failures = append(failures, fmt.Sprintf("%s: %s", r.File, r.Error))
			}
		}
		batch.Error = fmt.Sprintf("%d of %d files failed: %s", batch.FailedFiles, len(files), dirFailureList(batch.FailedFiles, failures))
	}
	batch.ProcessingTimeS = time.Since(start).Seconds()
	batch.Model, batch.ModelCalls, batch.BytesSent = promptModelUse(config.Model)
	if GlobalAXIOutput {
		batch.Help = promptBatchHelp(batch)
	}

	if err := outputPromptBatchResult(cmd, batch); err != nil {
		return err
	}
	if batch.Error != "" {
		// The list on stdout already carries the error, whichever the mode:
		// a batch failure is a partial result, not a bare failure.
		return reportedError{errors.New(batch.Error)}
	}
	return nil
}

// promptBatchEntry is one file of a batch run: process it, or skip it with
// the reason (a wildcard match the name guard refused).
type promptBatchEntry struct {
	path string
	skip string // "" to process; otherwise why the file is skipped
}

// promptBatchFiles collects the files a batch run is to process: each --files
// entry (comma-separated, wildcards expanded) plus every --glob match,
// deduplicated in first-seen order. A wildcard or glob match that is a
// dotfile or credential-shaped name is skipped: a wildcard can match .env
// or credentials.json without anyone choosing it, so those matches are
// guarded the way extract-relevant's directory runs guard them, while a
// file named explicitly (no wildcard) keeps today's behaviour: the caller
// spelled it out.
func promptBatchFiles() ([]promptBatchEntry, error) {
	var files []promptBatchEntry
	seen := map[string]bool{}
	add := func(path string, guarded bool) {
		path = filepath.Clean(path)
		if seen[path] {
			return
		}
		seen[path] = true
		if guarded {
			if reason := wildcardNameSkip(path); reason != "" {
				files = append(files, promptBatchEntry{path: path, skip: reason})
				return
			}
		}
		files = append(files, promptBatchEntry{path: path})
	}
	for _, entry := range promptFiles {
		for _, path := range strings.Split(entry, ",") {
			path = strings.TrimSpace(path)
			if path == "" {
				continue
			}
			if strings.ContainsAny(path, "*?[") {
				matches, err := filepath.Glob(path)
				if err != nil {
					return nil, output.UsageError(fmt.Errorf("invalid file pattern %q: %w", path, err))
				}
				for _, m := range matches {
					add(m, true)
				}
				continue
			}
			if _, err := os.Stat(path); err != nil {
				return nil, output.UsageError(fmt.Errorf("cannot read %s: %w", path, err))
			}
			add(path, false)
		}
	}
	if promptGlob != "" {
		matches, err := filepath.Glob(promptGlob)
		if err != nil {
			return nil, output.UsageError(fmt.Errorf("invalid glob pattern: %w", err))
		}
		for _, m := range matches {
			add(m, true)
		}
	}
	return files, nil
}

// wildcardNameSkip reports why a wildcard or glob match is not sent to the
// model, or "" to read it: a dotfile, an *.env file, or a name shaped like a
// credential. It mirrors the name rules extract-relevant's directory runs
// apply (isCredentialName plus the .env suffix the text-extension list
// refuses); a file named explicitly in --files is never guarded.
func wildcardNameSkip(path string) string {
	name := filepath.Base(path)
	switch {
	case strings.HasPrefix(name, "."):
		return "dotfile"
	case strings.EqualFold(filepath.Ext(name), ".env"):
		return "env file"
	case isCredentialName(name):
		return "credential-named file"
	}
	return ""
}

// processPromptFile runs the template on one file: read it, build the
// prompt, answer it with the retries and checks, and write the answer to
// its output file. It returns the per-file result; an error marks the file
// failed while the returned result still carries its path and output path.
func processPromptFile(ctx context.Context, config *llmapi.APIConfig, client *llmapi.LLMClient, template string, vars map[string]string, path string, index, total int) (PromptFileResult, error) {
	res := PromptFileResult{File: path, OutputFile: promptBatchOutputPath(path), Status: "failed"}

	if promptSkipExist {
		if _, err := os.Stat(res.OutputFile); err == nil {
			res.Status = "skipped"
			return res, nil
		}
	}

	content, err := os.ReadFile(path)
	if err != nil {
		res.Error = fmt.Sprintf("failed to read file: %v", err)
		return res, errors.New(res.Error)
	}

	prompt := promptFileTemplate(template, path, string(content), vars, index, total)
	answer, _, _, _, err := askPrompt(ctx, client, config, prompt)
	if err != nil {
		res.Error = err.Error()
		return res, errors.New(res.Error)
	}
	if err := os.WriteFile(res.OutputFile, []byte(answer), 0o644); err != nil {
		res.Error = fmt.Sprintf("failed to write output: %v", err)
		return res, errors.New(res.Error)
	}
	res.Status = "success"
	return res, nil
}

// promptFileTemplate fills the batch built-ins and the custom vars in one
// pass over the template.
func promptFileTemplate(template, path, content string, vars map[string]string, index, total int) string {
	return substitutePromptVars(template, promptBatchVars(vars, path, content, index, total))
}

// promptBatchOutputPath names the output file for input: --output-pattern
// with {{name}}, {{ext}} and {{filename}} applied, the input's own name by
// default, under --output-dir.
func promptBatchOutputPath(input string) string {
	base := filepath.Base(input)
	ext := filepath.Ext(base)
	name := strings.TrimSuffix(base, ext)
	pattern := promptOutputPat
	if pattern == "" {
		pattern = "{{filename}}"
	}
	pattern = strings.ReplaceAll(pattern, "{{name}}", name)
	pattern = strings.ReplaceAll(pattern, "{{ext}}", ext)
	pattern = strings.ReplaceAll(pattern, "{{filename}}", base)
	return filepath.Join(promptOutputDir, pattern)
}

// outputPromptResult prints the single-prompt result in the active mode.
// With --output the answer is already in the file (runPromptSingle wrote it),
// so stdout carries the result without the answer in the modes whose stdout
// is one document, and a summary line block under --plain; without --output
// the answer itself is the payload.
func outputPromptResult(cmd *cobra.Command, result PromptResult) error {
	final := result
	if promptMinimal {
		attempts := result.Attempts
		cached := result.Cached
		cacheAge := result.CacheAge
		length := result.OutputLength
		pts := result.ProcessingTimeS
		final = PromptResult{
			S:    result.Status,
			A:    &attempts,
			Ca:   &cached,
			CAg:  &cacheAge,
			OF:   result.OutputFile,
			OL:   &length,
			R:    result.Response,
			E:    result.Error,
			M:    result.Model,
			MC:   result.ModelCalls,
			BS:   result.BytesSent,
			PTS:  &pts,
			Help: result.Help,
		}
	}

	if promptOutput != "" {
		if GlobalAXIOutput || promptJSON {
			// A failed run under --axi is reported by run()'s error document;
			// printing the result as well would put two documents on stdout.
			if GlobalAXIOutput && result.Error != "" {
				return nil
			}
			ack := final
			ack.Response, ack.R = "", ""
			return promptFormatter(cmd).Print(ack, nil)
		}
		// Under --plain a failed run prints nothing here: run()'s Error line
		// is the whole failure, and no file was written to summarise.
		if result.Error == "" {
			_, _ = fmt.Fprint(cmd.OutOrStdout(), plainPromptAck(result))
		}
		return nil
	}

	return promptFormatter(cmd).Print(final, func(w io.Writer, _ interface{}) {
		_, _ = fmt.Fprint(w, plainPromptResult(result))
	})
}

// promptFormatter builds this command's formatter for stdout.
func promptFormatter(cmd *cobra.Command) *output.Formatter {
	return output.New(promptJSON, promptMinimal, cmd.OutOrStdout())
}

// plainPromptResult renders the --plain output: the answer on success, the
// failure lines on a failed run.
func plainPromptResult(result PromptResult) string {
	if result.Error != "" {
		s := fmt.Sprintf("ERROR: %s\n", result.Error)
		if result.Attempts > 0 {
			s += fmt.Sprintf("ATTEMPTS: %d\n", result.Attempts)
		}
		return s
	}
	return result.Response
}

// plainPromptAck is the --plain --output summary: where the answer went and
// what it cost, never the answer itself.
func plainPromptAck(result PromptResult) string {
	s := fmt.Sprintf("Answer written to: %s\n", result.OutputFile)
	s += fmt.Sprintf("Attempts: %d\n", result.Attempts)
	if result.Cached {
		s += fmt.Sprintf("Cached: true (age %ds)\n", result.CacheAge)
	}
	s += fmt.Sprintf("Answer length: %d\n", result.OutputLength)
	s += fmt.Sprintf("Processing time: %.2fs\n", result.ProcessingTimeS)
	if result.ModelCalls != nil && result.BytesSent != nil {
		s += fmt.Sprintf("model_calls: %d, bytes_sent: %d\n", *result.ModelCalls, *result.BytesSent)
	}
	return s
}

// outputPromptBatchResult prints the batch result in the active mode.
func outputPromptBatchResult(cmd *cobra.Command, result PromptBatchResult) error {
	final := result
	if promptMinimal {
		tf, pf, sf, ff := result.TotalFiles, result.ProcessedFiles, result.SkippedFiles, result.FailedFiles
		minResults := make([]PromptFileResult, len(result.Results))
		for i, r := range result.Results {
			minResults[i] = PromptFileResult{F: r.File, OF: r.OutputFile, S: r.Status, E: r.Error}
		}
		pts := result.ProcessingTimeS
		final = PromptBatchResult{
			TF:  &tf,
			PF:  &pf,
			SF:  &sf,
			FF:  &ff,
			R:   minResults,
			E:   result.Error,
			M:   result.Model,
			MC:  result.ModelCalls,
			BS:  result.BytesSent,
			PTS: &pts,
		}
	}
	return promptFormatter(cmd).Print(final, func(w io.Writer, _ interface{}) {
		_, _ = fmt.Fprint(w, plainPromptBatchResult(result))
	})
}

// plainPromptBatchResult renders the --plain batch output: the totals, then
// the failed files with their reasons. The per-file list is in the
// structured modes; the plain totals carry the failure list so nothing is
// lost.
func plainPromptBatchResult(result PromptBatchResult) string {
	s := fmt.Sprintf("Files: %d processed, %d skipped, %d failed, %d total\n",
		result.ProcessedFiles, result.SkippedFiles, result.FailedFiles, result.TotalFiles)
	if result.ModelCalls != nil && result.BytesSent != nil {
		s += fmt.Sprintf("model_calls: %d, bytes_sent: %d\n", *result.ModelCalls, *result.BytesSent)
	}
	s += fmt.Sprintf("Processing time: %.2fs\n", result.ProcessingTimeS)
	if result.Error != "" {
		s += fmt.Sprintf("ERROR: %s\n", result.Error)
	}
	return s
}

// promptHelp is the help[] block under --axi for one prompt: what to run
// next after a failure, a cache hit or a successful answer.
func promptHelp(result PromptResult) []string {
	const usage = "Run 'llm-extract prompt --help' for usage"
	switch {
	case result.Error != "":
		return []string{"Fix the cause named in the error, then run the command again", usage}
	case result.Cached:
		return []string{"Force a fresh model call with --refresh", "Save the answer with --output <file>", usage}
	default:
		return []string{"Save the answer with --output <file>", "Run it over files with --files or --glob and --output-dir", usage}
	}
}

// promptBatchHelp is the help[] block under --axi for a batch run.
func promptBatchHelp(result PromptBatchResult) []string {
	const usage = "Run 'llm-extract prompt --help' for usage"
	switch {
	case result.Error != "":
		return []string{"Fix the cause named in the failed file's error, then run the command again; --skip-existing keeps the files that already succeeded", usage}
	default:
		return []string{"Re-run without --skip-existing to redo every output", usage}
	}
}

func init() {
	RootCmd.AddCommand(newPromptCmd())
}
