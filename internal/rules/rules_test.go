package rules

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"testing"
)

func put(t *testing.T, root, path, content string) {
	t.Helper()
	path = filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func wantPaths(t *testing.T, root string, want ...string) {
	t.Helper()
	items, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Detect(root, items)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, c := range got {
		if c.Kind == "" {
			t.Fatalf("missing candidate kind: %+v", c)
		}
		rel, err := filepath.Rel(root, c.Path)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, filepath.ToSlash(rel))
	}
	sort.Strings(want)
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("got %q; want %q", paths, want)
	}
}

func TestCargoPreservesDeployLedgerAndIrregularProfiles(t *testing.T) {
	root := t.TempDir()
	put(t, root, "Cargo.toml", "[workspace]\n")
	put(t, root, "programs/demo/Cargo.toml", "[package]\nname='demo'\n")
	put(t, root, "programs/demo/src/lib.rs", "pub fn demo() {}")
	for _, p := range []string{"target/deploy/demo-keypair.json", "target/idl/demo.json", "target/types/demo.ts",
		".anchor/test-ledger/private", "target/debug/.fingerprint/demo/lib-demo",
		"target/debug/deps/demo-0123456789abcdef.d", "target/debug/deps/libdemo-0123456789abcdef.rlib",
		"target/release/.fingerprint/demo/lib-demo", "target/release/deps/demo-0123456789abcdef.d", "target/release/archive.txt",
		"target/sbpf-solana-solana/release/.fingerprint/demo/lib-demo",
		"target/sbpf-solana-solana/release/deps/demo-0123456789abcdef.d"} {
		put(t, root, p, "fixture")
	}
	wantPaths(t, root, "target/debug", "target/sbpf-solana-solana/release")
	put(t, root, "target/debug/deps/local-notes.md", "handwritten")
	wantPaths(t, root, "target/sbpf-solana-solana/release")
	if err := os.Remove(filepath.Join(root, "programs/demo/src/lib.rs")); err != nil {
		t.Fatal(err)
	}
	wantPaths(t, root)
}

func TestPythonChecksSourceAndTimestamp(t *testing.T) {
	root := t.TempDir()
	put(t, root, "mod.py", "v=7\n")
	st, err := os.Stat(filepath.Join(root, "mod.py"))
	if err != nil {
		t.Fatal(err)
	}
	hdr := make([]byte, 23)
	copy(hdr, []byte{0xa7, 0x0d, '\r', '\n'})
	binary.LittleEndian.PutUint32(hdr[8:], uint32(st.ModTime().Unix()))
	binary.LittleEndian.PutUint32(hdr[12:], uint32(st.Size()))
	hdr[16] = 0xe3
	file := "__pycache__/mod.cpython-311.pyc"
	put(t, root, file, string(hdr))
	put(t, root, "__pycache__/missing.cpython-311.pyc", string(hdr))
	wantPaths(t, root, file)
	put(t, root, "mod.py", "updated contents\n")
	wantPaths(t, root)
}

func TestNextAndTSSelectOnlyGeneratedFiles(t *testing.T) {
	root := t.TempDir()
	put(t, root, "package.json", `{"dependencies":{"next":"15" }}`)
	put(t, root, "pages/index.tsx", "export default 1")
	put(t, root, ".next/build-manifest.json", `{"pages":{"/":["static/chunks/a.js","../valuable.js","static/uploads/entry.js"]}}`)
	for _, path := range []string{".next/static/chunks/a.js", ".next/static/chunks/handwritten.js", ".next/static/uploads/entry.js",
		".next/server/runtime.json", ".next/uploads/take.mov", ".next/cache/images/asset", "valuable.js"} {
		put(t, root, path, "fixture")
	}
	put(t, root, ".next/cache/webpack/client-production/0.pack", "wpc\x01payload")
	put(t, root, ".next/cache/webpack/server-production/0.pack", "wpc\x01payload")
	put(t, root, ".next/cache/webpack/server-production/unmanaged.md", "private")
	put(t, root, "tsconfig.json", "{}")
	put(t, root, "tsconfig.tsbuildinfo", `{"version":"5.8.3","fileNames":["./pages/index.tsx"]}`)
	put(t, root, "unrelated.tsbuildinfo", `{"version":"5.8.3","fileNames":["./pages/index.tsx"]}`)
	wantPaths(t, root, ".next/static/chunks/a.js", ".next/cache/webpack/client-production", "tsconfig.tsbuildinfo")
}

