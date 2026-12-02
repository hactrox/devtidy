// Package rules identifies conventional build outputs with local evidence of their origin.
// Its candidates still require the scanner's Git, filesystem and execution-time checks.
package rules

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type Candidate struct {
	Path string
	Kind string
}

func Detect(dir string, entries []os.DirEntry) ([]Candidate, error) {
	var result []Candidate
	names := make(map[string]bool, len(entries))
	for _, e := range entries {
		names[e.Name()] = true
	}
	if names["Cargo.toml"] && names["target"] && regular(filepath.Join(dir, "Cargo.toml")) {
		result = append(result, cargo(dir)...)
	}
	if names["go.mod"] {
		result = append(result, goBinaries(dir)...)
	}
	if names["package.json"] && regular(filepath.Join(dir, "package.json")) {
		if names[".next"] {
			result = append(result, nextOutputs(dir)...)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tsbuildinfo") {
				result = append(result, tsBuildInfo(dir, e.Name())...)
			}
		}
	}
	if names["__pycache__"] {
		result = append(result, pythonBytecode(dir)...)
	}
	if names["cache"] || names["cache_hardhat"] {
		result = append(result, solidity(dir)...)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result, nil
}

func directory(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.IsDir()
}

func regular(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular()
}

// localRegular checks the entire path, including intermediate directories.
func localRegular(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil || !filepath.IsLocal(rel) || !regular(path) {
		return false
	}
	for p := filepath.Dir(path); p != dir; p = filepath.Dir(p) {
		if !directory(p) || p == filepath.Dir(p) {
			return false
		}
	}
	return true
}

func readSmall(path string, limit int64) ([]byte, error) {
	if !regular(path) {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return nil, errors.New("unsupported file size or type")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("file grew while reading")
	}
	return b, err
}

func jsonFile(path string, dest any) bool {
	b, err := readSmall(path, 32<<20)
	return err == nil && json.Unmarshal(b, dest) == nil
}
