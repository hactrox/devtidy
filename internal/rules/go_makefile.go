package rules

import (
	"bytes"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"devtidy/internal/vcs"
)

var (
	makeTarget    = regexp.MustCompile(`^(\.PHONY|[[:alnum:]_-]+):([[:blank:]]+[[:alnum:]_./ -]*)?$`)
	goBuildRecipe = regexp.MustCompile(`^\t@?go[[:blank:]]+build[[:blank:]]+-o(?:[[:blank:]]+|=)(?:\./)?((?:bin/|build/bin/)?[[:alnum:]_][[:alnum:]_.-]*)(?:[[:blank:]]+(\.|\./cmd/[[:alnum:]_][[:alnum:]_.-]*))?$`)
)

// Read literal build recipes without evaluating Make syntax or invoking a shell.
// A build target must have no prerequisites and exactly one recipe line.
func literalGoOutputs(dir string, data []byte) map[string][]string {
	outputs := make(map[string][]string)
	seen := make(map[string]bool)
	var recipe string
	collect := false
	finish := func() {
		if m := goBuildRecipe.FindStringSubmatch(recipe); m != nil {
			pkg := filepath.Join(dir, m[2])
			outputs[pkg] = append(outputs[pkg], filepath.Join(dir, m[1]))
		}
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimRight(line, "\r \t")
		if strings.HasSuffix(line, "\\") {
			return nil
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "\t") {
			if collect && recipe == "" {
				recipe = line
			} else {
				recipe = ""
				collect = false
			}
			continue
		}
		finish()
		collect, recipe = false, ""
		fields := makeTarget.FindStringSubmatch(line)
		if fields == nil {
			return nil
		}
		target := fields[1]
		if target == ".PHONY" {
			continue
		}
		if seen[target] {
			return nil
		}
		seen[target] = true
		collect = fields[2] == "" && (target == "build" || strings.HasPrefix(target, "build-"))
	}
	finish()
	return outputs
}

func declaredGoOutputs(dir string, revision func() string) map[string][]string {
	const limit = 256 << 10
	data, err := readSmall(filepath.Join(dir, "Makefile"), limit)
	if err != nil {
		return nil
	}
	outputs := literalGoOutputs(dir, data)
	if len(outputs) == 0 {
		return nil
	}
	// Use the same clean revision as the binary check, even if HEAD moves.
	head := revision()
	if head == "" {
		return nil
	}
	oid, err := vcs.Output(dir, "rev-parse", "--verify", head+":./Makefile")
	if err != nil {
		return nil
	}
	blob := strings.TrimSpace(string(oid))
	size, err := vcs.Output(dir, "cat-file", "-s", blob)
	if err != nil || strings.TrimSpace(string(size)) != strconv.Itoa(len(data)) {
		return nil
	}
	committed, err := vcs.Output(dir, "cat-file", "blob", blob)
	if err != nil || !bytes.Equal(committed, data) {
		return nil
	}
	return outputs
}
