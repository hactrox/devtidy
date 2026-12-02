package rules

import (
	"debug/buildinfo"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"devtidy/internal/vcs"
)

var majorVersion = regexp.MustCompile(`^v([2-9]|[1-9][0-9]+)$`)

func goModule(dir string) string {
	data, err := readSmall(filepath.Join(dir, "go.mod"), 4<<20)
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "module" {
			continue
		}
		name := fields[1]
		if strings.HasPrefix(name, `"`) || strings.HasPrefix(name, "`") {
			name, err = strconv.Unquote(name)
			if err != nil {
				return ""
			}
		}
		if !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != name || strings.ContainsAny(name, "\\\x00") {
			return ""
		}
		return name
	}
	return ""
}

func hasMain(dir string) bool {
	files, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, f := range files {
		p := filepath.Join(dir, f.Name())
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") || !regular(p) {
			continue
		}
		b, err := readSmall(p, 16<<20)
		if err != nil {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), p, b, parser.SkipObjectResolution)
		if err != nil || file.Name.Name != "main" {
			continue
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if ok && fn.Recv == nil && fn.Name.Name == "main" && fn.Body != nil &&
				len(fn.Type.Params.List) == 0 && fn.Type.Results == nil {
				return true
			}
		}
	}
	return false
}

func cleanRevision(dir string) string {
	revision, err := vcs.Output(dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return ""
	}
	state, err := vcs.Output(dir, "status", "--porcelain=v1", "--untracked-files=normal", "--ignore-submodules=all")
	if err != nil || len(state) != 0 {
		return ""
	}
	return strings.TrimSpace(string(revision))
}

func standardGoOutputs(dir, pkg, name string) []string {
	var files []string
	for _, folder := range []string{pkg, dir, filepath.Join(dir, "bin"), filepath.Join(dir, "build", "bin")} {
		for _, suffix := range []string{"", ".exe"} {
			files = append(files, filepath.Join(folder, name+suffix))
		}
	}
	return files
}

func goBinaries(dir string) []Candidate {
	module := goModule(dir)
	if module == "" {
		return nil
	}
	packages := []string{dir}
	cmdDir := filepath.Join(dir, "cmd")
	if directory(cmdDir) && !regular(filepath.Join(cmdDir, "go.mod")) {
		items, _ := os.ReadDir(cmdDir)
		for _, e := range items {
			sub := filepath.Join(cmdDir, e.Name())
			if e.IsDir() && !regular(filepath.Join(sub, "go.mod")) {
				packages = append(packages, sub)
			}
		}
	}
	var out []Candidate
	revision := sync.OnceValue(func() string { return cleanRevision(dir) })
	declared := declaredGoOutputs(dir, revision)
	seen := make(map[string]bool)
	for _, pkg := range packages {
		rel, _ := filepath.Rel(dir, pkg)
		pkgPath := path.Join(module, filepath.ToSlash(rel))
		name := path.Base(pkgPath)
		if pkg == dir && majorVersion.MatchString(name) {
			name = path.Base(path.Dir(pkgPath))
		}
		mainChecked, mainExists := false, false
		standard := standardGoOutputs(dir, pkg, name)
		for _, file := range append(standard, declared[pkg]...) {
			if seen[file] || !localRegular(dir, file) {
				continue
			}
			info, err := buildinfo.ReadFile(file)
			if err != nil || info.Path != pkgPath || info.Main.Path != module {
				continue
			}
			settings := make(map[string]string, len(info.Settings))
			for _, s := range info.Settings {
				settings[s.Key] = s.Value
			}
			if settings["-buildmode"] != "exe" && settings["-buildmode"] != "pie" {
				continue
			}
			if settings["vcs"] != "git" || settings["vcs.modified"] != "false" || settings["vcs.revision"] == "" ||
				settings["GOOS"] != runtime.GOOS || settings["GOARCH"] != runtime.GOARCH {
				continue
			}
			if revision() != settings["vcs.revision"] {
				continue
			}
			if !mainChecked {
				mainExists = hasMain(pkg)
				mainChecked = true
			}
			if mainExists {
				seen[file] = true
				out = append(out, Candidate{file, "Go"})
			}
		}
	}
	return out
}
