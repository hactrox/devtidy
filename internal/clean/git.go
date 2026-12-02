package clean

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"devtidy/internal/vcs"

	"golang.org/x/text/unicode/norm"
)

func folded(s string) string { return strings.ToLower(norm.NFC.String(s)) }

type tracked struct{ files, dirs map[string]bool }
type gitGuard map[string]tracked

func exitCode(err error) int {
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	return -1
}

func inventories(repo string) (tracked, error) {
	t := tracked{map[string]bool{}, map[string]bool{}}
	top, err := vcs.Output(repo, "rev-parse", "--show-toplevel")
	if err != nil || filepath.Clean(string(bytes.TrimSuffix(top, []byte("\n")))) != repo {
		return t, fmt.Errorf("cannot verify the Git worktree at %q", repo)
	}
	add := func(paths []byte) {
		for p := range bytes.SplitSeq(paths, []byte{0}) {
			if len(p) == 0 {
				continue
			}
			name := folded(string(p))
			t.files[name] = true
			for dir := filepath.Dir(name); dir != "." && !t.dirs[dir]; dir = filepath.Dir(dir) {
				t.dirs[dir] = true
			}
		}
	}
	index, err := vcs.Output(repo, "ls-files", "-z", "--cached")
	if err != nil {
		return t, fmt.Errorf("cannot read the Git index: %w", err)
	}
	add(index)
	_, err = vcs.Output(repo, "rev-parse", "--verify", "--quiet", "HEAD")
	if err == nil {
		head, err := vcs.Output(repo, "ls-tree", "-rz", "--name-only", "--full-tree", "HEAD")
		if err != nil {
			return t, fmt.Errorf("cannot read the Git tree at HEAD: %w", err)
		}
		add(head)
	} else if exitCode(err) != 1 {
		return t, fmt.Errorf("cannot inspect Git HEAD: %w", err)
	}
	return t, nil
}

func (g gitGuard) check(path string) error {
	closest := true
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			t, ok := g[dir]
			if !ok {
				var err error
				t, err = inventories(dir)
				if err != nil {
					return err
				}
				g[dir] = t
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			key := folded(rel)
			if t.dirs[key] {
				return fmt.Errorf("contains files tracked by Git")
			}
			for part := key; part != "."; part = filepath.Dir(part) {
				if t.files[part] {
					return fmt.Errorf("path is tracked by Git or belongs to a submodule")
				}
			}
			if closest {
				_, err := vcs.Output(dir, "check-ignore", "-q", "--", "./"+rel)
				if err != nil {
					if exitCode(err) == 1 {
						return fmt.Errorf("Git does not ignore this path")
					}
					return fmt.Errorf("cannot determine whether Git ignores this path: %w", err)
				}
				closest = false
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	return nil
}
