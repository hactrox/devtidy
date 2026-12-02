// Package tree compares installed content without following symbolic links.
// Digests deliberately exclude inode numbers and timestamps so two independent
// installations can match. Identity is checked separately before moving a candidate.
package tree

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

type ID struct {
	Device uint64
	Inode  uint64
}

func Identity(info fs.FileInfo) ID {
	s := info.Sys().(*syscall.Stat_t)
	return ID{uint64(s.Dev), uint64(s.Ino)}
}

type Snapshot struct {
	Digest string
	ID     ID
	Bytes  int64
}

type Guard func(rel string, info fs.FileInfo) error

// Record is comparable. Paths, modes, contents and link targets all participate.
type Record struct {
	Path    string
	Mode    fs.FileMode
	Content string
}

func visit(path string, guard Guard, emit func(Record)) (Snapshot, error) {
	var snap Snapshot
	base := filepath.Base(path)
	r, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return snap, err
	}
	defer r.Close()
	first, err := r.Lstat(base)
	if err != nil {
		return snap, err
	}
	snap.ID = Identity(first)
	digest := sha256.New()
	links := make(map[uint64]struct{})
	err = fs.WalkDir(r.FS(), base, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := r.Lstat(name)
		if err != nil {
			return err
		}
		id := Identity(info)
		rel, err := filepath.Rel(base, name)
		if err != nil {
			return err
		}
		if id.Device != snap.ID.Device || info.IsDir() != entry.IsDir() {
			return fmt.Errorf("encountered a mount point or a change in file type at %q during traversal", rel)
		}
		if err := checkMetadata(filepath.Join(filepath.Dir(path), name)); err != nil {
			return fmt.Errorf("%q: %w", rel, err)
		}
		if guard != nil {
			if err := guard(rel, info); err != nil {
				return err
			}
		}
		record := Record{Path: rel, Mode: info.Mode()}
		switch {
		case info.Mode().IsRegular():
			f, err := r.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			opened, err := f.Stat()
			if err != nil {
				return err
			}
			if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
				return fmt.Errorf("file %q was replaced during inspection", rel)
			}
			h := sha256.New()
			n, err := io.Copy(h, f)
			if err != nil {
				return err
			}
			after, err := f.Stat()
			if err != nil {
				return err
			}
			if n != info.Size() || n != after.Size() || !info.ModTime().Equal(after.ModTime()) || after.Mode() != info.Mode() {
				return fmt.Errorf("file %q changed while being read", rel)
			}
			record.Content = hex.EncodeToString(h.Sum(nil))
		case info.Mode()&os.ModeSymlink != 0:
			record.Content, err = r.Readlink(name)
			if err != nil {
				return err
			}
		case !info.IsDir():
			return fmt.Errorf("found a special file at %q", rel)
		}
		fmt.Fprintf(digest, "%q\x00%d\x00%q\n", record.Path, uint32(record.Mode), record.Content)
		if emit != nil {
			emit(record)
		}
		st := info.Sys().(*syscall.Stat_t)
		if !info.IsDir() && st.Nlink > 1 {
			if _, ok := links[id.Inode]; ok {
				return nil
			}
			links[id.Inode] = struct{}{}
		}
		snap.Bytes += st.Blocks * 512
		return nil
	})
	if err != nil {
		return snap, err
	}
	last, err := r.Lstat(base)
	if err != nil {
		return snap, err
	}
	if !os.SameFile(first, last) || !first.ModTime().Equal(last.ModTime()) {
		return snap, fmt.Errorf("path %q changed during the scan", path)
	}
	snap.Digest = hex.EncodeToString(digest.Sum(nil))
	return snap, nil
}

func Observe(path string, guard Guard) (Snapshot, error) { return visit(path, guard, nil) }

func Fingerprint(path string) (string, error) {
	s, err := Observe(path, nil)
	return s.Digest, err
}

// Difference returns one differing relative path, including a missing/extra entry.
func Difference(a, b string) (string, error) {
	records := make(map[string]Record)
	_, err := visit(a, nil, func(r Record) { records[r.Path] = r })
	if err != nil {
		return "", err
	}
	diff := ""
	_, err = visit(b, nil, func(r Record) {
		old, ok := records[r.Path]
		if diff == "" && (!ok || old != r) {
			diff = r.Path
		}
		delete(records, r.Path)
	})
	if err != nil {
		return "", err
	}
	if diff == "" {
		for path := range records {
			if diff == "" || path < diff {
				diff = path
			}
		}
	}
	return diff, nil
}
