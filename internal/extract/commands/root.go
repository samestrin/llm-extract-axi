// Package commands holds the llm-extract command tree.
package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	goaxi "github.com/samestrin/go-axi"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/samestrin/llm-extract-axi/v2/internal/support/fetch"
	"github.com/samestrin/llm-extract-axi/v2/pkg/llmapi"
	"github.com/samestrin/llm-extract-axi/v2/pkg/output"
)

// Version is stamped at build time by the Makefile with
// -X github.com/samestrin/llm-extract-axi/v2/internal/extract/commands.Version.
// It lives here rather than on main because the cobra root reads it. When
// ldflags did not set it, ResolveVersion reads the go install module version.
var Version = "dev"

// BareVersion returns v without a leading "v", so a `git describe` stamp such
// as v1.0.1 prints as 1.0.1.
func BareVersion(v string) string { return strings.TrimPrefix(v, "v") }

// IsVersionFlag reports whether arg is one of the version flags, -v, -V or
// --version.
func IsVersionFlag(arg string) bool {
	return arg == "-v" || arg == "-V" || arg == "--version"
}

// GlobalAXIOutput is true when this run prints TOON: the default, turned off
// by --plain, --axi=false or a command's --json. The root's PersistentPreRunE
// sets it once the flags are parsed, and it reaches every command through
// output.SetDefaultAXI rather than a per-command flag, because each command
// builds its own formatter with output.New(json, min, w).
var GlobalAXIOutput bool

// plainOutput and axiOutput hold --plain and --axi as parsed. --axi is kept so
// existing callers do not break: on it selects the default, and --axi=false
// is --plain.
var (
	plainOutput bool
	axiOutput   = true
)

// errPlainJSON is the usage error for asking for text and JSON at once.
var errPlainJSON = errors.New("--plain (or --axi=false) and --json cannot be used together: pick one")

// RootCmd is the base command when called without any subcommands.
var RootCmd = &cobra.Command{
	Use:   "llm-extract",
	Short: "Fetch outside content and reduce it to what an agent needs",
	Long: `llm-extract pulls only what an agent needs from a large file or a web
page, without filling its context. It uses the network or a model only
when it has to, and says so.`,
	// NoArgs, because a root with no Run accepts any argument and prints help
	// with exit 0: a mistyped command would then look like success.
	Args:          cobra.NoArgs,
	SilenceErrors: true,
	SilenceUsage:  true,
	// Published unconditionally, including when TOON is off: assigning only
	// true would leave the previous in-process run's setting in place.
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		plain := plainOutput || !axiOutput
		jsonOut := false
		if f := cmd.Flags().Lookup("json"); f != nil {
			jsonOut = f.Value.String() == "true"
		}
		if plain && jsonOut {
			return output.UsageError(errPlainJSON)
		}
		GlobalAXIOutput = !plain && !jsonOut
		output.SetDefaultAXI(GlobalAXIOutput)
		return nil
	},
	// A bare run shows content, not help: where the binary is, what it does,
	// and which commands reach outside. --help still prints help.
	RunE: func(cmd *cobra.Command, args []string) error {
		return printHome(cmd.OutOrStdout())
	},
}

// reach is one row of the home view's network and model table. Keep it in
// step with the README section "Which commands reach outside".
type reach struct{ command, network, model string }

var reachTable = []reach{
	{"fetch", "always (fetches the URL)", "never"},
	{"extract-links", "always (fetches the URL)", "only with --context (LLM link ranking)"},
	{"extract-relevant", "only when --path is a URL", "always (--context is required)"},
	{"prompt", "never", "always (a prompt source is required)"},
	{"setup", "never", "never"},
}

// executable locates the running binary; a variable so tests can stub it.
var executable = os.Executable

// homeAbout is the home view's one-sentence description.
const homeAbout = "Fetch outside content and reduce it to what an agent needs."

// reachRow is one row of the home view's reach table under --axi.
type reachRow struct {
	Command string `json:"command"`
	Network string `json:"network"`
	Model   string `json:"model"`
}

