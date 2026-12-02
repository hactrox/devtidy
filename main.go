// Command devtidy previews and trashes verified, regenerable development outputs.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"devtidy/internal/clean"
)

const usage = `devtidy finds rebuildable project files and moves them to the macOS Trash.

  devtidy [path]          List candidates with their paths and sizes.
  devtidy [path] -apply   Recheck candidates and move them to the Trash.
  devtidy help

The default path is ~/projects. Scans run offline and skip unverified items.
Before using -apply, stop any build or dev server writing to the listed paths.
`

func run(args []string, out io.Writer) error {
	if len(args) > 0 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		if len(args) != 1 {
			return errors.New("usage: devtidy help")
		}
		fmt.Fprint(out, usage)
		return nil
	}

	apply := len(args) > 0 && args[len(args)-1] == "-apply"
	if apply {
		args = args[:len(args)-1]
	}
	var path string
	switch {
	case len(args) == 0:
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolve default path ~/projects: %w", err)
		}
		path = filepath.Join(home, "projects")
	case len(args) == 1 && args[0] != "" && !strings.HasPrefix(args[0], "-"):
		path = args[0]
	default:
		return errors.New("usage: devtidy [path] [-apply]")
	}
	return clean.New(out).Scan(path, apply)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "devtidy:", err)
		os.Exit(1)
	}
}
