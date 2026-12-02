package nodecache

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

func referenceTree(input inputs, scratch string, root os.FileInfo) (string, error) {
	switch input.name {
	case "package-lock.json", "npm-shrinkwrap.json":
		return npmReference(input, scratch, root)
	case "bun.lock", "yarn.lock":
	default:
		return "", fmt.Errorf("unsupported lockfile %s", input.name)
	}

	manager := strings.TrimSuffix(input.name, ".lock")
	var manifest struct {
		packageRecord
		PackageManager string          `json:"packageManager"`
		Resolutions    json.RawMessage `json:"resolutions"`
		Patches        json.RawMessage `json:"patchedDependencies"`
	}
	if err := json.Unmarshal(input.manifest.bytes, &manifest); err != nil {
		return "", err
	}
	if manifest.PackageManager != "" && !strings.HasPrefix(manifest.PackageManager, manager+"@") {
		return "", fmt.Errorf("packageManager conflicts with %s", input.name)
	}
	if !registryOnly(manifest.packageRecord) || len(manifest.Resolutions) != 0 || len(manifest.Patches) != 0 {
		return "", errors.New("offline verification requires a standalone project with registry dependencies and no patches or overrides")
	}
	modernYarn := false
	if manager == "yarn" {
		for line := range bytes.SplitSeq(input.lock.bytes, []byte("\n")) {
			if bytes.Equal(bytes.TrimRight(line, " \t\r"), []byte("__metadata:")) {
				modernYarn = true
				break
			}
		}
	}
	for name := range input.configs {
		if !modernYarn || name != ".yarnrc.yml" {
			return "", fmt.Errorf("cannot reproduce installation settings in %s", name)
		}
	}
	if manager == "bun" {
		return bunReference(input, scratch, root)
	}
	if modernYarn {
		return yarnModernReference(input, scratch, root)
	}
	return yarnClassicReference(input, scratch, root)
}