func TestSolidityKeepsStaleOrOutsideSourceCaches(t *testing.T) {
	root := t.TempDir()
	put(t, root, "hardhat.config.ts", "// fixture")
	put(t, root, "src/A.sol", "contract A {}")
	put(t, root, "cache/solidity-files-cache.json", `{"_format":"hh-sol-cache-2","files":{"src/A.sol":{"contentHash":"a"}}}`)
	put(t, root, "cache_hardhat/solidity-files-cache.json", `{"_format":"hh-sol-cache-2","files":{"src/Gone.sol":{"contentHash":"a"}}}`)
	put(t, root, "artifacts/src/Gone.sol/Gone.json", "historical output")
	put(t, root, "out/src/Gone.sol/Gone.json", "historical output")
	wantPaths(t, root, "cache/solidity-files-cache.json")
	other := t.TempDir()
	put(t, other, "A.sol", "contract A {}")
	if err := os.Symlink(other, filepath.Join(root, "other")); err != nil {
		t.Fatal(err)
	}
	put(t, root, "cache/solidity-files-cache.json", `{"_format":"hh-sol-cache-2","files":{"other/A.sol":{"contentHash":"a"}}}`)
	wantPaths(t, root)
}

func TestGoRequiresCleanMatchingSourceAndBuildRevision(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a local fixture binary")
	}
	root := t.TempDir()
	run := func(command string, args ...string) {
		t.Helper()
		cmd := exec.Command(command, args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=", "GOOS="+runtime.GOOS,
			"GOARCH="+runtime.GOARCH, "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %s: %v", command, args, b, err)
		}
	}
	run("git", "init", "-q")
	run("git", "config", "user.name", "Fixture")
	run("git", "config", "user.email", "fixture@example.invalid")
	run("git", "config", "commit.gpgsign", "false")
	run("git", "config", "core.hooksPath", "/dev/null")
	put(t, root, "go.mod", "module example.com/fixture/v2\n\ngo 1.21\n")
	put(t, root, "main.go", "package main\nfunc main() {}\n")
	put(t, root, "cmd/worker/main.go", "package main\nfunc main() {}\n")
	put(t, root, ".gitignore", "/fixture\n/worker\n/bin/\n/Makefile\n")
	put(t, root, "Makefile", "build:\n\tgo build -o bin/local-worker ./cmd/worker\n")
	run("git", "add", ".")
	run("git", "commit", "-qm", "fixture")
	build := func(output, pkg string) {
		t.Helper()
		run("go", "build", "-buildvcs=true", "-o", output, pkg)
	}
	build("worker", "./cmd/worker")
	build("bin/local-worker", "./cmd/worker")
	wantPaths(t, root, "worker") // The recipe is still an ignored, untracked file.

	run("git", "add", "-f", "Makefile")
	run("git", "commit", "-qm", "declare build output")
	run("go", "build", "-buildvcs=true")
	build("bin/worker", "./cmd/worker")
	build("bin/worker-backup", "./cmd/worker")
	build("bin/local-worker", ".")
	wantPaths(t, root, "fixture", "bin/worker") // The declared output contains a different command.
	build("bin/local-worker", "./cmd/worker")
	wantPaths(t, root, "fixture", "bin/worker", "bin/local-worker")

	put(t, root, "cmd/worker/main.go", "package main\nfunc main(){println(1)}\n")
	wantPaths(t, root)
	build("bin/local-worker", "./cmd/worker")
	run("git", "restore", "cmd/worker/main.go")
	wantPaths(t, root, "fixture", "bin/worker")
	build("bin/local-worker", "./cmd/worker")
	run("git", "commit", "--allow-empty", "-qm", "new commit")
	wantPaths(t, root)
}
