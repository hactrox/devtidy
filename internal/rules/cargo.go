package rules

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var targetTriple = regexp.MustCompile(`^((?:sbf|sbpf)-solana-solana|(aarch64|x86_64|wasm32|armv7|i686)-[a-z0-9_-]+)$`)

func cargo(dir string) []Candidate {
	target := filepath.Join(dir, "target")
	if !directory(target) || !cargoSources(dir) {
		return nil
	}
	parents := []string{target}
	roots, err := os.ReadDir(target)
	if err != nil {
		return nil
	}
	for _, e := range roots {
		if e.IsDir() && targetTriple.MatchString(e.Name()) {
			parents = append(parents, filepath.Join(target, e.Name()))
		}
	}
	var out []Candidate
	for _, p := range parents {
		for _, name := range []string{"debug", "release"} {
			profile := filepath.Join(p, name)
			if cargoProfile(profile) {
				out = append(out, Candidate{profile, "Cargo"})
			}
		}
	}
	return out
}

func cargoSources(dir string) bool {
	for _, layout := range []string{"src", "*/src", "crates/*/src", "programs/*/src", "packages/*/src"} {
		dirs, _ := filepath.Glob(filepath.Join(dir, layout))
		for _, src := range dirs {
			if !localRegular(dir, filepath.Join(filepath.Dir(src), "Cargo.toml")) || !directory(src) {
				continue
			}
			files, _ := os.ReadDir(src)
			for _, f := range files {
				if strings.HasSuffix(f.Name(), ".rs") && localRegular(dir, filepath.Join(src, f.Name())) {
					return true
				}
			}
		}
	}
	return false
}

// Cargo puts the target hash in each deps filename, including rustc object fragments.
var depName = regexp.MustCompile(`^[A-Za-z0-9_-]+-[0-9a-f]{16}(?:[.][A-Za-z0-9_-]+)*$`)

func cargoProfile(dir string) bool {
	if !directory(dir) || !directory(filepath.Join(dir, ".fingerprint")) || !directory(filepath.Join(dir, "deps")) {
		return false
	}
	// Both the profile layout and rustc dependency information must be present.
	deps, err := os.ReadDir(filepath.Join(dir, "deps"))
	found := false
	for _, e := range deps {
		if !regular(filepath.Join(dir, "deps", e.Name())) {
			return false
		}
		if e.Name() == ".DS_Store" {
			continue
		}
		if !depName.MatchString(e.Name()) {
			return false
		}
		switch filepath.Ext(e.Name()) {
		case ".d":
			found = true
		case "", ".rlib", ".rmeta", ".dylib", ".so", ".a", ".dll", ".exe", ".pdb", ".o", ".bc", ".ll":
		default:
			return false
		}
	}
	if err != nil || !found {
		return false
	}
	items, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range items {
		switch e.Name() {
		case ".fingerprint", "deps", "build", "incremental", "examples":
			if !e.IsDir() {
				return false
			}
		case ".cargo-lock", ".DS_Store":
			if !regular(filepath.Join(dir, e.Name())) {
				return false
			}
		default:
			path := filepath.Join(dir, e.Name())
			if !regular(path) {
				return false
			}
			ext := filepath.Ext(e.Name())
			switch ext {
			case ".d":
			case "", ".rlib", ".dylib", ".so", ".a", ".dll", ".exe":
				if !regular(strings.TrimSuffix(path, ext) + ".d") {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}
