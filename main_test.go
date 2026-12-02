package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestScanForms(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	projects := filepath.Join(home, "projects")
	if err := os.Mkdir(projects, 0700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"-apply"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Moved: 0") {
		t.Fatalf("expected apply summary for an empty directory, got %s", &out)
	}
	dir := filepath.Join(projects, "fixture")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"package.json":         `{"name":"example"}`,
		"tsconfig.json":        "{}",
		"index.ts":             "export const n = 1",
		"tsconfig.tsbuildinfo": `{"version":"5.8.3","fileNames":["index.ts"]}`,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	candidate, err := filepath.EvalSymlinks(filepath.Join(dir, "tsconfig.tsbuildinfo"))
	if err != nil {
		t.Fatal(err)
	}
	wantPath := strconv.Quote(candidate)
	t.Chdir(projects)
	out.Reset()
	if err := run([]string{"fixture"}, &out); err != nil {
		t.Fatal(err)
	}
	row, _, _ := strings.Cut(out.String(), "\n")
	if !strings.HasSuffix(row, " "+wantPath) {
		t.Fatalf("candidate row should end with %s, got %q", wantPath, row)
	}
	if strings.HasPrefix(strings.TrimSpace(out.String()), "Candidate ") {
		t.Fatalf("unexpected candidate prefix: %s", &out)
	}
	if _, err := os.Stat(filepath.Join(dir, "tsconfig.tsbuildinfo")); err != nil {
		t.Fatalf("preview should leave the candidate in place: %v", err)
	}
	if err := run([]string{t.TempDir(), "-apply"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.Mkdir("scan", 0700); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run([]string{"scan"}, &out); err != nil || !strings.Contains(out.String(), "Candidates: 0,") {
		t.Fatalf("scanning an empty directory named scan: %v, output %s", err, &out)
	}
	out.Reset()
	if err := run(nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), wantPath) {
		t.Fatalf("scan with the default path should list %s, got %s", wantPath, &out)
	}
	if _, err := os.Stat(filepath.Join(dir, "tsconfig.tsbuildinfo")); err != nil {
		t.Fatalf("default preview should leave the candidate in place: %v", err)
	}
}

func TestHelp(t *testing.T) {
	for _, arg := range []string{"help", "--help", "-h"} {
		var out bytes.Buffer
		if err := run([]string{arg}, &out); err != nil || out.String() != usage {
			t.Errorf("run(%q) = %v, output %q", arg, err, out.String())
		}
	}
}

func TestInvalidArgumentsFailBeforeScanning(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{""}, {"--apply"}, {"-apply", "-apply"}, {"-apply", dir},
		{dir, "--apply"}, {dir, "-apply", "-apply"}, {dir, "extra"}, {"help", "-apply"},
		{"-h", dir}, {"--plan", "plan.json", dir}, {"scan", dir},
	} {
		var out bytes.Buffer
		if err := run(args, &out); err == nil || out.Len() != 0 {
			t.Errorf("run(%q) = %v, output %q", args, err, out.String())
		}
	}
}
