package media

import (
	"os"
	"path/filepath"
)

// modelsDir is the optional fallback directory for media model files,
// set at startup to <data>/media. The deployed worker root
// (/opt/pagent-media) is root-owned and read-only for the service, so
// administrators without shell access stage models in the writable data
// tree instead; the worker (PAGENT_MEDIA_MODELS) and this package resolve
// with the same order: worker root first, data dir second.
var modelsDir string

// SetModelsDir registers the fallback model directory (called by cmd/pagent).
func SetModelsDir(dir string) { modelsDir = dir }

// ModelsDir reports the configured fallback directory ("" when unset).
func ModelsDir() string { return modelsDir }

func modelRoots() []string {
	worker := filepath.Dir(WorkerPath)
	if modelsDir == "" || modelsDir == worker {
		return []string{worker}
	}
	return []string{worker, modelsDir}
}

// Resolve finds a worker-relative model file in the model roots and
// reports whether a non-empty regular file exists.
func Resolve(name string) (string, bool) {
	for _, dir := range modelRoots() {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return p, true
		}
	}
	return "", false
}

// HasModel reports whether the named worker-relative file is deployed.
func HasModel(name string) bool {
	_, ok := Resolve(name)
	return ok
}
