package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// docs/demo/render.sh is the one entry point that renders the demo GIF. vhs
// does not fail when the font the tape sets (`Set FontFamily "JetBrains Mono"`)
// is not installed: it silently records the session in a fallback serif font,
// and a demo GIF shipped that way (the reason this script exists). What this
// test defends is the script's font check: with a PATH whose fc-list lists no
// family at all, the script must exit non-zero naming the font, and it must do
// so before vhs (or the build) ever runs.
func TestRenderScriptFailsWhenJetBrainsMonoIsMissing(t *testing.T) {
	script := filepath.Join("..", "..", "docs", "demo", "render.sh")
	info, err := os.Stat(script)
	if err != nil {
		t.Fatalf("cannot stat %s: %v", script, err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("%s is not executable, so the docs cannot tell the reader to run it", script)
	}

	// The stub PATH: fc-list answers successfully with no family (fontconfig
	// present, font missing), the render tools are on PATH so the tool checks
	// pass and the failure can only come from the font check, and vhs and make
	// leave a trace if they are ever reached.
	dir := t.TempDir()
	writeRenderStub(t, dir, "fc-list", "exit 0\n")
	writeRenderStub(t, dir, "ttyd", "exit 0\n")
	writeRenderStub(t, dir, "ffmpeg", "exit 0\n")
	writeRenderStub(t, dir, "vhs", "touch \"$RENDER_STUB_VHS_RAN\"\nexit 0\n")
	// The font check must come before the build: a render that builds first
	// wastes a full compile on a render that was never going to happen.
	writeRenderStub(t, dir, "make", "echo \"render.sh ran make before failing on the font\" >&2\nexit 1\n")

	cmd := exec.Command(script)
	cmd.Env = []string{
		"PATH=" + dir + ":/usr/bin:/bin",
		"RENDER_STUB_VHS_RAN=" + filepath.Join(dir, "vhs-ran"),
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("render.sh exited 0 with a font list that has no JetBrains Mono; output:\n%s", out)
	}
	if !strings.Contains(string(out), "JetBrains Mono") {
		t.Errorf("render.sh failed without naming the missing font in its message; output:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "vhs-ran")); err == nil {
		t.Errorf("render.sh reached vhs although the font was missing; output:\n%s", out)
	}
}

// writeRenderStub puts an executable stub shell script named name into dir.
func writeRenderStub(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("cannot write the %s stub: %v", name, err)
	}
}
