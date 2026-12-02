package clean

import (
	"devtidy/internal/tree"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var pruned = map[string]bool{
	".git": true, ".hg": true, ".svn": true, ".anchor": true, ".trash": true, ".trashes": true,
	".synologyworkingdirectory": true, ".worktrees": true, ".next": true, "node_modules": true, ".pnpm-store": true,
	"target": true, "vendor": true, "pods": true, "carthage": true, "third_party": true, "third-party": true,
	"fixtures": true, "testdata": true, "test-ledger": true, "broadcast": true, "backups": true, "artifacts": true,
	"__pycache__": true, "out": true, "dist": true, "venv": true, "@eadir": true,
}

func projectRoot(input string) (string, tree.ID, error) {
	var zero tree.ID
	abs, err := filepath.Abs(input)
	if err != nil {
		return "", zero, err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return "", zero, err
	}
	if !fi.IsDir() || filepath.Dir(abs) == abs {
		return "", zero, fmt.Errorf("choose a project directory or a directory containing projects: %q", abs)
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", zero, err
	}
	for dir := root; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if pruned[folded(filepath.Base(dir))] {
			return "", zero, fmt.Errorf("scan root is in a protected directory: %q", dir)
		}
		for _, vcs := range []string{".svn", ".hg"} {
			if _, err := os.Lstat(filepath.Join(dir, vcs)); err == nil {
				return "", zero, fmt.Errorf("skipping Mercurial or Subversion working copy at %q", dir)
			} else if !os.IsNotExist(err) {
				return "", zero, err
			}
		}
	}
	return root, tree.Identity(fi), nil
}

func inScope(root, path string, device uint64) error {
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("path is outside the scan directory: %q", path)
	}
	for p := path; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if tree.Identity(fi).Device != device || fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink or mount point at %q", p)
		}
		if p == root {
			break
		}
	}
	return nil
}

func protected(rel string, fi fs.FileInfo) error {
	s := folded(fi.Name())
	switch s {
	case ".git", ".svn", ".hg", ".trash", ".trashes", ".anchor", "test-ledger", "wallet.json", "id_rsa", "id_ed25519",
		".ssh", "keystore", "credentials.json", "secrets.json", ".env":
		return fmt.Errorf("contains a protected entry: %q", rel)
	}
	if strings.HasPrefix(s, ".env.") {
		return fmt.Errorf("contains an environment file: %q", rel)
	}
	for _, suf := range []string{"-keypair.json", ".keypair", ".pem", ".key", ".p12", ".pfx", ".keystore", ".sqlite", ".sqlite3", ".db"} {
		if strings.HasSuffix(s, suf) {
			return fmt.Errorf("contains a key or local data file: %q", rel)
		}
	}
	return nil
}