// homeView is the bare-run payload under --axi: identity, the reach table and
// the configuration a run would use. The API key is reported as set or not and
// never carried, and the base URL has passed through redactURL.
type homeView struct {
	Bin       string     `json:"bin"`
	About     string     `json:"about"`
	Reach     []reachRow `json:"reach"`
	APIKeySet bool       `json:"api_key_set"`
	// APIConfigError is why a key that is set cannot be used, such as an
	// Anthropic key with no OPENAI_BASE_URL to send it to.
	APIConfigError string `json:"api_config_error,omitempty"`
	Model          string `json:"model"`
	BaseURL        string `json:"base_url"`
	FetchMaxBytes  int    `json:"fetch_max_bytes"`
}

// homeHelp is the help[] block of the home view under --axi.
var homeHelp = []string{
	"Fetch a page: llm-extract fetch <url>",
	"List a page's links: llm-extract extract-links --url <url>",
	"Pull what matters from a file or URL: llm-extract extract-relevant --path <path> --context <text>",
	"Ask a model directly: llm-extract prompt --prompt <text>",
	"Flags for any command: llm-extract <command> --help",
}

// buildHomeView reads the process's own path, HOME and environment: no
// network, no model.
func buildHomeView() homeView {
	view := homeView{About: homeAbout}
	if exe, err := executable(); err != nil {
		view.Bin = fmt.Sprintf("unknown (%v)", err)
	} else {
		home, _ := os.UserHomeDir()
		view.Bin = tildeHome(exe, home)
	}
	for _, r := range reachTable {
		view.Reach = append(view.Reach, reachRow{r.command, r.network, r.model})
	}
	cfg := llmapi.GetAPIConfig()
	view.APIKeySet = cfg.APIKey != ""
	if err := cfg.Validate(); err != nil && view.APIKeySet {
		view.APIConfigError = err.Error()
	}
	view.Model = cfg.Model
	view.BaseURL = redactURL(cfg.BaseURL)
	view.FetchMaxBytes = fetch.LoadConfig().MaxBodyBytes
	return view
}

// printHome writes the bare-run view: TOON with a help[] block by default, a
// table under --plain.
func printHome(w io.Writer) error {
	view := buildHomeView()
	if GlobalAXIOutput {
		// Assembled first and written once, so a failed help block never
		// leaves a payload on stdout that decodes without it.
		var doc bytes.Buffer
		if err := output.EncodeAXI(&doc, view); err != nil {
			return err
		}
		if err := goaxi.WriteHelp(&doc, homeHelp); err != nil {
			return err
		}
		_, err := w.Write(doc.Bytes())
		return err
	}
	keyState := "not set (prompt, extract-relevant and extract-links --context need one)"
	if view.APIKeySet {
		keyState = "set"
	}
	if view.APIConfigError != "" {
		keyState = "set, but unusable: " + view.APIConfigError
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "llm-extract\t%s\n", view.Bin)
	_, _ = fmt.Fprintln(tw, view.About)
	_, _ = fmt.Fprintln(tw)
	_, _ = fmt.Fprintln(tw, "command\tnetwork\tmodel")
	for _, r := range view.Reach {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", r.Command, r.Network, r.Model)
	}
	_, _ = fmt.Fprintln(tw)
	_, _ = fmt.Fprintf(tw, "api key\t%s\n", keyState)
	_, _ = fmt.Fprintf(tw, "model\t%s\n", view.Model)
	_, _ = fmt.Fprintf(tw, "base url\t%s\n", view.BaseURL)
	_, _ = fmt.Fprintf(tw, "fetch max bytes\t%d\n", view.FetchMaxBytes)
	_, _ = fmt.Fprintln(tw)
	_, _ = fmt.Fprintln(tw, "Run 'llm-extract --help' for flags, or 'llm-extract <command> --help'.")
	return tw.Flush()
}

// redactURL returns the scheme, host and path of raw, dropping userinfo,
// query and fragment, where a password or token may sit. A value that does
// not parse as an absolute URL is not echoed, since the secret is still in it.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "(not a valid URL)"
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}

