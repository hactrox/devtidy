package nodecache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Protect the entire enclosing checkout/workspace, including a package reached
// through a subdirectory. Compare directory identities to handle case aliases.
func boundary(project string) (os.FileInfo, error) {
	project, err := filepath.EvalSymlinks(project)
	if err != nil {
		return nil, err
	}
	root := project
	for p := project; ; p = filepath.Dir(p) {
		for _, marker := range []string{".git", "package.json", "pnpm-workspace.yaml"} {
			if _, err := os.Lstat(filepath.Join(p, marker)); err == nil {
				root = p
				break
			} else if !os.IsNotExist(err) {
				return nil, err
			}
		}
		if p == filepath.Dir(p) {
			return os.Stat(root)
		}
	}
}

func outside(path string, root os.FileInfo) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil || os.SameFile(info, root) {
			return false
		}
		if p == filepath.Dir(p) {
			return true
		}
	}
}

// Ignore relative entries, project-local bins and links pointing back into the
// checkout. Run npm's installed JavaScript CLI with this exact Node executable,
// so a shebang or shim cannot choose a different interpreter from a user path.
func installedTool(name string, root os.FileInfo) (string, error) {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !outside(dir, root) {
			continue
		}
		candidate := filepath.Join(dir, name)
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil || !outside(resolved, root) {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			continue
		}
		if name == "npm" && filepath.Base(resolved) != "npm-cli.js" {
			continue
		}
		return resolved, nil
	}
	return "", errors.New("cannot find a supported " + name + " installation outside the project")
}

func scratchDir(root os.FileInfo) (string, error) {
	for _, dir := range []string{os.TempDir(), "/private/tmp", "/tmp"} {
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil || !outside(dir, root) || !outside(resolved, root) {
			continue
		}
		scratch, err := os.MkdirTemp(resolved, "devtidy-node-")
		if err == nil {
			return scratch, nil
		}
	}
	return "", errors.New("cannot find a writable temporary directory outside the project")
}

func childEnv(scratch, node string) ([]string, error) {
	tmp := filepath.Join(scratch, "tmp")
	if err := os.Mkdir(tmp, 0700); err != nil {
		return nil, err
	}
	return []string{
		"PATH=" + strings.Join([]string{filepath.Dir(node), "/usr/bin", "/bin"}, string(os.PathListSeparator)),
		"HOME=" + scratch, "TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp, "CI=1",
		"COREPACK_ENABLE_NETWORK=0", "COREPACK_ENABLE_AUTO_PIN=0", "COREPACK_ENABLE_PROJECT_SPEC=0",
		"NO_UPDATE_NOTIFIER=1",
	}, nil
}
