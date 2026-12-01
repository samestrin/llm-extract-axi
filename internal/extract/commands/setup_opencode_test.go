package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The OpenCode target writes a plugin for the V2 plugin API, documented at
// https://opencode.ai/docs/build/plugins/server (local plugins load from
// .opencode/plugins/: https://opencode.ai/docs/build/plugins#load). The
// byte-for-byte contract with the committed plugin is defended by
// TestSetupOpenCodeWritesCommittedPlugin below.

func openCodePluginPath(dir string) string {
	return filepath.Join(dir, ".opencode", "plugins", "llm-extract.js")
}

// committedOpenCodePlugin is the expected plugin for a binary on PATH.
func committedOpenCodePlugin(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "integrations", "opencode", "llm-extract.js"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// pluginFor is the committed plugin with its command literal pointed at cmd.
func pluginFor(t *testing.T, cmd string) []byte {
	t.Helper()
	want := committedOpenCodePlugin(t)
	from := []byte(`const command = "llm-extract"`)
	if bytes.Count(want, from) != 1 {
		t.Fatalf("committed plugin does not hold exactly one %s", from)
	}
	return bytes.Replace(want, from, []byte("const command = "+strconv.Quote(cmd)), 1)
}

// Defends: the default run must register OpenCode too, writing the plugin
// once and naming it, byte for byte the plugin committed under integrations/,
// so a reviewer sees exactly what lands in a user's project.
func TestSetupOpenCodeWritesCommittedPlugin(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	out, code := setupRun(t, home, "--dir", dir)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	path := openCodePluginPath(dir)
	if n := strings.Count(out, "wrote "+path); n != 1 {
		t.Errorf("output names %s %d times:\n%s", path, n, out)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := committedOpenCodePlugin(t); !bytes.Equal(got, want) {
		t.Errorf("plugin differs from integrations/opencode/llm-extract.js:\n%s", got)
	}
}

// Defends: a second run must leave the plugin byte-for-byte alone.
func TestSetupOpenCodeUnchangedOnRerun(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	setupRun(t, home, "--dir", dir)
	path := openCodePluginPath(dir)
	st1, _ := os.Stat(path)

	out, code := setupRun(t, home, "--dir", dir)
	if code != 0 || !strings.Contains(out, "unchanged "+path) || strings.Contains(out, "wrote ") {
		t.Fatalf("second run exit %d: %s", code, out)
	}
	st2, _ := os.Stat(path)
	if !st1.ModTime().Equal(st2.ModTime()) {
		t.Error("second run rewrote the plugin")
	}
}

// Defends: off PATH the plugin must run the binary by absolute path, after a
// move a rerun must point it at the new path, and once the binary is on PATH
// the bare name comes back. The path goes into a JS string, not a shell, so
// a space or quote in it must not be shell-quoted.
func TestSetupOpenCodeRepairedAfterMove(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	path := openCodePluginPath(dir)
	oldExe := filepath.Join(t.TempDir(), "old tools", "llm-extract")
	newExe := filepath.Join(t.TempDir(), `it's "new"`, "llm-extract")

	if out, code := setupRunAt(t, home, oldExe, "--dir", dir); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, pluginFor(t, oldExe)) {
		t.Fatalf("first run plugin does not run %s:\n%s", oldExe, got)
	}

	out, code := setupRunAt(t, home, newExe, "--dir", dir)
	if code != 0 || !strings.Contains(out, "wrote "+path) {
		t.Fatalf("after move exit %d: %s", code, out)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, pluginFor(t, newExe)) {
		t.Errorf("plugin after move does not run %s:\n%s", newExe, got)
	}
	if out, _ := setupRunAt(t, home, newExe, "--dir", dir); !strings.Contains(out, "unchanged "+path) {
		t.Errorf("rerun at the new path changed the plugin: %s", out)
	}

	setupRun(t, home, "--dir", dir)
	if got, _ := os.ReadFile(path); !bytes.Equal(got, committedOpenCodePlugin(t)) {
		t.Errorf("plugin after install on PATH does not run llm-extract by name:\n%s", got)
	}
}

// Defends: --dry-run covers the OpenCode target and writes nothing.
func TestSetupOpenCodeDryRun(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	out, code := setupRun(t, home, "--dir", dir, "--target", "opencode", "--dry-run")
	if code != 0 || !strings.Contains(out, "would write "+openCodePluginPath(dir)) {
		t.Fatalf("exit %d: %s", code, out)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("dry run created %v", entries)
	}
}

// Defends: --target opencode writes only the plugin, and the other targets
// do not write it.
func TestSetupTargetOpenCodeOnly(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	if out, code := setupRun(t, home, "--dir", dir, "--target", "opencode"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 || entries[0].Name() != ".opencode" {
		t.Errorf("--target opencode wrote %v", entries)
	}
	if _, err := os.Stat(openCodePluginPath(dir)); err != nil {
		t.Errorf("plugin not written: %v", err)
	}

	dir2 := t.TempDir()
	setupRun(t, home, "--dir", dir2, "--target", "claude,codex")
	if _, err := os.Stat(filepath.Join(dir2, ".opencode")); err == nil {
		t.Error("--target claude,codex wrote .opencode")
	}
}

// Defends: a hand-edited plugin is ours to manage, so a rerun restores it
// rather than reporting it set up.
func TestSetupOpenCodeRestoresEditedPlugin(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	setupRun(t, home, "--dir", dir)
	path := openCodePluginPath(dir)
	_ = os.WriteFile(path, []byte("edited"), 0o644)
	if out, _ := setupRun(t, home, "--dir", dir); !strings.Contains(out, "wrote "+path) {
		t.Errorf("edited plugin not restored: %s", out)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, committedOpenCodePlugin(t)) {
		t.Error("restored plugin differs from the committed one")
	}
}

// Defends: an unreadable plugin path is an error, and no other target is
// written either.
func TestSetupOpenCodeReportsUnreadablePlugin(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(openCodePluginPath(dir), 0o755)
	if _, code := setupRun(t, home, "--dir", dir); code == 0 {
		t.Error("exit 0 when the plugin path is a directory")
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude")); err == nil {
		t.Error(".claude written despite failure")
	}
}

// Defends the emitted plugin's behaviour, not just its bytes: one session runs
// the command once, a new session runs it again, and a failed command becomes
// an explicit event.system error instead of disappearing from the session.
func TestOpenCodePluginSessionHook(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("Node.js is required to execute the OpenCode plugin test: %v", err)
	}

	dir := t.TempDir()
	command := filepath.Join(dir, "stub-command")
	stub := `#!/bin/sh
printf 'call\n' >> "$CALL_LOG"
if [ -f "$FAIL_FLAG" ]; then
  printf 'stub stdout\n'
  printf 'stub stderr\n' >&2
  exit 17
fi
printf 'home view\n'
`
	if err := os.WriteFile(command, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	writes, err := planOpenCode(dir, command)
	if err != nil {
		t.Fatal(err)
	}
	if len(writes) != 1 {
		t.Fatalf("planOpenCode returned %d writes, want 1", len(writes))
	}
	if err := os.MkdirAll(filepath.Dir(writes[0].path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(writes[0].path, writes[0].data, 0o644); err != nil {
		t.Fatal(err)
	}

	driver := `import { writeFileSync } from "node:fs"
import { pathToFileURL } from "node:url"

const { default: plugin } = await import(pathToFileURL(process.argv[2]).href)
let contextHook
const ctx = {
  location: { directory: process.argv[3] },
  session: { hook: async (name, fn) => {
    if (name !== "context") throw new Error("unexpected hook " + name)
    contextHook = fn
  } },
}
await plugin.setup(ctx)
async function fire(sessionID) {
  const event = { sessionID, system: [] }
  await contextHook(event)
  return event.system
}
const first = await fire("session-one")
const cached = await fire("session-one")
const missed = await fire("session-two")
writeFileSync(process.env.FAIL_FLAG, "fail")
const failed = await fire("session-three")
console.log(JSON.stringify({ first, cached, missed, failed }))
`
	driverPath := filepath.Join(dir, "driver.mjs")
	if err := os.WriteFile(driverPath, []byte(driver), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, driverPath, writes[0].path, dir)
	cmd.Env = append(os.Environ(), "CALL_LOG="+calls, "FAIL_FLAG="+filepath.Join(dir, "fail"))
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("Node.js plugin driver did not finish within 30s:\n%s", out)
	}
	if err != nil {
		t.Fatalf("Node.js plugin driver failed: %v\n%s", err, out)
	}

	var result struct {
		First, Cached, Missed, Failed []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &result); err != nil {
		t.Fatalf("decoding Node.js driver output %q: %v", out, err)
	}
	for name, system := range map[string][]struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{"first": result.First, "cached": result.Cached, "missed": result.Missed} {
		if len(system) != 1 || system[0].Type != "text" || system[0].Text != "home view" {
			t.Errorf("%s event.system = %+v, want one home-view text entry", name, system)
		}
	}
	if len(result.Failed) != 1 || result.Failed[0].Type != "text" ||
		!strings.HasPrefix(result.Failed[0].Text, "llm-extract failed at session start: ") ||
		!strings.Contains(result.Failed[0].Text, "stub stdout") ||
		!strings.Contains(result.Failed[0].Text, "stub stderr") {
		t.Errorf("failure event.system = %+v, want the command failure and its output", result.Failed)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(log), "call\n"); got != 3 {
		t.Errorf("stub command ran %d times, want 3: once for the cached session, once for its cache miss, and once for the failure", got)
	}
}
