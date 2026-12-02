package rules

import (
	"compress/gzip"
	"encoding/binary"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var tsVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][a-zA-Z0-9.+-]+)?$`)

func tsBuildInfo(dir, name string) []Candidate {
	base := strings.TrimSuffix(name, ".tsbuildinfo")
	if !(base == "tsconfig" || strings.HasPrefix(base, "tsconfig.")) || !regular(filepath.Join(dir, base+".json")) {
		return nil
	}
	type program struct {
		FileNames []string `json:"fileNames"`
	}
	var info struct {
		Version string `json:"version"`
		program
		Program program `json:"program"`
	}
	p := filepath.Join(dir, name)
	if !jsonFile(p, &info) || !tsVersion.MatchString(info.Version) || len(info.FileNames)+len(info.Program.FileNames) == 0 {
		return nil
	}
	return []Candidate{{p, "TypeScript"}}
}

func nextSource(dir string) bool {
	for _, folder := range []string{"app", "pages", "src/app", "src/pages"} {
		root := filepath.Join(dir, folder)
		if !directory(root) || !directory(filepath.Dir(root)) {
			continue
		}
		found := false
		_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() && p != root && (strings.HasPrefix(e.Name(), ".") || e.Name() == "node_modules") {
				return fs.SkipDir
			}
			switch filepath.Ext(p) {
			case ".js", ".jsx", ".ts", ".tsx", ".mdx":
				if regular(p) {
					found = true
					return fs.SkipAll
				}
			}
			return nil
		})
		if found {
			return true
		}
	}
	return false
}

type buildManifest struct {
	Pages            map[string][]string `json:"pages"`
	PolyfillFiles    []string            `json:"polyfillFiles"`
	DevFiles         []string            `json:"devFiles"`
	RootMainFiles    []string            `json:"rootMainFiles"`
	LowPriorityFiles []string            `json:"lowPriorityFiles"`
}

func nextOutputs(dir string) []Candidate {
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	root := filepath.Join(dir, ".next")
	if !directory(root) || !jsonFile(filepath.Join(dir, "package.json"), &pkg) ||
		(pkg.Dependencies["next"] == "" && pkg.DevDependencies["next"] == "") || !nextSource(dir) {
		return nil
	}
	var out []Candidate
	for _, build := range []string{root, filepath.Join(root, "dev")} {
		if !directory(build) || !directory(filepath.Join(build, "server")) {
			continue
		}
		var m buildManifest
		manifest := filepath.Join(build, "build-manifest.json")
		if !jsonFile(manifest, &m) || (m.Pages == nil && m.RootMainFiles == nil) {
			continue
		}
		// Keep the manifest available as provenance when the plan is reapplied.
		groups := [][]string{m.PolyfillFiles, m.DevFiles, m.RootMainFiles, m.LowPriorityFiles}
		for _, files := range m.Pages {
			groups = append(groups, files)
		}
		seen := map[string]bool{}
		for _, files := range groups {
			for _, asset := range files {
				if seen[asset] || filepath.ToSlash(filepath.Clean(asset)) != asset ||
					!(strings.HasPrefix(asset, "static/chunks/") || strings.HasPrefix(asset, "static/css/")) ||
					!(strings.HasSuffix(asset, ".js") || strings.HasSuffix(asset, ".css")) {
					continue
				}
				p := filepath.Join(build, asset)
				if localRegular(build, p) {
					seen[asset] = true
					out = append(out, Candidate{p, "Next.js"})
				}
			}
		}
		out = append(out, webpackCaches(build)...)
	}
	return out
}

var webpackFlavor = regexp.MustCompile(`^(client|server|edge-server)-(development|production)(?:-fallback)?$`)
var webpackPack = regexp.MustCompile(`^(index|[0-9]+)\.pack(?:\.gz)?(?:\.old)?$`)

func webpackCaches(build string) []Candidate {
	root := filepath.Join(build, "cache", "webpack")
	if !directory(filepath.Dir(root)) || !directory(root) {
		return nil
	}
	dirs, _ := os.ReadDir(root)
	var out []Candidate
	for _, e := range dirs {
		if !e.IsDir() || !webpackFlavor.MatchString(e.Name()) {
			continue
		}
		cache := filepath.Join(root, e.Name())
		files, err := os.ReadDir(cache)
		if err != nil || len(files) == 0 {
			continue
		}
		valid := true
		for _, f := range files {
			if !webpackPack.MatchString(f.Name()) || !packHeader(filepath.Join(cache, f.Name())) {
				valid = false
				break
			}
		}
		if valid {
			out = append(out, Candidate{cache, "Next.js"})
		}
	}
	return out
}

func packHeader(p string) bool {
	if !regular(p) {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(strings.TrimSuffix(p, ".old"), ".gz") {
		z, err := gzip.NewReader(f)
		if err != nil {
			return false
		}
		defer z.Close()
		r = z
	}
	var b [4]byte
	_, err = io.ReadFull(r, b[:])
	return err == nil && binary.LittleEndian.Uint32(b[:]) == 0x01637077
}

var pycName = regexp.MustCompile(`^(.+)\.(?:cpython|pypy)-[a-zA-Z0-9_-]+(?:\.opt-[0-9]+)?\.pyc$`)

func pythonBytecode(dir string) []Candidate {
	cache := filepath.Join(dir, "__pycache__")
	if !directory(cache) {
		return nil
	}
	files, _ := os.ReadDir(cache)
	var out []Candidate
	for _, e := range files {
		m := pycName.FindStringSubmatch(e.Name())
		if len(m) == 0 {
			continue
		}
		src := filepath.Join(dir, m[1]+".py")
		path := filepath.Join(cache, e.Name())
		st, err := os.Lstat(src)
		if err != nil || !st.Mode().IsRegular() || !regular(path) {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		var hdr [17]byte
		_, err = io.ReadFull(f, hdr[:])
		f.Close()
		// PEP 552 timestamp-mode header and marshalled code-object type. Unknown
		// modes stay untouched; a mismatching header might belong to older source.
		if err == nil && hdr[2] == '\r' && hdr[3] == '\n' && hdr[16]&0x7f == 'c' &&
			binary.LittleEndian.Uint32(hdr[4:8]) == 0 &&
			binary.LittleEndian.Uint32(hdr[8:12]) == uint32(st.ModTime().Unix()) &&
			binary.LittleEndian.Uint32(hdr[12:16]) == uint32(st.Size()) {
			out = append(out, Candidate{path, "Python"})
		}
	}
	return out
}

func solidity(dir string) []Candidate {
	foundry := regular(filepath.Join(dir, "foundry.toml"))
	hardhat := false
	for _, ext := range []string{"js", "ts", "cjs", "mjs", "cts", "mts"} {
		hardhat = hardhat || regular(filepath.Join(dir, "hardhat.config."+ext))
	}
	if !foundry && !hardhat {
		return nil
	}
	var out []Candidate
	for _, folder := range []string{"cache", "cache_hardhat"} {
		cache := filepath.Join(dir, folder, "solidity-files-cache.json")
		if !localRegular(dir, cache) {
			continue
		}
		var m struct {
			Format *string        `json:"_format"`
			Paths  map[string]any `json:"paths"`
			Builds []any          `json:"builds"`
			Files  map[string]struct {
				ContentHash string `json:"contentHash"`
			} `json:"files"`
		}
		if !jsonFile(cache, &m) || m.Format == nil || len(m.Files) == 0 {
			continue
		}
		var kind string
		switch {
		case hardhat && *m.Format == "hh-sol-cache-2":
			kind = "Hardhat"
		case foundry && *m.Format == "" && m.Paths != nil && m.Builds != nil:
			kind = "Foundry"
		default:
			continue
		}
		valid := true
		for source, record := range m.Files {
			p := source
			if !filepath.IsAbs(p) {
				p = filepath.Join(dir, p)
			}
			if record.ContentHash == "" || (filepath.Ext(p) != ".sol" && filepath.Ext(p) != ".yul") || !localRegular(dir, p) {
				valid = false
				break
			}
		}
		if valid {
			out = append(out, Candidate{cache, kind})
		}
	}
	return out
}
