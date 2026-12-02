// Package nodecache checks installed dependency trees against independent offline
// installs made from archives verified against the project's lockfile.
package nodecache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"devtidy/internal/tree"
)

var packageName = regexp.MustCompile("^(?:@[-a-zA-Z0-9._~]+/)?[-a-zA-Z0-9._~]+$")
var registryRange = regexp.MustCompile("^[a-zA-Z0-9.*^~|<>=+ -]*$")

type packageRecord struct {
	Resolved             string            `json:"resolved"`
	Integrity            string            `json:"integrity"`
	OS                   []string          `json:"os"`
	CPU                  []string          `json:"cpu"`
	Dependencies         map[string]string `json:"dependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	Workspaces           json.RawMessage   `json:"workspaces"`
	Overrides            json.RawMessage   `json:"overrides"`
	Link                 bool              `json:"link"`
	InBundle             bool              `json:"inBundle"`
	Optional             bool              `json:"optional"`
}

type npmLock struct {
	Version  int                      `json:"lockfileVersion"`
	Packages map[string]packageRecord `json:"packages"`
}

func registryOnly(p packageRecord) bool {
	if p.Link || p.InBundle || len(p.Workspaces) > 0 || len(p.Overrides) > 0 {
		return false
	}
	for _, deps := range []map[string]string{p.Dependencies, p.DevDependencies, p.PeerDependencies, p.OptionalDependencies} {
		for name, version := range deps {
			if !packageName.MatchString(name) || !registryRange.MatchString(version) ||
				strings.HasPrefix(version, ".") || strings.Contains(version, "..") {
				return false
			}
		}
	}
	return true
}

// npm represents nested installations as node_modules/a/node_modules/@scope/b.
func registryPath(p string) bool {
	if !strings.HasPrefix(p, "node_modules/") {
		return false
	}
	for name := range strings.SplitSeq(strings.TrimPrefix(p, "node_modules/"), "/node_modules/") {
		if !packageName.MatchString(name) || strings.HasPrefix(name, ".") ||
			strings.Contains(name, "/.") || name == "node_modules" {
			return false
		}
	}
	return true
}

func registryURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		u.Fragment == "" && u.RawQuery == "" && strings.HasSuffix(u.Path, ".tgz")
}

func supported(platform string, rules []string) bool {
	allowed, positives := false, false
	for _, r := range rules {
		if r == "!"+platform {
			return false
		}
		if !strings.HasPrefix(r, "!") {
			positives = true
			allowed = allowed || r == platform || r == "any"
		}
	}
	return !positives || allowed
}

func nodeArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	default:
		return runtime.GOARCH
	}
}

func npmReference(input inputs, scratch string, root os.FileInfo) (string, error) {
	store, err := npmCachePath()
	if err != nil {
		return "", err
	}
	node, err := installedTool("node", root)
	if err != nil {
		return "", err
	}
	npm, err := installedTool("npm", root)
	if err != nil {
		return "", err
	}
	var manifest packageRecord
	if err := json.Unmarshal(input.manifest.bytes, &manifest); err != nil {
		return "", err
	}
	var lock npmLock
	if err := json.Unmarshal(input.lock.bytes, &lock); err != nil {
		return "", err
	}
	if lock.Version != 2 && lock.Version != 3 || len(lock.Packages) == 0 {
		return "", errors.New("expected an npm v2 or v3 lockfile with a packages map")
	}
	if !registryOnly(manifest) {
		return "", errors.New("cannot verify workspaces, overrides, or non-registry dependencies with an isolated npm install")
	}
	ref := filepath.Join(scratch, "project")
	cache := filepath.Join(scratch, "cache")
	if err := os.Mkdir(ref, 0700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(ref, "package.json"), input.manifest.bytes, 0600); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(ref, input.name), input.lock.bytes, 0600); err != nil {
		return "", err
	}

	paths := make([]string, 0, len(lock.Packages))
	for name := range lock.Packages {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	seen := make(map[string]bool)
	for _, name := range paths {
		entry := lock.Packages[name]
		if !registryOnly(entry) {
			return "", fmt.Errorf("%s contains workspace links or non-registry dependencies", name)
		}
		if name == "" {
			continue
		}
		if !registryPath(name) || !registryURL(entry.Resolved) {
			return "", fmt.Errorf("%s has no locked HTTPS registry tarball", name)
		}
		if entry.Optional && (!supported(runtime.GOOS, entry.OS) || !supported(nodeArch(), entry.CPU)) {
			continue
		}
		if !seen[entry.Integrity] {
			if err := seed(store, cache, entry.Integrity); err != nil {
				return "", fmt.Errorf("%s: %w", name, err)
			}
			seen[entry.Integrity] = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, npm, "ci", "--offline", "--ignore-scripts", "--no-audit", "--no-fund",
		"--no-update-notifier", "--include=dev", "--include=optional", "--include=peer",
		"--git="+filepath.Join(scratch, "no-git"), "--script-shell=/usr/bin/false",
		"--userconfig="+filepath.Join(scratch, "user.npmrc"), "--globalconfig="+filepath.Join(scratch, "global.npmrc"),
		"--cache="+cache)
	cmd.Dir = ref
	cmd.Env, err = childEnv(scratch, node)
	if err != nil {
		return "", err
	}
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("offline npm ci failed (%v), check the npm version and cache", err)
	}

	// npm silently tolerates optional package extraction failures. A reference
	// missing a locked, platform-compatible package cannot certify its absence.
	for _, name := range paths {
		entry := lock.Packages[name]
		if name == "" || !supported(runtime.GOOS, entry.OS) || !supported(nodeArch(), entry.CPU) {
			continue
		}
		if st, err := os.Lstat(filepath.Join(ref, filepath.FromSlash(name), "package.json")); err != nil || !st.Mode().IsRegular() {
			return "", fmt.Errorf("%s is missing from the isolated npm install", name)
		}
	}
	return filepath.Join(ref, "node_modules"), nil
}

// Verify compares the entire installed tree, including dependency contents,
// additions, missing files, manager bookkeeping, permissions and symbolic links.
func Verify(project string) (bool, string) {
	project, err := filepath.Abs(project)
	if err != nil {
		return false, "unverified: " + err.Error()
	}
	input, err := loadInputs(project)
	if err != nil {
		return false, "unverified: " + err.Error()
	}
	root, err := boundary(project)
	if err != nil {
		return false, "unverified: " + err.Error()
	}
	scratch, err := scratchDir(root)
	if err != nil {
		return false, "unverified: " + err.Error()
	}
	defer os.RemoveAll(scratch)
	ref, err := referenceTree(input, scratch, root)
	if err != nil {
		return false, "unverified: " + err.Error()
	}
	diff, err := tree.Difference(ref, filepath.Join(project, "node_modules"))
	if err != nil {
		return false, "unverified: could not compare the entire dependency tree: " + err.Error()
	}
	if err := input.unchanged(); err != nil {
		return false, "unverified: " + err.Error()
	}
	if diff != "" {
		return false, fmt.Sprintf("installed tree differs at %q (possible manual edit or install script output)", diff)
	}
	return true, "installed tree matches an offline install verified against " + input.name
}
