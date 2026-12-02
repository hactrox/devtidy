// Package vcs runs read-only Git queries against an explicitly named local checkout.
package vcs

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

const git = "/usr/bin/git"

func invoke(dir string, options []string, args ...string) ([]byte, error) {
	flags := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-C", dir}
	flags = append(flags, options...)
	cmd := exec.Command(git, append(flags, args...)...)
	// Preserve locations needed for the user's ignore/attribute rules. Neither
	// the executable nor repository/index/config overrides come from the caller.
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1"}
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	return cmd.Output()
}

var driverName = regexp.MustCompile(`^[A-Za-z0-9_./+-]+$`)

// Git status normally invokes clean/process filters to compare a tracked file
// with its blob. Disable external drivers: if their raw files differ the status
// may be conservatively dirty, but the query never needs to run project tools.
func statusOptions(dir string) ([]string, error) {
	stage, err := invoke(dir, nil, "ls-files", "--stage", "-z", "--full-name", ":/")
	if err != nil {
		return nil, err
	}
	for entry := range bytes.SplitSeq(stage, []byte{0}) {
		if bytes.HasPrefix(entry, []byte("160000 ")) {
			// Nested Git commands would load additional drivers from each submodule.
			return nil, errors.New("cannot verify the entire Git working tree with submodules while external programs are disabled")
		}
	}
	keys, err := invoke(dir, nil, "config", "--null", "--name-only", "--get-regexp", `^filter\..*\.(clean|process|smudge|required)$`)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && len(keys) == 0 {
			return nil, nil // no drivers configured
		}
		return nil, err
	}
	var options []string
	seen := map[string]bool{}
	for raw := range bytes.SplitSeq(keys, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		key := strings.TrimPrefix(string(raw), "filter.")
		end := strings.LastIndexByte(key, '.')
		if end <= 0 || !driverName.MatchString(key[:end]) {
			return nil, errors.New("cannot safely disable custom Git filters in this working tree")
		}
		prefix := "filter." + key[:end] + "."
		if !seen[prefix] {
			seen[prefix] = true
			options = append(options, "-c", prefix+"clean=", "-c", prefix+"smudge=",
				"-c", prefix+"process=", "-c", prefix+"required=false")
		}
	}
	return options, nil
}

func Output(dir string, args ...string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("missing Git subcommand")
	}
	var opts []string
	if args[0] == "status" {
		var err error
		opts, err = statusOptions(dir)
		if err != nil {
			return nil, fmt.Errorf("check Git working tree: %w", err)
		}
	}
	return invoke(dir, opts, args...)
}
