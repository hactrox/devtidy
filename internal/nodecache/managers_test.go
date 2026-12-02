package nodecache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagerConfigurationChangesInvalidateVerification(t *testing.T) {
	for _, tc := range []struct{ lock, config string }{
		{"yarn.lock", ".yarnrc.yml"},
		{"bun.lock", "bunfig.toml"},
	} {
		t.Run(tc.lock, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "package.json"), []byte("{}"))
			write(t, filepath.Join(dir, tc.lock), []byte("lock fixture"))
			read := func() inputs {
				t.Helper()
				input, err := loadInputs(dir)
				if err != nil {
					t.Fatal(err)
				}
				return input
			}
			before := read()
			config := filepath.Join(dir, tc.config)
			write(t, config, []byte("a"))
			if before.unchanged() == nil {
				t.Fatal("accepted a newly created configuration")
			}
			before = read()
			if err := before.unchanged(); err != nil {
				t.Fatal(err)
			}
			write(t, config, []byte("b"))
			if before.unchanged() == nil {
				t.Fatal("accepted modified configuration")
			}
			before = read()
			if err := os.Remove(config); err != nil {
				t.Fatal(err)
			}
			if before.unchanged() == nil {
				t.Fatal("accepted missing configuration")
			}
		})
	}
}

func TestAmbiguousInstallIsKept(t *testing.T) {
	p := t.TempDir()
	write(t, filepath.Join(p, "package.json"), []byte(`{"packageManager":"npm@10.0.0"}`))
	write(t, filepath.Join(p, "bun.lock"), []byte("{}"))
	if ok, why := Verify(p); ok || !strings.Contains(why, "conflicts") {
		t.Fatalf("conflicting packageManager: %t, %s", ok, why)
	}
	write(t, filepath.Join(p, "yarn.lock"), []byte("# yarn lockfile v1\n"))
	if ok, why := Verify(p); ok || !strings.Contains(why, "multiple lockfiles") {
		t.Fatalf("multiple lockfiles: %t, %s", ok, why)
	}
}
