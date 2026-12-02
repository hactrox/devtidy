package rules

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestLiteralGoMakefile(t *testing.T) {
	const header = "build:\n"
	const command = "\tgo build -o bin/local-worker ./cmd/worker\n"
	dir := t.TempDir()
	got := literalGoOutputs(dir, []byte(".PHONY: build build-root\n"+header+command+
		"build-root:\n\t@go build -o=./my-command .\n"))
	want := map[string][]string{
		filepath.Join(dir, "cmd", "worker"): {filepath.Join(dir, "bin", "local-worker")},
		dir:                                 {filepath.Join(dir, "my-command")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	for name, recipe := range map[string]string{
		"unrelated target": "backup:\n" + command,
		"two commands":     header + command + "\tmv bin/local-worker bin/backup\n",
		"duplicate target": header + command + header + "\techo replaced\n",
		"conditional":      "ifeq (a,b)\n" + header + command + "endif\n",
		"variable":         header + "\tgo build -o $(OUT) ./cmd/worker\n",
		"shell suffix":     header + "\tgo build -o bin/local-worker ./cmd/worker || true\n",
		"outside output":   header + "\tgo build -o bin/../backup ./cmd/worker\n",
		"directory output": header + "\tgo build -o bin/ ./cmd/worker\n",
		"continuation":     "# disabled \\\n" + header + command,
	} {
		t.Run(name, func(t *testing.T) {
			if got := literalGoOutputs(dir, []byte(recipe)); len(got) != 0 {
				t.Fatalf("unexpected outputs %v", got)
			}
		})
	}
}