// tildeHome replaces a leading home directory in path with ~. A directory
// that only shares home's prefix, such as /home/sam2 for /home/sam, is left
// alone.
func tildeHome(path, home string) string {
	if home == "" {
		return path
	}
	home = filepath.Clean(home)
	if path == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return path
}

func init() {
	RootCmd.PersistentFlags().BoolVar(&plainOutput, "plain", false, "Output as text instead of TOON")
	RootCmd.PersistentFlags().BoolVar(&axiOutput, "axi", true, "Output as TOON, the default (--axi=false is --plain)")
}

// Execute runs the root command against the process arguments and exits.
func Execute() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the command tree once and returns the process exit code: 2 for
// a malformed invocation such as an unknown flag or command, 1 for a command
// that ran and failed. output.ExitCodeFor draws that line.
func run(args []string, stdout, stderr io.Writer) int {
	// RootCmd is a package singleton and pflag leaves a flag untouched when it
	// is absent, so a second in-process run would inherit the first one's
	// flags. The shipped binary runs once per process; tests do not.
	resetFlags(RootCmd)
	// The pre-run publishes the encoding only for a run that reaches a
	// command, and a test may then call a command directly; it should find
	// the zero state, not the last run's.
	defer func() {
		GlobalAXIOutput = false
		output.SetDefaultAXI(false)
	}()
	// A lone version flag is answered here, because cobra's own flag knows
	// only --version and would reject -V.
	if len(args) == 1 && IsVersionFlag(args[0]) {
		_, _ = fmt.Fprintln(stdout, BareVersion(ResolveVersion(Version)))
		return 0
	}
	RootCmd.Version = BareVersion(ResolveVersion(Version))
	RootCmd.SetVersionTemplate("{{.Version}}\n")
	RootCmd.SetArgs(args)
	RootCmd.SetOut(stdout)
	RootCmd.SetErr(stderr)
	initCompletionCmd(RootCmd)
	cmd, err := RootCmd.ExecuteC()
	if err == nil {
		return 0
	}
	code := output.ExitCodeFor(err)
	// The error is on stdout in the encoding a success would have used, so a
	// caller reading one stream learns that the command failed and why; stderr
	// is left for diagnostics. A result that already carries its error is not
	// printed twice: two documents would not decode as one.
	var reported reportedError
	if errors.As(err, &reported) {
		return code
	}
	format, minimal := errorFormat(cmd, args, code)
	switch format {
	case formatTOON:
		_ = output.EncodeAXI(stdout, axiErrorDoc(cmd, err, code))
	case formatJSON:
		// The shape of Formatter.PrintError, built here because PrintError's
		// writer is the command's, not run()'s: under --min the keys are
		// abbreviated and the document is one line, as a minimal result is.
		var doc []byte
		if minimal {
			doc, _ = json.Marshal(map[string]any{"err": true, "msg": err.Error()})
		} else {
			doc, _ = json.MarshalIndent(map[string]any{"error": true, "message": err.Error()}, "", "  ")
		}
		_, _ = fmt.Fprintln(stdout, string(doc))
	default:
		_, _ = fmt.Fprintf(stdout, "Error: %v\n", err)
	}
	return code
}

// errInvalidURL is the error for a URL that is not http or https. It is a
// rejected argument value, so it exits 2: the same invocation never succeeds.
var errInvalidURL = output.UsageError(errors.New("invalid URL: must start with http:// or https://"))

// noArgs is the Args check for a subcommand that takes no arguments. cobra's
// NoArgs reports an extra argument as an unknown command, so the error listed
// subcommands (none) instead of the flags; this reports the wrong number of
// arguments, marked as a usage error (exit 2), as fetch's check does.
func noArgs(cmd *cobra.Command, args []string) error {
	if err := cobra.ExactArgs(0)(cmd, args); err != nil {
		return output.UsageError(err)
	}
	return nil
}

// reportedError is an error a command has already printed as part of its
// result. It still sets the exit code, and run() does not print it again.
type reportedError struct{ error }

