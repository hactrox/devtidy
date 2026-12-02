// Yarn Classic can rebuild node_modules from a private offline mirror of locked tarballs.
package nodecache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type yarnClassicEntry struct {
	name, version, resolved, integrity string
}

var (
	yarnVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.+-]+)?$`)
	yarnSHA1    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	yarnSlug    = regexp.MustCompile(`[^@a-z0-9]+`)
)

func yarnToken(s string) string {
	if strings.HasPrefix(s, `"`) {
		v, err := strconv.Unquote(s)
		if err != nil || strings.ContainsAny(v, "\\\r\n\x00") {
			return ""
		}
		return v
	}
	if strings.ContainsAny(s, " \"\\\t\r\n\x00") {
		return ""
	}
	return s
}

func yarnClassicSelector(raw string) (string, string, bool) {
	selector := yarnToken(raw)
	i := strings.LastIndexByte(selector, '@')
	if i <= 0 {
		return "", "", false
	}
	name, version := selector[:i], selector[i+1:]
	if !registryPath("node_modules/"+name) || version == "" || !registryRange.MatchString(version) ||
		strings.HasPrefix(version, ".") || strings.Contains(version, "..") {
		return "", "", false
	}
	return name, selector, true
}

// Accept the registry subset of Yarn's generated v1 lock grammar. Validate every
// request before starting Yarn so exotic fetchers never handle local or VCS sources.
func readYarnClassicLock(data []byte) ([]yarnClassicEntry, map[string]bool, error) {
	const header = "# yarn lockfile v1"
	var entries []yarnClassicEntry
	selectors := make(map[string]bool)
	var needs []string
	var entry *yarnClassicEntry
	var sawHeader, inDeps bool
	invalid := errors.New("unsupported or incomplete Yarn Classic registry lockfile")
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case line == header:
			sawHeader = true
		case line == "" || strings.HasPrefix(line, "#"):
		case !strings.HasPrefix(line, " "):
			if !sawHeader || !strings.HasSuffix(line, ":") {
				return nil, nil, invalid
			}
			entries = append(entries, yarnClassicEntry{})
			entry, inDeps = &entries[len(entries)-1], false
			for raw := range strings.SplitSeq(strings.TrimSuffix(line, ":"), ", ") {
				name, selector, ok := yarnClassicSelector(raw)
				if !ok || selectors[selector] || (entry.name != "" && entry.name != name) {
					return nil, nil, invalid
				}
				entry.name, selectors[selector] = name, true
			}
		case entry == nil:
			return nil, nil, invalid
		case line == "  dependencies:" || line == "  optionalDependencies:":
			inDeps = true
		case strings.HasPrefix(line, "    "):
			key, val, ok := strings.Cut(line[4:], " ")
			name, version := yarnToken(key), yarnToken(val)
			if !ok || !inDeps || name == "" || version == "" {
				return nil, nil, invalid
			}
			// Quote here because a range may contain spaces.
			_, selector, ok := yarnClassicSelector(strconv.Quote(name + "@" + version))
			if !ok {
				return nil, nil, invalid
			}
			needs = append(needs, selector)
		case strings.HasPrefix(line, "  "):
			inDeps = false
			name, val, _ := strings.Cut(line[2:], " ")
			v := yarnToken(val)
			if v == "" {
				return nil, nil, invalid
			}
			switch name {
			case "version":
				if entry.version != "" || !yarnVersion.MatchString(v) {
					return nil, nil, invalid
				}
				entry.version = v
			case "resolved":
				if entry.resolved != "" {
					return nil, nil, invalid
				}
				entry.resolved = v
			case "integrity":
				if entry.integrity != "" {
					return nil, nil, invalid
				}
				entry.integrity = v
			default:
				return nil, nil, invalid
			}
		default:
			return nil, nil, invalid
		}
	}
	if !sawHeader || len(entries) == 0 {
		return nil, nil, invalid
	}
	for _, s := range needs {
		if !selectors[s] {
			return nil, nil, invalid
		}
	}
	return entries, selectors, nil
}

var yarnClassicPin = regexp.MustCompile(`^yarn@(1\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?)(?:\+sha(?:224|256|384|512)\.[0-9a-f]+)?$`)

func yarnClassicCLI(root os.FileInfo, manager string) (string, error) {
	var pin string
	if manager != "" {
		match := yarnClassicPin.FindStringSubmatch(manager)
		if match == nil {
			return "", errors.New("Yarn Classic lockfile requires an exact Yarn 1 packageManager version")
		}
		pin = match[1]
	}
	install, err := installedTool("yarn", root)
	if err != nil {
		return "", err
	}
	bin := filepath.Dir(install)
	metadata, err := os.ReadFile(filepath.Join(bin, "..", "package.json"))
	var pkg struct{ Name, Version string }
	if err == nil && json.Unmarshal(metadata, &pkg) == nil && pkg.Name == "yarn" && strings.HasPrefix(pkg.Version, "1.") {
		if pin != "" && pkg.Version != pin {
			return "", fmt.Errorf("project requires Yarn %s, installed version is %s", pin, pkg.Version)
		}
		cli, err := filepath.EvalSymlinks(filepath.Join(bin, "..", "lib", "cli.js"))
		if err == nil && outside(cli, root) {
			return cli, nil
		}
	}
	return "", errors.New("cannot locate an installed Yarn Classic CLI outside the project")
}

