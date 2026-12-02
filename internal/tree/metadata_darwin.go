//go:build darwin

package tree

import (
	"bytes"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// Llistxattr reads the names on the entry itself, including on symbolic links.
// Never read values: Finder tags and resource forks may contain personal data.
func checkMetadata(path string) error {
	var buf [256]byte
	n, err := unix.Llistxattr(path, buf[:])
	if errors.Is(err, unix.ERANGE) {
		// The complete set of permitted names fits easily. A longer list necessarily
		// contains additional attributes; there is no need to allocate and retry.
		return fmt.Errorf("%q has additional macOS extended attributes", path)
	}
	if err != nil {
		return fmt.Errorf("cannot inspect macOS extended attributes on %q: %w", path, err)
	}
	if err := checkAttributeNames(buf[:n]); err != nil {
		return fmt.Errorf("%q: %w", path, err)
	}
	return nil
}

func checkAttributeNames(names []byte) error {
	for len(names) > 0 {
		i := bytes.IndexByte(names, 0)
		if i <= 0 {
			return errors.New("invalid list of extended attribute names")
		}
		// These two macOS attributes describe arrival/provenance. All other
		// attributes, including FinderInfo, resource forks, ACL-related metadata
		// exposed here, tags and third-party annotations, preserve the entry.
		switch name := string(names[:i]); name {
		case "com.apple.provenance", "com.apple.quarantine":
		default:
			return fmt.Errorf("extended attribute %q must be preserved", name)
		}
		names = names[i+1:]
	}
	return nil
}
