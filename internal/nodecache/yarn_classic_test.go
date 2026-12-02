package nodecache

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestYarnClassicReference(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "project")
	write(t, filepath.Join(project, "package.json"), []byte(`{"name":"test-project","version":"1.0.0","dependencies":{"probe":"^1.0.0"}}`))
	root, err := boundary(project)
	if err != nil {
		t.Fatal(err)
	}
	cli, err := yarnClassicCLI(root, "")
	if err != nil {
		t.Skip(err)
	}
	node, err := installedTool("node", root)
	if err != nil {
		t.Skip(err)
	}

	var archive bytes.Buffer
	z := gzip.NewWriter(&archive)
	w := tar.NewWriter(z)
	for _, file := range []struct {
		name, text string
		mode       int64
	}{
		{"package.json", `{"name":"probe","version":"1.0.0","bin":{"probe":"probe.js"}}`, 0644},
		{"probe.js", "#!/usr/bin/env node\n", 0755},
	} {
		if err := w.WriteHeader(&tar.Header{Name: "package/" + file.name, Mode: file.mode, Size: int64(len(file.text))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(file.text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha512.Sum512(archive.Bytes())
	refHash := sha1.Sum(archive.Bytes()) // Conventional Yarn URL fragment, not the trust anchor.
	lock := fmt.Sprintf("# yarn lockfile v1\n\nprobe@^1.0.0:\n  version \"1.0.0\"\n  resolved \"https://registry.yarnpkg.com/probe/-/probe-1.0.0.tgz#%x\"\n  integrity sha512-%s\n", refHash, base64.StdEncoding.EncodeToString(sum[:]))
	write(t, filepath.Join(project, "yarn.lock"), []byte(lock))
	write(t, filepath.Join(dir, "mirror", "probe-1.0.0.tgz"), archive.Bytes())
	rc := filepath.Join(dir, "offline.rc")
	write(t, rc, []byte("yarn-offline-mirror \"./mirror\"\n"))
	cache := filepath.Join(dir, "user-cache")
	t.Setenv("YARN_CACHE_FOLDER", cache)
	t.Setenv("npm_config_cache", filepath.Join(dir, "empty-npm-cache"))
	// A normal install (scripts enabled) fully populates the fixture, independently
	// of the verifier. Keep Yarn's cache from this install as the sole archive source.
	cmd := exec.Command(node, cli, "install", "--offline", "--frozen-lockfile", "--non-interactive", "--no-default-rc", "--use-yarnrc", rc, "--cache-folder", cache)
	cmd.Dir = project
	cmd.Env, err = childEnv(dir, node)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(cmd.Env, "YARN_IGNORE_PATH=1", "DISABLE_V8_COMPILE_CACHE=1")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install fixture: %v: %s", err, b)
	}
	// Offline mirror fetches do not consistently retain the original tarball in
	// the cache, so supply the same file that an online Yarn fetch would retain.
	lockedTarball := filepath.Join(cache, "v6", fmt.Sprintf("npm-probe-1.0.0-%x-integrity", refHash), "node_modules", "probe", ".yarn-tarball.tgz")
	write(t, lockedTarball, archive.Bytes())
	if ok, reason := Verify(project); !ok {
		t.Fatalf("unmodified Yarn tree rejected: %s", reason)
	}
	actual := filepath.Join(project, "node_modules")
	marker := filepath.Join(actual, ".yarn-integrity")
	original, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	write(t, marker, append(original, '\n'))
	if ok, reason := Verify(project); ok || !strings.Contains(reason, ".yarn-integrity") {
		t.Fatalf("missed metadata edit: %s", reason)
	}
	write(t, marker, original)
	write(t, filepath.Join(actual, "probe", "probe.js"), []byte("// edited by hand\n"))
	if ok, reason := Verify(project); ok || !strings.Contains(reason, "probe.js") {
		t.Fatalf("missed manual edit: %s", reason)
	}
	write(t, lockedTarball, []byte("corrupt"))
	if ok, reason := Verify(project); ok || !strings.Contains(reason, "integrity") {
		t.Fatalf("accepted corrupt Yarn cache: %s", reason)
	}
}

func TestRejectUnsupportedYarnClassicLocks(t *testing.T) {
	const basic = "# yarn lockfile v1\n\nfoo@^1.0.0:\n  version \"1.0.0\"\n"
	for _, lock := range []string{
		strings.ReplaceAll(basic, "foo@^1.0.0", "foo@file:../foo"),
		strings.ReplaceAll(basic, "# yarn lockfile v1", "# yarn lockfile v2"),
		basic + "  dependencies:\n    foo \"git+ssh://example.com/foo\"\n",
		basic + "  dependencies:\n    foo \"^2.0.0\"\n",
		basic + "  version \"1.0.1\"\n",
	} {
		if _, _, err := readYarnClassicLock([]byte(lock)); err == nil {
			t.Fatalf("accepted unsupported lock: %s", lock)
		}
	}
}

func TestYarnClassicPackageManagerPin(t *testing.T) {
	root, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A synthetic installation tests version selection without running any tools.
	base := t.TempDir()
	write(t, filepath.Join(base, "package.json"), []byte(`{"name":"yarn","version":"1.22.22"}`))
	cli := filepath.Join(base, "lib", "cli.js")
	write(t, cli, []byte("// installed Yarn CLI"))
	launcher := filepath.Join(base, "bin", "yarn")
	write(t, launcher, nil)
	if err := os.Chmod(launcher, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(launcher))
	for pin, want := range map[string]bool{
		"": true, "yarn@1.22.22": true, "yarn@1.22.22+sha512." + strings.Repeat("a", 128): true,
		"yarn@1.22.21": false, "yarn@4.0.0": false, "yarn@^1.22.22": false, "bun@1.22.22": false,
	} {
		resolved, err := yarnClassicCLI(root, pin)
		if (err == nil) != want || (want && resolved == "") {
			t.Errorf("pin %q: got %q, %v; want available=%v", pin, resolved, err, want)
		}
	}
}
