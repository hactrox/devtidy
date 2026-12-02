package nodecache

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0644); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	project, store := filepath.Join(dir, "project"), filepath.Join(dir, "cache")
	t.Setenv("npm_config_cache", store)
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for _, info := range []struct {
		name, contents string
		mode           int64
	}{
		{"package.json", `{"name":"fixture","version":"1.0.0","bin":{"fixture":"index.js"},"scripts":{"install":"touch script-ran"}}`, 0644},
		{"index.js", "#!/usr/bin/env node\n", 0755},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: "package/" + info.name, Typeflag: tar.TypeReg, Mode: info.mode, Size: int64(len(info.contents))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(info.contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	d := sha512.Sum512(archive.Bytes())
	h := hex.EncodeToString(d[:])
	tarball := filepath.Join(store, "_cacache", "content-v2", "sha512", h[:2], h[2:4], h[4:])
	write(t, tarball, archive.Bytes())
	root := map[string]any{"name": "demo", "version": "1.0.0", "dependencies": map[string]string{"fixture": "1.0.0"}}
	locked := map[string]any{"name": "demo", "version": "1.0.0", "lockfileVersion": 3, "packages": map[string]any{
		"": root,
		"node_modules/fixture": map[string]any{"version": "1.0.0", "integrity": "sha512-" + base64.StdEncoding.EncodeToString(d[:]),
			"resolved": "https://registry.npmjs.org/fixture/-/fixture-1.0.0.tgz", "bin": map[string]string{"fixture": "index.js"}, "hasInstallScript": true},
	}}
	for file, m := range map[string]any{"package.json": root, "package-lock.json": locked} {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(project, file), b)
	}
	return project, store, tarball
}

func TestVerifiedArchiveAndEditedTrees(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("requires npm")
	}
	p, _, tarball := fixture(t)
	input, err := loadInputs(p)
	if err != nil {
		t.Fatal(err)
	}
	root, err := boundary(p)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := npmReference(input, t.TempDir(), root)
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(p, "node_modules")
	if err := os.Rename(ref, installed); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(installed, "fixture", "script-ran")); !os.IsNotExist(err) {
		t.Fatalf("unexpected lifecycle marker: %v", err)
	}
	if ok, why := Verify(p); !ok {
		t.Fatalf("authentic tree rejected: %s", why)
	}
	file := filepath.Join(installed, "fixture", "index.js")
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	assertDiff := func(want string) {
		t.Helper()
		ok, why := Verify(p)
		if ok || !strings.Contains(why, want) {
			t.Fatalf("wanted change at %q, got %t %q", want, ok, why)
		}
	}
	write(t, file, []byte("// modified\n"))
	assertDiff("index.js")
	write(t, file, original)
	if err := os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	assertDiff("index.js")
	if err := os.Chmod(file, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(installed, ".bin", "fixture")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../local-script.js", link); err != nil {
		t.Fatal(err)
	}
	assertDiff("fixture")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	metadata := filepath.Join(installed, ".package-lock.json")
	originalMeta, err := os.ReadFile(metadata)
	if err != nil {
		t.Fatal(err)
	}
	write(t, metadata, []byte("{}"))
	assertDiff(".package-lock.json")
	write(t, metadata, originalMeta)
	notes := filepath.Join(installed, "fixture", "user-notes")
	write(t, notes, []byte("preserve"))
	assertDiff("user-notes")
	if err := os.Remove(notes); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	assertDiff("index.js")
	write(t, tarball, []byte("damaged compressed archive"))
	ok, why := Verify(p)
	if ok || !strings.Contains(why, "integrity") {
		t.Fatalf("tampered archive: %t %s", ok, why)
	}
}

func TestUnverifiedSourcesDoNotRunInstaller(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("requires npm")
	}
	p, _, _ := fixture(t)
	for _, s := range []string{"file:../other", "https://example.org/package.tgz", "git+ssh://example.org/package", "owner/repo", ".", ".."} {
		doc := map[string]any{"name": "fixture", "dependencies": map[string]string{"foreign": s}}
		b, _ := json.Marshal(doc)
		write(t, filepath.Join(p, "package.json"), b)
		if ok, detail := Verify(p); ok || !strings.Contains(detail, "non-registry dependencies") {
			t.Errorf("%s: %v, %s", s, ok, detail)
		}
	}
}

func TestProjectLocalToolsAndTempAreExcluded(t *testing.T) {
	base := t.TempDir()
	p := filepath.Join(base, "group", "app")
	if err := os.MkdirAll(filepath.Join(base, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(p, "package.json"), []byte("{}"))
	bin := filepath.Join(base, "bin")
	for _, name := range []string{"node", "npm-cli.js"} {
		write(t, filepath.Join(bin, name), []byte("#!/bin/sh\nexit 95\n"))
		if err := os.Chmod(filepath.Join(bin, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("npm-cli.js", filepath.Join(bin, "npm")); err != nil {
		t.Fatal(err)
	}
	// A bin directory outside the checkout may still link to an executable inside it.
	outsideBin := t.TempDir()
	for _, name := range []string{"npm", "node"} {
		if err := os.Symlink(filepath.Join(bin, name), filepath.Join(outsideBin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", strings.Join([]string{".", bin, outsideBin}, string(os.PathListSeparator)))
	root, err := boundary(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"npm", "node"} {
		if path, err := installedTool(name, root); err == nil {
			t.Fatalf("accepted %s from checkout: %q", name, path)
		}
	}
	t.Setenv("TMPDIR", p)
	scratch, err := scratchDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(scratch)
	if !outside(scratch, root) {
		t.Fatalf("scratch under checkout: %q", scratch)
	}
	env, err := childEnv(scratch, filepath.Join(outsideBin, "real-node"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "TMPDIR=") && entry != "TMPDIR="+filepath.Join(scratch, "tmp") {
			t.Errorf("leaked project TMPDIR: %s", entry)
		}
		if strings.HasPrefix(entry, "PATH=") && strings.Contains(entry, bin+":") {
			t.Errorf("project bin leaked: %s", entry)
		}
	}
}

func TestReferenceInputsRemainBoundToReadBytes(t *testing.T) {
	p, _, _ := fixture(t)
	for _, name := range []string{"package.json", "package-lock.json", "yarn.lock"} {
		input, err := loadInputs(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := input.unchanged(); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(p, name)
		original, err := os.ReadFile(path)
		missing := os.IsNotExist(err)
		write(t, path, []byte("{}"))
		if input.unchanged() == nil {
			t.Fatalf("accepted concurrent change to %s", name)
		}
		if missing {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else {
			write(t, path, original)
		}
	}
}
