//go:build unix

package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// assertCannotWriteOutputDirectory checks the CLI boundary: an output probe
// failure is a usage error naming the output's directory, never the random
// temporary file used to test it.
func assertCannotWriteOutputDirectory(t *testing.T, dst, want string) {
	t.Helper()
	src, _ := extractingFile(t, "the extracted passage")
	code, stdout, stderr := runCLI(t, "extract-relevant", "--path", src, "--context", "c", "-o", dst, "--plain")
	if code != 2 {
		t.Errorf("exit %d, want 2:\n%s", code, stdout)
	}
	if !strings.Contains(stdout, want) {
		t.Errorf("stdout does not contain %q:\n%s", want, stdout)
	}
	if strings.Contains(stdout, ".llm-extract-check") {
		t.Errorf("stdout names the temporary probe instead of the directory:\n%s", stdout)
	}
	if stderr != "" {
		t.Errorf("stderr is not empty: %q", stderr)
	}
}

// Defends the missing-parent error: CreateTemp's PathError used to replace the
// useful directory with a random .llm-extract-check filename.
func TestCheckWritableMissingDirectoryNamesDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	dst := filepath.Join(dir, "out.md")
	want := fmt.Sprintf("cannot write -o %s: directory %s does not exist", dst, dir)
	assertCannotWriteOutputDirectory(t, dst, want)
}

// Defends the permission error against the same probe-name leak. Root ignores
// the directory mode, so this case can only run as an unprivileged user.
func TestCheckWritableReadOnlyDirectoryNamesDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores the read-only directory mode")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	dst := filepath.Join(dir, "out.md")
	want := fmt.Sprintf("cannot write -o %s: directory %s is not writable", dst, dir)
	assertCannotWriteOutputDirectory(t, dst, want)
}

// Defends causes other than missing or unwritable directories: the underlying
// error text is kept, but its PathError operation and path are not.
func TestCheckWritableParentFileNamesDirectory(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "parent")
	if err := os.WriteFile(parent, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(parent, "out.md")
	want := fmt.Sprintf("cannot write -o %s: directory %s: not a directory", dst, parent)
	assertCannotWriteOutputDirectory(t, dst, want)
}

// Defends the successful probe's cleanup: checking a good output path creates
// no visible or hidden file and leaves the directory empty.
func TestCheckWritableRemovesProbe(t *testing.T) {
	dir := t.TempDir()
	if err := checkWritable("-o", filepath.Join(dir, "out.md")); err != nil {
		t.Fatalf("checkWritable on a good path failed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("checkWritable left files behind: %v", entries)
	}
}
