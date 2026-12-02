package nodecache

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBunCleanInstallAndEdits(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("requires Bun")
	}
	p, _, archive := fixture(t)
	locked, err := os.ReadFile(filepath.Join(p, "package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	var npm npmLock
	if err := json.Unmarshal(locked, &npm); err != nil {
		t.Fatal(err)
	}
	sri := npm.Packages["node_modules/fixture"].Integrity
	if err := os.Remove(filepath.Join(p, "package-lock.json")); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(p, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	// A real Bun install from a local tarball needs no registry or warm cache.
	// Only change the fixture's source locator after installation.
	arc := filepath.Join(t.TempDir(), "fixture.tgz")
	if err := copyLockedTarball(archive, arc, sri); err != nil {
		t.Fatal(err)
	}
	local, _ := json.Marshal(map[string]any{"name": "demo", "dependencies": map[string]string{"fixture": "file:" + arc}})
	write(t, filepath.Join(p, "package.json"), local)
	scratch := t.TempDir()
	cmd := exec.Command(bun, "install", "--offline", "--ignore-scripts")
	cmd.Dir = p
	cmd.Env, err = childEnv(scratch, bun)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(cmd.Env, "BUN_INSTALL_CACHE_DIR="+filepath.Join(scratch, "cache"))
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bun install: %s: %v", b, err)
	}
	write(t, filepath.Join(p, "package.json"), manifest)
	lock := `{"lockfileVersion":1,"configVersion":1,"workspaces":{"":{"name":"demo","dependencies":{"fixture":"1.0.0",},},},"packages":{"fixture":["fixture@1.0.0","",{"bin":{"fixture":"index.js"}},"` + sri + `"],},}`
	write(t, filepath.Join(p, "bun.lock"), []byte(lock))
	if ok, why := Verify(p); !ok {
		t.Fatalf("unmodified Bun install: %s", why)
	}
	file := filepath.Join(p, "node_modules", "fixture", "index.js")
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	write(t, file, []byte("// manual edit\n"))
	if ok, why := Verify(p); ok || !strings.Contains(why, "index.js") {
		t.Fatalf("modified Bun install: %s", why)
	}
	write(t, file, original)
	if _, err := os.Stat(filepath.Join(p, "node_modules", "fixture", "script-ran")); !os.IsNotExist(err) {
		t.Fatalf("lifecycle marker: %v", err)
	}
	write(t, archive, []byte("changed cache"))
	if ok, why := Verify(p); ok || !strings.Contains(why, "integrity") {
		t.Fatalf("corrupt Bun archive: %s", why)
	}
}

func TestBunLockValidation(t *testing.T) {
	sri := `"sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="`
	tuple := func(id, meta string) []json.RawMessage {
		return []json.RawMessage{json.RawMessage(id), json.RawMessage(`""`), json.RawMessage(meta), json.RawMessage(sri)}
	}
	for _, test := range []struct{ key, id, meta string }{
		{"fixture", `"fixture@../tool"`, `{}`},
		{"fixture", `"fixture@1.0.0"`, `{"bin":{"foo":"../../foo"}}`},
		{"fixture", `"fixture@1.0.0"`, `{"bin":"../../foo"}`},
		{"fixture", `"fixture@1.0.0"`, `{"dependencies":{"..":"1.0.0"}}`},
		{"@scope/fixture", `"fixture@1.0.0"`, `{}`},
		{"a/../fixture", `"fixture@1.0.0"`, `{}`},
	} {
		if _, err := bunRegistryPackage(test.key, tuple(test.id, test.meta)); err == nil {
			t.Errorf("accepted %s %s %s", test.key, test.id, test.meta)
		}
	}
	if _, err := bunRegistryPackage("fixture", tuple(`"fixture@1.0.0"`, `{"bin":"./index.js"}`)); err != nil {
		t.Fatalf("single executable declaration: %v", err)
	}
	pkg, err := bunRegistryPackage("@scope/pkg/fixture", tuple(`"fixture@1.0.0"`, `{"os":"aix","cpu":"ppc64"}`))
	if err != nil || !pkg.foreign || pkg.installed != filepath.Join("node_modules", "@scope", "pkg", "node_modules", "fixture") {
		t.Fatalf("platform or nested package: %+v %v", pkg, err)
	}
	m := []byte(`{"name":"app","dependencies":{"fixture":"^1.0.0"}}`)
	for _, root := range []string{`{"name":"app","dependencies":{"fixture":"file:../x"}}`, `{"name":"app","dependencies":{"fixture":"^1.0.0"},"workspaces":["../x"]}`} {
		if _, _, err := bunInputs(m, []byte(root), "1.3.12"); err == nil {
			t.Errorf("accepted workspace %s", root)
		}
	}
	if _, _, err := bunInputs([]byte(`{"name":"app","packageManager":"bun@9.9.9"}`), []byte(`{"name":"app"}`), "1.3.12"); err == nil {
		t.Error("accepted conflicting Bun version")
	}
}
