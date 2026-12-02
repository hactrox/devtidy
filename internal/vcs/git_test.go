package vcs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func setupRepo(t *testing.T) (string, func(...string)) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(git, append([]string{"-c", "core.hooksPath=/dev/null", "-C", dir}, args...)...)
		cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %s: %v", args, b, err)
		}
	}
	run("init", "-q")
	return dir, run
}

func TestUsesTrustedGitAndLocalIndex(t *testing.T) {
	dir, _ := setupRepo(t)
	fake := t.TempDir()
	if err := os.WriteFile(filepath.Join(fake, "git"), []byte("#!/bin/sh\nprintf wrong\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake)
	t.Setenv("GIT_DIR", filepath.Join(fake, "missing"))
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.bare")
	t.Setenv("GIT_CONFIG_VALUE_0", "true")
	b, err := Output(dir, "rev-parse", "--show-toplevel")
	want, _ := filepath.EvalSymlinks(dir)
	if err != nil || strings.TrimSpace(string(b)) != want {
		t.Fatalf("got %q (%v); want local repository %q", b, err, want)
	}
}

func TestStatusDoesNotExecuteCleanDriver(t *testing.T) {
	dir, run := setupRepo(t)
	file := filepath.Join(dir, "value.txt")
	if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("*.txt filter=fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "--", ".gitattributes", "value.txt")
	run("config", "filter.fixture.clean", "touch devtidy-filter-executed; cat")
	run("config", "filter.fixture.required", "true")
	if err := os.WriteFile(file, []byte("different bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	b, err := Output(dir, "status", "--porcelain=v1", "--ignore-submodules=all")
	if err != nil || !strings.Contains(string(b), "value.txt") {
		t.Fatalf("status: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "devtidy-filter-executed")); !os.IsNotExist(err) {
		t.Fatal("custom clean driver executed")
	}
}
