package nodecache

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

type inputFile struct {
	bytes []byte
	stat  os.FileInfo
}

func same(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime().Equal(b.ModTime())
}

func readInput(path string) (inputFile, error) {
	var result inputFile
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return result, err
	}
	defer f.Close()
	start, err := f.Stat()
	if err != nil {
		return result, err
	}
	const max = 64 << 20
	if !start.Mode().IsRegular() || start.Size() > max {
		return result, fmt.Errorf("unsupported manifest or lockfile %s", filepath.Base(path))
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return result, err
	}
	end, err := os.Lstat(path)
	if err != nil || int64(len(data)) != start.Size() || !same(start, end) {
		return result, fmt.Errorf("%s changed while being read", filepath.Base(path))
	}
	return inputFile{bytes: data, stat: start}, nil
}

type inputs struct {
	project        string
	dir            os.FileInfo
	name           string
	manifest, lock inputFile
	configs        map[string]inputFile
}

// Copy only the inputs needed for an isolated install, preserving the
// exact byte slices used by the verifier until the final stability check.
func loadInputs(project string) (inputs, error) {
	p := inputs{project: project}
	var err error
	p.dir, err = os.Lstat(project)
	if err != nil {
		return p, err
	}
	if !p.dir.IsDir() {
		return p, errors.New("project path must be a directory and cannot be a symlink")
	}
	for _, f := range []string{"package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock", "bun.lockb"} {
		_, err := os.Lstat(filepath.Join(project, f))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return p, err
		}
		if p.name != "" {
			return p, errors.New("multiple lockfiles found, cannot determine the package manager")
		}
		p.name = f
	}
	switch p.name {
	case "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "bun.lock":
	case "bun.lockb":
		return p, errors.New("binary bun.lockb verification is not supported")
	case "":
		return p, errors.New("no supported lockfile next to node_modules")
	default:
		return p, fmt.Errorf("unsupported lockfile %s", p.name)
	}
	p.manifest, err = readInput(filepath.Join(project, "package.json"))
	if err != nil {
		return p, err
	}
	p.lock, err = readInput(filepath.Join(project, p.name))
	if err != nil {
		return p, err
	}
	var configNames []string
	switch p.name {
	case "bun.lock":
		configNames = []string{".npmrc", "bunfig.toml"}
	case "yarn.lock":
		configNames = []string{".npmrc", ".yarnrc", ".yarnrc.yml"}
	}
	p.configs = make(map[string]inputFile, len(configNames))
	for _, name := range configNames {
		file, err := readInput(filepath.Join(project, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return p, fmt.Errorf("cannot verify %s: %w", name, err)
		}
		p.configs[name] = file
	}
	return p, nil
}

func (p inputs) unchanged() error {
	now, err := loadInputs(p.project)
	if err != nil || p.name != now.name || !os.SameFile(p.dir, now.dir) ||
		!same(p.manifest.stat, now.manifest.stat) || !bytes.Equal(p.manifest.bytes, now.manifest.bytes) ||
		!same(p.lock.stat, now.lock.stat) || !bytes.Equal(p.lock.bytes, now.lock.bytes) {
		return errors.New("project directory, manifest, or lockfile changed during verification")
	}
	if len(p.configs) != len(now.configs) {
		return errors.New("package manager configuration changed during verification")
	}
	for name, file := range p.configs {
		current, ok := now.configs[name]
		if !ok || !same(file.stat, current.stat) || !bytes.Equal(file.bytes, current.bytes) {
			return fmt.Errorf("%s changed during verification", name)
		}
	}
	return nil
}
