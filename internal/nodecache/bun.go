package nodecache

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var bunVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][a-zA-Z0-9.+-]+)?$`)

type bunLock struct {
	Version    int                          `json:"lockfileVersion"`
	Config     int                          `json:"configVersion"`
	Workspaces map[string]json.RawMessage   `json:"workspaces"`
	Packages   map[string][]json.RawMessage `json:"packages"`
}

type bunPackage struct {
	name, version, sri, installed string
	foreign                       bool
}

func bunName(name string) bool {
	return packageName.MatchString(name) && registryPath("node_modules/"+name) && !strings.HasPrefix(name, "@.") && !strings.HasSuffix(name, "/node_modules")
}

func bunDependencyNames(groups ...map[string]string) bool {
	for _, group := range groups {
		for name := range group {
			if !bunName(name) {
				return false
			}
		}
	}
	return true
}

func bunInstallPath(key string) (string, error) {
	parts := strings.Split(key, "/")
	var installed string
	for len(parts) > 0 {
		name := parts[0]
		parts = parts[1:]
		if strings.HasPrefix(name, "@") && len(parts) != 0 {
			name += "/" + parts[0]
			parts = parts[1:]
		}
		if !bunName(name) {
			return "", errors.New("invalid Bun package path")
		}
		installed = filepath.Join(installed, "node_modules", name)
	}
	return installed, nil
}

func bunReference(input inputs, scratch string, root os.FileInfo) (string, error) {
	bun, err := installedTool("bun", root)
	if err != nil {
		return "", err
	}
	env, err := childEnv(scratch, bun)
	if err != nil {
		return "", err
	}
	env = append(env, "BUN_INSTALL_CACHE_DIR="+filepath.Join(scratch, "cache"), "DO_NOT_TRACK=1", "BUN_FEATURE_FLAG_DISABLE_NATIVE_DEPENDENCY_LINKER=1")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// bun.lock uses JSONC. Parse as data with the installed Bun runtime, outside
	// the checkout, rather than importing the lock or project configuration.
	parse := exec.CommandContext(ctx, bun, "--no-install", "-e", "process.stdout.write(Bun.version+'\\n'+JSON.stringify(Bun.JSONC.parse(await Bun.stdin.text())))")
	parse.Dir, parse.Env, parse.Stdin = scratch, env, bytes.NewReader(input.lock.bytes)
	data, err := parse.Output()
	if err != nil {
		return "", fmt.Errorf("cannot parse bun.lock with the installed Bun runtime: %w", err)
	}
	version, data, ok := bytes.Cut(data, []byte{'\n'})
	if !ok {
		return "", errors.New("cannot read Bun runtime version")
	}
	var lock bunLock
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&lock); err != nil {
		return "", fmt.Errorf("unsupported bun.lock: %w", err)
	}
	if lock.Version != 1 || lock.Config < 0 || lock.Config > 1 || len(lock.Workspaces) != 1 || lock.Workspaces[""] == nil || len(lock.Packages) == 0 {
		return "", errors.New("expected a standalone Bun text lockfile with registry packages")
	}

	manifest, workspace, err := bunInputs(input.manifest.bytes, lock.Workspaces[""], string(version))
	if err != nil {
		return "", err
	}
	lock.Workspaces[""] = workspace
	store, err := npmCachePath()
	if err != nil {
		return "", err
	}
	packages := make([]bunPackage, 0, len(lock.Packages))
	cached := make(map[string]string)
	for key, tuple := range lock.Packages {
		pkg, err := bunRegistryPackage(key, tuple)
		if err != nil {
			return "", fmt.Errorf("Bun lock entry %q: %w", key, err)
		}
		if pkg.foreign {
			continue
		}
		packages = append(packages, pkg)
		cacheKey := pkg.name + "@" + pkg.version + "@@@1"
		if previous, ok := cached[cacheKey]; ok {
			if previous != pkg.sri {
				return "", errors.New("conflicting Bun package integrity hashes")
			}
			continue
		}
		src, err := npmTarballPath(store, pkg.sri)
		if err != nil {
			return "", err
		}
		dst := filepath.Join(scratch, "package.tgz")
		if err := copyLockedTarball(src, dst, pkg.sri); err != nil {
			return "", fmt.Errorf("%s@%s: cannot verify cached registry tarball: %w", pkg.name, pkg.version, err)
		}
		if err := unpackBunCache(dst, filepath.Join(scratch, "cache", cacheKey), pkg); err != nil {
			return "", fmt.Errorf("%s@%s: %w", pkg.name, pkg.version, err)
		}
		if err := os.Remove(dst); err != nil {
			return "", err
		}
		cached[cacheKey] = pkg.sri
	}

	ref := filepath.Join(scratch, "project")
	if err := os.Mkdir(ref, 0700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(ref, "package.json"), manifest, 0600); err != nil {
		return "", err
	}
	safeLock, err := json.Marshal(lock)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(ref, "bun.lock"), safeLock, 0600); err != nil {
		return "", err
	}
	// Use a non-routable registry on older Bun versions too. All package
	// resolvers above use the default registry and every tarball is local.
	cmd := exec.CommandContext(ctx, bun, "install", "--offline", "--ignore-scripts", "--frozen-lockfile", "--linker=hoisted", "--backend=copyfile", "--registry=http://127.0.0.1:0")
	cmd.Dir, cmd.Env = ref, env
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("offline Bun install failed: %w", err)
	}
	for _, pkg := range packages {
		b, err := readInput(filepath.Join(ref, pkg.installed, "package.json"))
		var id struct{ Name, Version string }
		if err != nil || json.Unmarshal(b.bytes, &id) != nil || id.Name != pkg.name || id.Version != pkg.version {
			return "", fmt.Errorf("%s@%s is missing from the isolated Bun install", pkg.name, pkg.version)
		}
	}
	return filepath.Join(ref, "node_modules"), nil
}

// Pass only registry dependency declarations to Bun. Shell scripts, overrides,
// plugins and local workspace paths have no role in a reference install.
type bunManifest struct {
	Name                 string            `json:"name,omitempty"`
	Version              string            `json:"version,omitempty"`
	Dependencies         map[string]string `json:"dependencies,omitempty"`
	DevDependencies      map[string]string `json:"devDependencies,omitempty"`
	PeerDependencies     map[string]string `json:"peerDependencies,omitempty"`
	OptionalDependencies map[string]string `json:"optionalDependencies,omitempty"`
}

func bunInputs(projectData, lockData []byte, actualVersion string) ([]byte, []byte, error) {
	var project struct {
		bunManifest
		PackageManager string `json:"packageManager"`
	}
	var workspace bunManifest
	if err := json.Unmarshal(projectData, &project); err != nil {
		return nil, nil, err
	}
	if project.PackageManager != "" {
		pin, _, _ := strings.Cut(strings.TrimPrefix(project.PackageManager, "bun@"), "+sha")
		if pin != actualVersion {
			return nil, nil, errors.New("installed Bun version does not match packageManager")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(lockData))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&workspace); err != nil {
		return nil, nil, fmt.Errorf("unsupported Bun workspace declaration: %w", err)
	}
	deps := packageRecord{Dependencies: workspace.Dependencies, DevDependencies: workspace.DevDependencies, PeerDependencies: workspace.PeerDependencies, OptionalDependencies: workspace.OptionalDependencies}
	if (workspace.Name != "" && !bunName(workspace.Name)) || !registryOnly(deps) || !bunDependencyNames(workspace.Dependencies, workspace.DevDependencies, workspace.PeerDependencies, workspace.OptionalDependencies) || !maps.Equal(workspace.Dependencies, project.Dependencies) || !maps.Equal(workspace.DevDependencies, project.DevDependencies) || !maps.Equal(workspace.OptionalDependencies, project.OptionalDependencies) || !maps.Equal(workspace.PeerDependencies, project.PeerDependencies) || workspace.Name != project.Name {
		return nil, nil, errors.New("Bun workspace dependencies or name do not match package.json")
	}
	manifest, err := json.Marshal(project.bunManifest)
	if err != nil {
		return nil, nil, err
	}
	root, err := json.Marshal(workspace)
	return manifest, root, err
}

func bunRegistryPackage(key string, tuple []json.RawMessage) (bunPackage, error) {
	var pkg bunPackage
	var id, resolved string
	if len(tuple) != 4 || json.Unmarshal(tuple[0], &id) != nil || json.Unmarshal(tuple[1], &resolved) != nil ||
		json.Unmarshal(tuple[3], &pkg.sri) != nil || resolved != "" && !registryURL(resolved) {
		return pkg, errors.New("expected a registry package with an integrity hash")
	}
	at := strings.LastIndexByte(id, '@')
	if at <= 0 || !bunVersion.MatchString(id[at+1:]) {
		return pkg, errors.New("invalid registry package version")
	}
	pkg.name, pkg.version = id[:at], id[at+1:]
	installed, err := bunInstallPath(key)
	if err != nil || !bunName(pkg.name) || !strings.HasSuffix("/"+filepath.ToSlash(installed), "/node_modules/"+pkg.name) {
		return pkg, errors.New("unsupported nested package name or alias")
	}
	pkg.installed = installed
	if _, _, err := integrityHash(pkg.sri); err != nil {
		return pkg, err
	}
	var deps struct {
		OS, CPU                                              string
		Dependencies, PeerDependencies, OptionalDependencies map[string]string
		OptionalPeers                                        []string
		Bin                                                  json.RawMessage
	}
	dec := json.NewDecoder(bytes.NewReader(tuple[2]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&deps); err != nil {
		return pkg, fmt.Errorf("unsupported package metadata: %w", err)
	}
	if !bunDependencyNames(deps.Dependencies, deps.PeerDependencies, deps.OptionalDependencies) || !registryOnly(packageRecord{Dependencies: deps.Dependencies, PeerDependencies: deps.PeerDependencies, OptionalDependencies: deps.OptionalDependencies}) {
		return pkg, errors.New("non-registry Bun dependency")
	}
	for _, name := range deps.OptionalPeers {
		if !bunName(name) {
			return pkg, errors.New("invalid Bun optional peer name")
		}
	}
	pkg.foreign = (deps.OS != "" && !supported(runtime.GOOS, []string{deps.OS})) || (deps.CPU != "" && !supported(nodeArch(), []string{deps.CPU}))
	var bins map[string]string
	if len(deps.Bin) > 0 {
		var single string
		if json.Unmarshal(deps.Bin, &single) == nil {
			bins = map[string]string{path.Base(pkg.name): single}
		} else if err := json.Unmarshal(deps.Bin, &bins); err != nil {
			return pkg, errors.New("unsupported Bun executable declaration")
		}
	}
	for name, dest := range bins {
		if !packageName.MatchString(name) || strings.Contains(name, "/") || strings.HasPrefix(name, ".") || !filepath.IsLocal(dest) || path.Clean(dest) == "." || strings.Contains(dest, "\\") || path.Clean(dest) != strings.TrimPrefix(dest, "./") {
			return pkg, errors.New("unsupported executable link")
		}
	}
	// Omit any resolved registry URL in the private copy. Use only the
	// verified local cache, regardless of the registry used by the project.
	tuple[1] = json.RawMessage(`""`)
	return pkg, nil
}

// Bun stores expanded package directories. Populate a private cache from
// authenticated tarball bytes, never from user-writable extracted packages.
func unpackBunCache(archive, dest string, pkg bunPackage) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer z.Close()
	r := tar.NewReader(z)
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(h.Name, "/")
		if name == "package" && h.Typeflag == tar.TypeDir {
			continue
		}
		rel, ok := strings.CutPrefix(name, "package/")
		if !ok || !filepath.IsLocal(rel) || rel == "." || path.Clean(rel) != rel || strings.Contains(rel, "\\") {
			return errors.New("unsupported path in Bun package archive")
		}
		p := filepath.Join(dest, rel)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				return err
			}
			out, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, os.FileMode(h.Mode)&0777)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, r)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			return errors.New("unsupported link or special file in Bun package archive")
		}
	}
	b, err := readInput(filepath.Join(dest, "package.json"))
	var manifest struct{ Name, Version string }
	if err != nil || json.Unmarshal(b.bytes, &manifest) != nil || manifest.Name != pkg.name || manifest.Version != pkg.version {
		return errors.New("archive package identity does not match bun.lock")
	}
	return nil
}
