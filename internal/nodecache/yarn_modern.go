package nodecache

import (
	"archive/zip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

var (
	yarnCacheKey      = regexp.MustCompile(`^[0-9]+(?:c[0-9]+)?$`)
	yarnModernVersion = regexp.MustCompile(`^yarn@([34]\.\d+\.\d+)(?:\+sha(?:224|256|384|512)\.[0-9a-f]+)?$`)
	yarnNpmLocator    = regexp.MustCompile(`^(@[a-zA-Z0-9_-][a-zA-Z0-9._~-]*/)?([a-zA-Z0-9_-][a-zA-Z0-9._~-]*)@npm:([0-9]+\.[0-9]+\.[0-9]+(?:-[a-zA-Z0-9.-]+)?)$`)
	yarnZipChecksum   = regexp.MustCompile(`^(?:(\d+(?:c[0-9]+)?)/)?([0-9a-f]{128})$`)
)

type yarnZip struct {
	name, slug, key, digest string
}

func yarnHash(value string) string {
	return fmt.Sprintf("%x", sha512.Sum512([]byte(value)))
}

// Berry names project cache files by content and global cache files by cache
// format. Both names include the same truncated hash of the npm locator.
func modernArchives(lock []byte, workspace string) (map[string]yarnZip, error) {
	var entries map[string]struct {
		CacheKey         string            `yaml:"cacheKey"`
		Resolution       string            `yaml:"resolution"`
		Checksum         string            `yaml:"checksum"`
		Dependencies     map[string]string `yaml:"dependencies"`
		PeerDependencies map[string]string `yaml:"peerDependencies"`
		Bin              map[string]string `yaml:"bin"`
	}
	if err := yaml.Unmarshal(lock, &entries); err != nil {
		return nil, fmt.Errorf("invalid Yarn lockfile: %w", err)
	}
	key := entries["__metadata"].CacheKey
	if !yarnCacheKey.MatchString(key) {
		return nil, errors.New("unknown Yarn lockfile cache format")
	}
	zips := make(map[string]yarnZip)
	rootFound := false
	for descriptor, entry := range entries {
		if descriptor == "__metadata" {
			continue
		}
		for _, deps := range []map[string]string{entry.Dependencies, entry.PeerDependencies} {
			for name, value := range deps {
				version := strings.TrimPrefix(value, "npm:")
				if !packageName.MatchString(name) || !registryRange.MatchString(version) || strings.HasPrefix(version, ".") || strings.Contains(version, "..") {
					return nil, errors.New("Yarn lockfile contains a non-registry dependency")
				}
			}
		}
		for name, path := range entry.Bin {
			if filepath.Base(name) != name || !filepath.IsLocal(name) || name == "." || !filepath.IsLocal(path) || strings.Contains(path, "\\") {
				return nil, errors.New("unsupported Yarn executable path")
			}
		}
		if descriptor == workspace+"@workspace:." && entry.Resolution == descriptor {
			rootFound = true
			continue
		}
		m := yarnNpmLocator.FindStringSubmatch(entry.Resolution)
		hash := yarnZipChecksum.FindStringSubmatch(entry.Checksum)
		if m == nil || hash == nil {
			return nil, errors.New("Yarn lockfile requires an npm resolution and SHA-512 checksum for each package")
		}
		for desc := range strings.SplitSeq(descriptor, ", ") {
			rangeValue, ok := strings.CutPrefix(desc, m[1]+m[2]+"@npm:")
			if !ok || !registryRange.MatchString(rangeValue) {
				return nil, errors.New("unsupported Yarn package descriptor")
			}
		}
		ident := strings.Trim(strings.TrimSuffix(m[1], "/"), "@") + m[2]
		locatorHash := yarnHash(yarnHash(ident) + "npm:" + m[3])
		slug := strings.ReplaceAll(m[1]+m[2], "/", "-") + "-npm-" + m[3] + "-" + locatorHash[:10]
		cacheKey := hash[1]
		if cacheKey == "" {
			cacheKey = key
		}
		z := yarnZip{m[1] + m[2], slug, cacheKey, hash[2]}
		if prior, ok := zips[slug]; ok && prior != z {
			return nil, errors.New("conflicting Yarn cache checksums")
		}
		zips[slug] = z
	}
	if !rootFound || len(zips) == 0 {
		return nil, errors.New("expected a standalone Yarn workspace with locked npm packages")
	}
	return zips, nil
}

// Only pass settings that describe the installed layout. In particular, never
// load plugins, yarnPath, or an arbitrary project configuration into the CLI.
func modernYarnConfig(data []byte) (map[string]string, error) {
	var config map[string]string
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, errors.New("unsupported Yarn configuration")
	}
	if config["nodeLinker"] != "node-modules" {
		return nil, errors.New("expected a Yarn node-modules linker configuration")
	}
	allowed := map[string][]string{
		"nodeLinker": {"node-modules"}, "nmMode": {"classic", "hardlinks-local", "hardlinks-global"},
		"enableGlobalCache": {"true", "false"}, "enableScripts": {"true", "false"},
		"compressionLevel": {"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "mixed"},
	}
	for k, v := range config {
		valid := false
		for _, supported := range allowed[k] {
			valid = valid || v == supported
		}
		if !valid {
			return nil, fmt.Errorf("unsupported Yarn configuration setting %q", k)
		}
	}
	return config, nil
}

func cacheModernYarnZip(cache string, z yarnZip, sources []string) error {
	hashed := z.slug + "-" + z.digest[:10] + ".zip"
	versioned := z.slug + "-" + z.key + ".zip"
	digest, err := hex.DecodeString(z.digest)
	if err != nil {
		return err
	}
	sri := "sha512-" + base64.StdEncoding.EncodeToString(digest)
	dest := filepath.Join(cache, hashed)
	for _, source := range sources {
		if !filepath.IsAbs(source) {
			continue
		}
		for _, file := range []string{hashed, versioned} {
			err := copyLockedTarball(filepath.Join(source, file), dest, sri)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("Yarn archive %s: %w", file, err)
			}
			return validateYarnZip(dest, z.name)
		}
	}
	return fmt.Errorf("missing locked Yarn cache archive for %s", z.slug)
}

