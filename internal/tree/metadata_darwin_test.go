//go:build darwin

package tree

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMacMetadataPreservesUserContent(t *testing.T) {
	for _, name := range []string{"com.apple.ResourceFork", "com.apple.metadata:_kMDItemUserTags", "com.apple.FinderInfo", "devtidy.fixture"} {
		if err := checkAttributeNames([]byte("com.apple.quarantine\x00" + name + "\x00")); err == nil {
			t.Errorf("accepted data attribute %q", name)
		}
	}
	if err := checkAttributeNames([]byte("com.apple.provenance\x00com.apple.quarantine\x00")); err != nil {
		t.Fatal(err)
	}
}

func TestMacMetadataReadsSymlinkNotTarget(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Lsetxattr(file, "devtidy.fixture", []byte("value"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}
	if err := checkMetadata(file); err == nil {
		t.Fatal("accepted file with custom metadata")
	}
	if err := checkMetadata(link); err != nil {
		t.Fatalf("inspected symlink target: %v", err)
	}
	if err := unix.Lsetxattr(link, "devtidy.link", []byte("value"), 0); err != nil {
		t.Fatal(err)
	}
	if err := checkMetadata(link); err == nil {
		t.Fatal("accepted symlink with custom metadata")
	}
}