func (e reportedError) Unwrap() error { return e.error }

// outFormat is the encoding a run prints in.
type outFormat int

const (
	formatTOON outFormat = iota
	formatJSON
	formatPlain
)

// errorFormat returns the encoding this run's error is printed in. On a
// malformed invocation parsing may have stopped before the last format flag,
// so the parsed flags can be stale and the arguments are scanned instead, last
// occurrence winning. Otherwise the parsed flags are the answer, read here
// rather than from GlobalAXIOutput: cobra checks the argument count before the
// pre-run publishes it. minimal reports --min, which only JSON acts on.
func errorFormat(cmd *cobra.Command, args []string, code int) (format outFormat, minimal bool) {
	if code == int(goaxi.ExitUsage) {
		return argsFormat(cmd, args)
	}
	set := func(name string) bool {
		f := cmd.Flags().Lookup(name)
		return f != nil && f.Value.String() == "true"
	}
	minimal = set("min")
	if plainOutput || !axiOutput {
		return formatPlain, minimal
	}
	if set("json") {
		return formatJSON, minimal
	}
	return formatTOON, minimal
}

// argsFormat scans args for the format flags the way pflag would read them
// and applies the pre-run's rule: TOON unless --plain, --axi=false or --json.
// --plain wins over --json, so the usage error for asking for both is text.
// The last occurrence of each flag wins, a value after = is a bool, nothing
// after "--" is a flag, and the argument after a flag that takes a value is
// that value, not a flag, so `--url --plain` leaves --plain off. cmd is the
// command the run reached; its flags, own and inherited, say which ones take a
// value. --json is read wherever it appears, even on a command that lacks it:
// the caller asked for JSON, and an unknown --json is still a JSON caller.
// --min is read the same way and returned as minimal.
func argsFormat(cmd *cobra.Command, args []string) (format outFormat, minimal bool) {
	takesValue := func(f *pflag.Flag) bool { return f != nil && f.NoOptDefVal == "" }
	lookup := func(name string) *pflag.Flag {
		if f := cmd.Flags().Lookup(name); f != nil {
			return f
		}
		return cmd.InheritedFlags().Lookup(name)
	}
	shorthand := func(c string) *pflag.Flag {
		if f := cmd.Flags().ShorthandLookup(c); f != nil {
			return f
		}
		return cmd.InheritedFlags().ShorthandLookup(c)
	}
	// boolArg reads a bool flag written as --name or --name=value; an
	// unparsable value is reported as its own usage error, and leaves the
	// flag where it was.
	boolArg := func(a, name string, cur bool) bool {
		if a == "--"+name {
			return true
		}
		if v, ok := strings.CutPrefix(a, "--"+name+"="); ok {
			if b, err := strconv.ParseBool(v); err == nil {
				return b
			}
		}
		return cur
	}
	plain, axi, jsonOut, minOut := false, true, false, false
scan:
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			break scan
		case a == "--plain" || strings.HasPrefix(a, "--plain="):
			plain = boolArg(a, "plain", plain)
		case a == "--axi" || strings.HasPrefix(a, "--axi="):
			axi = boolArg(a, "axi", axi)
		case a == "--json" || strings.HasPrefix(a, "--json="):
			jsonOut = boolArg(a, "json", jsonOut)
		case a == "--min" || strings.HasPrefix(a, "--min="):
			minOut = boolArg(a, "min", minOut)
		case strings.HasPrefix(a, "--"):
			if !strings.Contains(a, "=") && takesValue(lookup(a[2:])) {
				i++
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// A shorthand group such as -abc: the first letter that takes a
			// value takes the rest of the group, or the next argument when it
			// is the last letter.
			group := a[1:]
			for j := 0; j < len(group); j++ {
				f := shorthand(group[j : j+1])
				if f == nil {
					break
				}
				if takesValue(f) {
					if j == len(group)-1 {
						i++
					}
					break
				}
			}
		}
	}
	switch {
	case plain || !axi:
		return formatPlain, minOut
	case jsonOut:
		return formatJSON, minOut
	}
	return formatTOON, minOut
}

