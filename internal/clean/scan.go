package clean

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"devtidy/internal/nodecache"
	"devtidy/internal/rules"
	"devtidy/internal/tree"
)

type item struct {
	project   string
	candidate rules.Candidate
	snapshot  tree.Snapshot
}

type Engine struct {
	Out  io.Writer
	Move func(string) error // tests can substitute a local move
}

func New(out io.Writer) Engine {
	return Engine{Out: out, Move: func(p string) error {
		cmd := exec.Command("/usr/bin/trash", "-s", p)
		if msg, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("trash: %w %q", err, string(msg))
		}
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			return fmt.Errorf("path still exists or was recreated")
		}
		return nil
	}}
}

func candidates(project string, entries []os.DirEntry) ([]rules.Candidate, error) {
	cs, err := rules.Detect(project, entries)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Name() == "node_modules" {
			cs = append(cs, rules.Candidate{Path: filepath.Join(project, "node_modules"), Kind: "Node"})
		}
	}
	return cs, nil
}

func evaluate(root string, device uint64, project string, c rules.Candidate, guard gitGuard) (item, error) {
	var result item
	rel, err := filepath.Rel(project, c.Path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return result, fmt.Errorf("candidate path is outside the project")
	}
	if err = inScope(root, c.Path, device); err != nil {
		return result, err
	}
	if err = guard.check(c.Path); err != nil {
		return result, err
	}
	s, err := tree.Observe(c.Path, protected)
	if err != nil {
		return result, err
	}
	if c.Kind == "Node" {
		ok, detail := nodecache.Verify(project)
		if !ok {
			return result, errors.New(detail)
		}
		again, err := tree.Fingerprint(c.Path)
		if err != nil {
			return result, err
		}
		if again != s.Digest {
			return result, fmt.Errorf("dependency tree changed during verification")
		}
	}
	return item{project: project, candidate: c, snapshot: s}, nil
}

// Scan lists verified candidates and, when requested, rechecks those same
// candidates before moving them to Trash. A traversal error cancels all moves.
func (e Engine) Scan(input string, apply bool) error {
	root, id, err := projectRoot(input)
	if err != nil {
		return err
	}
	var items []item
	var total int64
	g := gitGuard{}
	var walk func(string) error
	walk = func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, d := range entries {
			if d.Name() == ".hg" || d.Name() == ".svn" {
				return nil
			}
		}
		cs, err := candidates(dir, entries)
		if err != nil {
			return err
		}
		for _, c := range cs {
			item, err := evaluate(root, id.Device, dir, c, g)
			if err != nil {
				fmt.Fprintf(e.Out, "Skipped %q: %s\n", c.Path, err)
				continue
			}
			items = append(items, item)
			total += item.snapshot.Bytes
			fmt.Fprintf(e.Out, "%9.2f MB  %-10s %q\n", float64(item.snapshot.Bytes)/1e6, c.Kind, c.Path)
		}
		for _, d := range entries {
			if !d.IsDir() || strings.HasPrefix(d.Name(), ".") || pruned[folded(d.Name())] {
				continue
			}
			child := filepath.Join(dir, d.Name())
			if err := inScope(root, child, id.Device); err != nil {
				fmt.Fprintf(e.Out, "Skipped %q: %s\n", child, err)
				continue
			}
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "Candidates: %d, estimated size: %.2f MB\n", len(items), float64(total)/1e6)
	if !apply {
		return nil
	}
	currentRoot, currentID, err := projectRoot(root)
	if err != nil {
		return err
	}
	if currentRoot != root || currentID != id {
		return errors.New("scan root was replaced or moved")
	}
	moved, skipped := 0, 0
	for _, want := range items {
		path := want.candidate.Path
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			fmt.Fprintf(e.Out, "Already gone: %q\n", path)
			continue
		}
		if err := e.applyItem(root, id.Device, want); err != nil {
			fmt.Fprintf(e.Out, "Skipped %q: %s\n", path, err)
			skipped++
			continue
		}
		moved++
		fmt.Fprintf(e.Out, "Moved to Trash: %q\n", path)
	}
	fmt.Fprintf(e.Out, "Moved: %d, skipped: %d\n", moved, skipped)
	if skipped > 0 {
		return errors.New("some candidates changed, failed verification, or could not be moved (see details above)")
	}
	return nil
}

func (e Engine) applyItem(root string, device uint64, want item) error {
	project := want.project
	path := want.candidate.Path
	if err := inScope(root, project, device); err != nil {
		return err
	}
	if err := inScope(root, path, device); err != nil {
		return err
	}
	if _, _, err := projectRoot(project); err != nil {
		return err
	}
	entries, err := os.ReadDir(project)
	if err != nil {
		return err
	}
	cs, err := candidates(project, entries)
	if err != nil {
		return err
	}
	for _, c := range cs {
		if c.Path != path || c.Kind != want.candidate.Kind {
			continue
		}
		current, err := evaluate(root, device, project, c, gitGuard{})
		if err != nil {
			return err
		}
		if current.snapshot.ID != want.snapshot.ID || current.snapshot.Digest != want.snapshot.Digest {
			return errors.New("contents, permissions, links, or file identity changed since the scan")
		}
		// Git checks can be slow. Check the approved tree again after them.
		if err := (gitGuard{}).check(path); err != nil {
			return err
		}
		if err := inScope(root, path, device); err != nil {
			return err
		}
		last, err := tree.Observe(path, protected)
		if err != nil {
			return err
		}
		if last.ID != want.snapshot.ID || last.Digest != want.snapshot.Digest {
			return errors.New("contents or file identity changed before the move")
		}
		if err := inScope(root, path, device); err != nil {
			return err
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if tree.Identity(fi) != last.ID {
			return errors.New("path was replaced before the move")
		}
		return e.Move(path)
	}
	return errors.New("cannot verify that the project can rebuild this path")
}