func yarnClassicCache() string {
	if dir := os.Getenv("YARN_CACHE_FOLDER"); dir != "" {
		if filepath.IsAbs(dir) {
			return filepath.Join(dir, "v6")
		}
		return ""
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	// Yarn uses "Yarn" on macOS's normally case-insensitive filesystem.
	return filepath.Join(dir, "Yarn", "v6")
}

func seedYarnClassicMirror(entries []yarnClassicEntry, mirror string) error {
	cache := yarnClassicCache()
	npmCache, _ := npmCachePath()
	seen := make(map[string]string)
	for _, e := range entries {
		u, err := url.Parse(e.resolved)
		if err != nil || e.version == "" || e.integrity == "" || !yarnSHA1.MatchString(u.Fragment) {
			return fmt.Errorf("missing locked registry tarball for %s", e.name)
		}
		sha1 := u.Fragment
		u.Fragment = ""
		base := path.Base(e.name) + "-" + e.version + ".tgz"
		if !registryURL(u.String()) || u.EscapedPath() != "/"+e.name+"/-/"+base {
			return fmt.Errorf("unsupported registry tarball URL for %s", e.name)
		}
		if scope, _, ok := strings.Cut(e.name, "/"); ok {
			base = scope + "-" + base
		}
		if prev, ok := seen[base]; ok {
			if prev != e.integrity {
				return fmt.Errorf("conflicting Yarn archives for %s", base)
			}
			continue
		}
		seen[base] = e.integrity
		dest := filepath.Join(mirror, base)
		// Yarn's v6 store contains mutable extracted files alongside the original tarball.
		// Only copy the latter, verifying its strong lockfile digest before use.
		slug := "npm-" + strings.Trim(yarnSlug.ReplaceAllString(e.name, "-"), "-") + "-" + e.version + "-" + sha1 + "-integrity"
		src := filepath.Join(cache, slug, "node_modules", e.name, ".yarn-tarball.tgz")
		if cache != "" {
			if _, err := os.Lstat(src); err == nil {
				if err := copyLockedTarball(src, dest, e.integrity); err != nil {
					return fmt.Errorf("%s: %w", e.name, err)
				}
				continue
			}
		}
		if npmCache == "" {
			return fmt.Errorf("locked Yarn tarball unavailable for %s", e.name)
		}
		src, err = npmTarballPath(npmCache, e.integrity)
		if err == nil {
			err = copyLockedTarball(src, dest, e.integrity)
		}
		if err != nil {
			return fmt.Errorf("locked Yarn tarball for %s: %w", e.name, err)
		}
	}
	return nil
}

func yarnClassicReference(input inputs, scratch string, root os.FileInfo) (string, error) {
	entries, selectors, err := readYarnClassicLock(input.lock.bytes)
	if err != nil {
		return "", err
	}
	var manifest struct {
		packageRecord
		PackageManager                   string
		Resolutions, InstallConfig, Flat json.RawMessage
	}
	if err := json.Unmarshal(input.manifest.bytes, &manifest); err != nil {
		return "", err
	}
	if !registryOnly(manifest.packageRecord) || len(manifest.Resolutions)+len(manifest.InstallConfig)+len(manifest.Flat) > 0 {
		return "", errors.New("unsupported Yarn Classic manifest, workspace, or non-registry dependency")
	}
	for _, deps := range []map[string]string{manifest.Dependencies, manifest.DevDependencies, manifest.OptionalDependencies} {
		for name, version := range deps {
			if !selectors[name+"@"+version] {
				return "", fmt.Errorf("dependency %s is missing from yarn.lock", name)
			}
		}
	}
	node, err := installedTool("node", root)
	if err != nil {
		return "", err
	}
	cli, err := yarnClassicCLI(root, manifest.PackageManager)
	if err != nil {
		return "", err
	}
	mirror := filepath.Join(scratch, "mirror")
	if err := seedYarnClassicMirror(entries, mirror); err != nil {
		return "", err
	}

	ref := filepath.Join(scratch, "project")
	if err := os.Mkdir(ref, 0700); err != nil {
		return "", err
	}
	for name, data := range map[string][]byte{"package.json": input.manifest.bytes, "yarn.lock": input.lock.bytes} {
		if err := os.WriteFile(filepath.Join(ref, name), data, 0600); err != nil {
			return "", err
		}
	}
	rc := filepath.Join(scratch, ".yarnrc")
	if err := os.WriteFile(rc, []byte("yarn-offline-mirror \"./mirror\"\n"), 0600); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, cli, "install", "--offline", "--frozen-lockfile", "--ignore-scripts",
		"--non-interactive", "--no-progress", "--no-default-rc", "--use-yarnrc", rc, "--cache-folder", filepath.Join(scratch, "cache"))
	cmd.Dir = ref
	cmd.Env, err = childEnv(scratch, node)
	if err != nil {
		return "", err
	}
	cmd.Env = append(cmd.Env, "YARN_IGNORE_PATH=1", "YARN_DISABLE_SELF_UPDATE_CHECK=1", "DISABLE_V8_COMPILE_CACHE=1")
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("offline Yarn Classic install failed: %w", err)
	}
	tree := filepath.Join(ref, "node_modules")
	// Yarn records --ignore-scripts even for packages with no scripts. Accept
	// the exact ordinary-install marker as well. All other bytes, including
	// the rest of .yarn-integrity, are still compared by the common verifier.
	marker := filepath.Join(tree, ".yarn-integrity")
	generated, err := readInput(marker)
	if err != nil {
		return "", err
	}
	const flags = "  \"flags\": [\n    \"ignoreScripts\"\n  ],"
	normal := bytes.Replace(generated.bytes, []byte(flags), []byte(`  "flags": [],`), 1)
	current, err := readInput(filepath.Join(input.project, "node_modules", ".yarn-integrity"))
	if err == nil && bytes.Equal(current.bytes, normal) && !bytes.Equal(normal, generated.bytes) {
		if err := os.WriteFile(marker, normal, 0600); err != nil {
			return "", err
		}
	}
	return tree, nil
}
