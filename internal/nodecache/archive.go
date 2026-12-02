package nodecache

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func npmCachePath() (string, error) {
	store := os.Getenv("npm_config_cache")
	if store == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("cannot locate the user's npm cache")
		}
		store = filepath.Join(home, ".npm")
	}
	if !filepath.IsAbs(store) {
		return "", errors.New("npm cache path must be absolute")
	}
	return store, nil
}

func integrityHash(sri string) (hash.Hash, []byte, error) {
	algorithm, encoded, _ := strings.Cut(sri, "-")
	var h hash.Hash
	switch algorithm {
	case "sha512":
		h = sha512.New()
	case "sha256":
		h = sha256.New()
	default:
		return nil, nil, errors.New("lockfile must specify a SHA-512 or SHA-256 integrity hash")
	}
	digest, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(digest) != h.Size() {
		return nil, nil, errors.New("invalid lockfile integrity hash")
	}
	return h, digest, nil
}

func npmTarballPath(store, sri string) (string, error) {
	_, digest, err := integrityHash(sri)
	if err != nil {
		return "", err
	}
	algorithm, _, _ := strings.Cut(sri, "-")
	h := hex.EncodeToString(digest)
	return filepath.Join(store, "_cacache", "content-v2", algorithm, h[:2], h[2:4], h[4:]), nil
}

// Copy bytes into a private cache. A mutable cache entry or a hard link to
// the installed tree cannot provide the reference independently of the lock.
func copyLockedTarball(src, dst, sri string) error {
	h, digest, err := integrityHash(sri)
	if err != nil {
		return err
	}
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("cached archive is not a regular file")
	}
	source, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer source.Close()
	st, err = source.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return errors.New("cannot read a regular cached archive")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(io.MultiWriter(out, h), source)
	closeErr := out.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil && !bytes.Equal(h.Sum(nil), digest) {
		err = errors.New("cached archive failed the lockfile integrity check")
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

func seed(store, cache, sri string) error {
	source, err := npmTarballPath(store, sri)
	if err != nil {
		return err
	}
	dest, err := npmTarballPath(cache, sri)
	if err != nil {
		return err
	}
	if err := copyLockedTarball(source, dest, sri); err != nil {
		return fmt.Errorf("cannot use locked tarball from the npm cache: %w", err)
	}
	return nil
}