// axiErrorDoc builds the TOON error for err: the {error, message} shape of
// Formatter.PrintError, plus what a caller needs to correct itself. A
// malformed invocation lists what cmd accepts; every error carries help[].
func axiErrorDoc(cmd *cobra.Command, err error, code int) map[string]any {
	doc := map[string]any{"error": true, "message": err.Error()}
	usage := "Run '" + cmd.CommandPath() + " --help' for usage"
	var help []string
	var failed *fetchFailure
	switch {
	case strings.Contains(err.Error(), "unknown command "):
		doc["commands"] = commandNames(cmd)
		help = []string{"Run '" + cmd.CommandPath() + " --help' to see the commands"}
	// The key-configuration cases come before the generic usage case: they
	// are usage errors themselves (exit 2), and the generic line would
	// swallow their specific advice. The advice states the pairing rule, so
	// following it cannot fail again with ErrBaseURLRequired.
	case errors.Is(err, llmapi.ErrAPIKeyRequired):
		help = []string{"Set OPENAI_API_KEY, or ANTHROPIC_API_KEY with OPENAI_BASE_URL, then run the command again", usage}
	case errors.Is(err, llmapi.ErrBaseURLRequired):
		help = []string{"Set OPENAI_BASE_URL to the OpenAI-compatible endpoint the ANTHROPIC_API_KEY belongs to, or set OPENAI_API_KEY instead, then run the command again", usage}
	// A bad URL is a usage error too, and its advice is more specific than
	// the generic list of flags.
	case errors.Is(err, errInvalidURL):
		help = []string{"Pass a URL that starts with http:// or https://", usage}
	// A failed fetch is a run error, and --help says nothing about a 404 or a
	// dead host; the failure names its own next step first.
	case errors.As(err, &failed):
		help = []string{failed.nextStep(), usage}
	case code == int(goaxi.ExitUsage):
		doc["flags"] = flagNames(cmd)
		if cmd.HasAvailableSubCommands() {
			doc["commands"] = commandNames(cmd)
		}
		help = []string{usage}
	default:
		help = []string{usage}
	}
	doc["help"] = help
	return doc
}

// commandNames lists the commands a caller can run under cmd.
func commandNames(cmd *cobra.Command) []string {
	var names []string
	for _, c := range cmd.Commands() {
		if c.IsAvailableCommand() {
			names = append(names, c.Name())
		}
	}
	return names
}

// flagNames lists every flag cmd accepts, its own and those it inherits, as
// --name, sorted.
func flagNames(cmd *cobra.Command) []string {
	seen := map[string]bool{}
	var names []string
	add := func(f *pflag.Flag) {
		if f.Hidden || seen[f.Name] {
			return
		}
		seen[f.Name] = true
		names = append(names, "--"+f.Name)
	}
	cmd.LocalFlags().VisitAll(add)
	cmd.InheritedFlags().VisitAll(add)
	sort.Strings(names)
	return names
}

// resetFlags returns every flag on c and its subcommands to its default. A
// flag that was not Changed is reset too: its variable can still hold a value
// written by a command built outside this tree, and the pre-run reads the
// variable, not Changed.
func resetFlags(c *cobra.Command) {
	reset := func(f *pflag.Flag) {
		// Set on a slice flag appends once the flag has been set, so slices
		// are replaced wholesale instead.
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			_ = sv.Replace(splitDefault(f.DefValue))
		} else {
			_ = f.Value.Set(f.DefValue)
		}
		f.Changed = false
	}
	c.Flags().VisitAll(reset)
	c.PersistentFlags().VisitAll(reset)
	for _, sub := range c.Commands() {
		resetFlags(sub)
	}
}

// splitDefault turns a slice flag's DefValue, such as "[a,b]" or "[]", back
// into its elements.
func splitDefault(def string) []string {
	def = strings.TrimSuffix(strings.TrimPrefix(def, "["), "]")
	if def == "" {
		return nil
	}
	return strings.Split(def, ",")
}
