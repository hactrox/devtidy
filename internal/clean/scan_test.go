package clean

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, root, name, data string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-C", dir}, args...)...)
	if o, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s %v", args, o, err)
	}
}

func typescript(t *testing.T, dir string) {
	put(t, dir, "package.json", `{"name":"demo"}`)
	put(t, dir, "index.ts", "const a = 1")
	put(t, dir, "tsconfig.json", "{}")
	put(t, dir, "tsconfig.tsbuildinfo", `{"version":"5.8.3","fileNames":["index.ts"]}`)
}

// afterListing simulates a project change between the scan and the actual move.
type afterListing struct {
	output bytes.Buffer
	change func()
}

func (w *afterListing) Write(p []byte) (int, error) {
	n, err := w.output.Write(p)
	if w.change != nil && bytes.HasPrefix(p, []byte("Candidates: ")) {
		change := w.change
		w.change = nil
		change()
	}
	return n, err
}

func TestScanModesAndRechecks(t *testing.T) {
	for _, mode := range []string{"preview", "run", "changed", "index", "unignored", "replaced", "missing-config", "parent-link"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "project with spaces")
			typescript(t, dir)
			put(t, dir, ".gitignore", "*.tsbuildinfo\n")
			runGit(t, dir, "init", "-q")
			file := filepath.Join(dir, "tsconfig.tsbuildinfo")
			w := &afterListing{change: func() {
				switch mode {
				case "changed":
					put(t, dir, "tsconfig.tsbuildinfo", `{"version":"5.8.4","fileNames":["index.ts"]}`)
				case "index":
					runGit(t, dir, "add", "-f", "tsconfig.tsbuildinfo")
				case "unignored":
					put(t, dir, ".gitignore", "")
				case "replaced":
					b, err := os.ReadFile(file)
					if err != nil {
						t.Fatal(err)
					}
					if err = os.Rename(file, file+".old"); err != nil {
						t.Fatal(err)
					}
					put(t, dir, "tsconfig.tsbuildinfo", string(b))
				case "missing-config":
					if err := os.Remove(filepath.Join(dir, "tsconfig.json")); err != nil {
						t.Fatal(err)
					}
				case "parent-link":
					dst := filepath.Join(t.TempDir(), "other")
					if err := os.Rename(dir, dst); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(dst, dir); err != nil {
						t.Fatal(err)
					}
				}
			}}
			e := New(w)
			var moved []string
			e.Move = func(s string) error { moved = append(moved, s); return nil }
			err := e.Scan(root, mode != "preview")
			if !strings.Contains(w.output.String(), "Candidates: 1,") || !strings.Contains(w.output.String(), "project with spaces/tsconfig.tsbuildinfo") {
				t.Fatalf("missing candidate listing: %s", &w.output)
			}
			switch mode {
			case "preview":
				if err != nil || len(moved) != 0 {
					t.Fatalf("preview moved %v: %v", moved, err)
				}
			case "run":
				if err != nil || len(moved) != 1 || filepath.Base(moved[0]) != "tsconfig.tsbuildinfo" {
					t.Fatalf("expected a single move: %v, %v", moved, err)
				}
			default:
				if len(moved) != 0 || err == nil {
					t.Fatalf("unsafe move: %v, %v", moved, err)
				}
			}
		})
	}
}

func TestTrackedInHeadAndSourceInputsSurvive(t *testing.T) {
	dir := t.TempDir()
	typescript(t, dir)
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-qm", "test")
	runGit(t, dir, "rm", "-q", "--cached", "tsconfig.tsbuildinfo")
	put(t, dir, ".gitignore", "*.tsbuildinfo\n")
	var out bytes.Buffer
	e := New(&out)
	e.Move = func(string) error { t.Fatal("moved file present in HEAD"); return nil }
	if err := e.Scan(dir, true); err != nil || !strings.Contains(out.String(), "Candidates: 0,") {
		t.Fatalf("staged removal lost protection: %v %s", err, &out)
	}
}

func TestChangedDeepFileSkipsScannedDirectory(t *testing.T) {
	root := t.TempDir()
	put(t, root, "Cargo.toml", "[package]\nname='demo'\n")
	put(t, root, "src/lib.rs", "pub fn demo() {}")
	put(t, root, "target/debug/.fingerprint/demo/lib-demo", "abc")
	obj := "target/debug/deps/libdemo-0123456789abcdef.rlib"
	put(t, root, obj, "before")
	put(t, root, "target/debug/deps/demo-0123456789abcdef.d", "dep-info")
	w := &afterListing{change: func() { put(t, root, obj, "after!") }}
	e := New(w)
	e.Move = func(string) error { t.Fatal("moved an edited directory"); return nil }
	if err := e.Scan(root, true); err == nil || !strings.Contains(w.output.String(), "Candidates: 1,") {
		t.Fatalf("expected skip after deep file edit: %v %s", err, &w.output)
	}
}

func TestUnverifiedNodeAndUnscannedProjectsStay(t *testing.T) {
	root := t.TempDir()
	typescript(t, root)
	put(t, root, "node_modules/local/notes.txt", "user notes")
	w := &afterListing{change: func() { typescript(t, filepath.Join(root, "new project")) }}
	e := New(w)
	var moved []string
	e.Move = func(s string) error { moved = append(moved, s); return nil }
	if err := e.Scan(root, true); err != nil || len(moved) != 1 || filepath.Base(moved[0]) != "tsconfig.tsbuildinfo" || filepath.Base(filepath.Dir(moved[0])) == "new project" || !strings.Contains(w.output.String(), "Skipped") {
		t.Fatalf("moves=%v err=%v output=%s", moved, err, &w.output)
	}
}

func TestScanContinuesAfterTrashError(t *testing.T) {
	root := t.TempDir()
	typescript(t, filepath.Join(root, "a"))
	typescript(t, filepath.Join(root, "b"))
	var out bytes.Buffer
	e := New(&out)
	var calls int
	e.Move = func(path string) error {
		calls++
		if filepath.Base(filepath.Dir(path)) == "a" {
			return errors.New("trash unavailable")
		}
		return nil
	}
	if err := e.Scan(root, true); err == nil || calls != 2 || !strings.Contains(out.String(), "Moved: 1, skipped: 1") {
		t.Fatalf("calls=%d err=%v %s", calls, err, &out)
	}
}