// The node-modules linker copies entries out of each ZIP. Accept only ordinary
// files and directories within the named package, including its parent dirs.
func validateYarnZip(file, name string) error {
	z, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer z.Close()
	pkg := "node_modules/" + name
	for _, entry := range z.File {
		p := strings.TrimSuffix(entry.Name, "/")
		if filepath.Clean(p) != p || strings.Contains(p, "\\") {
			return errors.New("non-canonical path in Yarn cache archive")
		}
		if entry.Mode().IsDir() && (p == pkg || strings.HasPrefix(pkg, p+"/")) {
			continue
		}
		if !strings.HasPrefix(p, pkg+"/") || (!entry.Mode().IsRegular() && !entry.Mode().IsDir()) {
			return errors.New("unsupported entry in Yarn cache archive")
		}
	}
	return nil
}

func modernYarnCLI(version string, root os.FileInfo) (string, error) {
	// Corepack stores the official bundled JS CLI here. Invoke it directly
	// with Node to avoid downloading or activating a package manager.
	cache := os.Getenv("COREPACK_HOME")
	if cache == "" {
		base := os.Getenv("XDG_CACHE_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			base = filepath.Join(home, ".cache")
		}
		cache = filepath.Join(base, "node", "corepack")
	}
	for _, file := range []string{"yarn.js", "bin/yarn.js"} {
		p := filepath.Join(cache, "v1", "yarn", version, file)
		resolved, err := filepath.EvalSymlinks(p)
		if err == nil && outside(resolved, root) && outside(p, root) {
			if st, err := os.Stat(resolved); err == nil && st.Mode().IsRegular() {
				return resolved, nil
			}
		}
	}
	if p, err := installedTool("yarn", root); err == nil && filepath.Base(p) == "yarn.js" {
		return p, nil
	}
	return "", fmt.Errorf("Yarn %s is not installed outside the project", version)
}

func yarnModernReference(input inputs, scratch string, root os.FileInfo) (string, error) {
	cfg, err := modernYarnConfig(input.configs[".yarnrc.yml"].bytes)
	if err != nil {
		return "", err
	}
	var manifest struct {
		packageRecord
		Name        string          `json:"name"`
		Manager     string          `json:"packageManager"`
		Resolutions json.RawMessage `json:"resolutions"`
	}
	if err := json.Unmarshal(input.manifest.bytes, &manifest); err != nil {
		return "", err
	}
	if !packageName.MatchString(manifest.Name) || !registryOnly(manifest.packageRecord) || len(manifest.Resolutions) != 0 {
		return "", errors.New("expected a standalone Yarn manifest with registry dependencies")
	}
	pin := yarnModernVersion.FindStringSubmatch(manifest.Manager)
	if pin == nil {
		return "", errors.New("expected a pinned Yarn 3 or 4 packageManager version")
	}
	archives, err := modernArchives(input.lock.bytes, manifest.Name)
	if err != nil {
		return "", err
	}
	cli, err := modernYarnCLI(pin[1], root)
	if err != nil {
		return "", err
	}
	node, err := installedTool("node", root)
	if err != nil {
		return "", err
	}
	ref := filepath.Join(scratch, "project")
	cache := filepath.Join(scratch, "cache")
	for _, dir := range []string{ref, cache} {
		if err := os.Mkdir(dir, 0700); err != nil {
			return "", err
		}
	}
	sources := []string{filepath.Join(input.project, ".yarn", "cache"), os.Getenv("YARN_CACHE_FOLDER")}
	if home, err := os.UserHomeDir(); err == nil {
		sources = append(sources, filepath.Join(home, ".yarn", "berry", "cache"))
	}
	for _, archive := range archives {
		if err := cacheModernYarnZip(cache, archive, sources); err != nil {
			return "", err
		}
	}
	for name, data := range map[string][]byte{"package.json": input.manifest.bytes, "yarn.lock": input.lock.bytes} {
		if err := os.WriteFile(filepath.Join(ref, name), data, 0600); err != nil {
			return "", err
		}
	}
	env, err := childEnv(scratch, node)
	if err != nil {
		return "", err
	}
	env = append(env, "YARN_RC_FILENAME=."+filepath.Base(scratch)+".yml", "YARN_IGNORE_PATH=1", "YARN_ENABLE_NETWORK=0",
		"YARN_ENABLE_TELEMETRY=0", "YARN_ENABLE_SCRIPTS=0", "YARN_NODE_LINKER=node-modules",
		"YARN_ENABLE_GLOBAL_CACHE=0", "YARN_CHECKSUM_BEHAVIOR=throw", "YARN_CACHE_FOLDER="+cache,
		"YARN_GLOBAL_FOLDER="+filepath.Join(scratch, "global"))
	for key, name := range map[string]string{"nmMode": "YARN_NM_MODE", "compressionLevel": "YARN_COMPRESSION_LEVEL"} {
		if value := cfg[key]; value != "" {
			env = append(env, name+"="+value)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	version := exec.CommandContext(ctx, node, cli, "--version")
	version.Dir, version.Env = ref, env
	b, err := version.Output()
	if err != nil || strings.TrimSpace(string(b)) != pin[1] {
		return "", errors.New("installed Yarn version differs from the project pin")
	}
	install := exec.CommandContext(ctx, node, cli, "install", "--immutable", "--immutable-cache", "--mode=skip-build")
	install.Dir, install.Env = ref, env
	if err := install.Run(); err != nil {
		return "", fmt.Errorf("immutable offline Yarn install failed: %w", err)
	}
	return filepath.Join(ref, "node_modules"), nil
}
