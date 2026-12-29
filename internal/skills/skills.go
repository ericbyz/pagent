// Package skills manages the agent skill layers: the read-only built-in set
// shipped in the deb and the user-installed set under DataDir. Skills follow
// the Agent Skills spec (SKILL.md with name/description frontmatter).
package skills

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Info describes one discovered skill.
type Info struct {
	Market      bool   `json:"market,omitempty"`
	Name        string `json:"name"`
	Dir         string `json:"dir"` // absolute directory
	Description string `json:"description"`
	Builtin     bool   `json:"builtin"`
}

// List scans both layers, preferring installed entries on name collisions.
func List(builtinDir, installedDir string) []Info {
	merged := map[string]Info{}
	for _, layer := range []struct {
		dir     string
		builtin bool
	}{{installedDir, false}, {builtinDir, true}} {
		for _, s := range scanLayer(layer.dir, layer.builtin) {
			if _, ok := merged[s.Name]; !ok {
				merged[s.Name] = s
			}
		}
	}
	out := make([]Info, 0, len(merged))
	for _, s := range merged {
		out = append(out, s)
	}
	// stable order
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Name < out[j-1].Name; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func scanLayer(dir string, builtin bool) []Info {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Info
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		skillDir := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
		if err != nil {
			continue
		}
		name, desc := parseFrontMatter(string(data), e.Name())
		out = append(out, Info{Name: name, Dir: skillDir, Description: desc, Builtin: builtin, Market: !builtin && matchesMarket(name, data)})
	}
	return out
}

// parseFrontMatter extracts the name/description fields from SKILL.md's
// YAML frontmatter. Missing name falls back to the directory name.
func parseFrontMatter(md, fallback string) (string, string) {
	name, desc := fallback, ""
	if !strings.HasPrefix(md, "---") {
		return name, desc
	}
	end := strings.Index(md[3:], "\n---")
	if end < 0 {
		return name, desc
	}
	// end is relative to md[3:]; slice to 3+end or the last field gets cut
	for _, line := range strings.Split(md[3:3+end], "\n") {
		if v, ok := cutField(line, "name:"); ok {
			name = strings.TrimSpace(v)
		}
		if v, ok := cutField(line, "description:"); ok {
			desc = strings.TrimSpace(v)
		}
	}
	return name, desc
}

func cutField(line, key string) (string, bool) {
	// Nested metadata (for example authors[].name) is not a skill ID.
	if strings.HasPrefix(line, key) {
		value := strings.TrimSpace(strings.TrimPrefix(line, key))
		if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
			value = strings.ReplaceAll(value[1:len(value)-1], "''", "'")
		} else if strings.HasPrefix(value, "\"") {
			var decoded string
			if json.Unmarshal([]byte(value), &decoded) == nil {
				value = decoded
			}
		}
		return value, true
	}
	return "", false
}

// Install unpacks a skill zip into the installed layer. The archive must
// contain a SKILL.md; paths are sanitized against traversal; an existing
// skill of the same name is replaced atomically.
func Install(zipPath, installedDir string) (Info, error) {
	zr, err := os.Open(zipPath)
	if err != nil {
		return Info{}, err
	}
	defer zr.Close()

	if err := os.MkdirAll(installedDir, 0o755); err != nil {
		return Info{}, err
	}
	tmp, err := os.MkdirTemp(installedDir, ".install-")
	if err != nil {
		return Info{}, err
	}
	defer os.RemoveAll(tmp)

	name := ""
	r, err := zip.NewReader(zr, int64(fileSize(zipPath)))
	if err != nil {
		return Info{}, fmt.Errorf("read zip: %w", err)
	}
	for _, f := range r.File {
		target, err := safeJoin(tmp, f.Name)
		if err != nil {
			return Info{}, err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return Info{}, err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return Info{}, err
		}
		rc, err := f.Open()
		if err != nil {
			return Info{}, err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			rc.Close()
			return Info{}, err
		}
		if _, err := io.Copy(out, io.LimitReader(rc, 16<<20)); err != nil {
			out.Close()
			rc.Close()
			return Info{}, err
		}
		out.Close()
		rc.Close()
		if filepath.Base(target) == "SKILL.md" && name == "" {
			data, _ := os.ReadFile(target)
			name, _ = parseFrontMatter(string(data), "")
		}
	}
	if name == "" {
		return Info{}, errors.New("zip has no SKILL.md")
	}
	if !validName(name) {
		return Info{}, fmt.Errorf("invalid skill name %q", name)
	}
	// the SKILL.md must sit at the archive root to be discovered
	if _, err := os.Stat(filepath.Join(tmp, "SKILL.md")); err != nil {
		return Info{}, errors.New("SKILL.md must be at the zip root")
	}

	final := filepath.Join(installedDir, name)
	_ = os.RemoveAll(final + ".old")
	_ = os.Rename(final, final+".old") // replace existing
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Rename(final+".old", final)
		return Info{}, err
	}
	_ = os.RemoveAll(final + ".old")
	os.Chmod(final, 0o755)
	data, _ := os.ReadFile(filepath.Join(final, "SKILL.md"))
	sname, desc := parseFrontMatter(string(data), name)
	return Info{Name: sname, Dir: final, Description: desc, Builtin: false}, nil
}

// Remove deletes an installed (non-builtin) skill by directory name.
func Remove(installedDir, dirName string) error {
	if !validName(dirName) {
		return fmt.Errorf("invalid skill name %q", dirName)
	}
	dir := filepath.Join(installedDir, dirName)
	if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
		return fmt.Errorf("no installed skill %s", dirName)
	}
	return os.RemoveAll(dir)
}

func safeJoin(base, name string) (string, error) {
	clean := path.Clean("/" + name)[1:] // strip any ../ and leading /
	if clean == "" || clean == "." {
		return base, nil
	}
	p := filepath.Join(base, filepath.FromSlash(clean))
	if !strings.HasPrefix(p, filepath.Clean(base)+string(os.PathSeparator)) && p != filepath.Clean(base) {
		return "", fmt.Errorf("zip entry escapes target: %s", name)
	}
	return p, nil
}

func validName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}

// SettingsJSON renders pi settings with both skill directories attached and
// built-in tools disabled (SEC-4 in docs/review-2026-12-17.md: the model
// reaches files only through the fenced pagent tools, so skill instructions
// are read via pagent_fs_read). Existing settings are merged, not replaced.
func SettingsJSON(builtinDir, installedDir string, existing []byte) ([]byte, error) {
	doc := map[string]any{}
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &doc); err != nil {
			return nil, fmt.Errorf("parse existing settings.json: %w", err)
		}
		if doc == nil {
			doc = map[string]any{}
		}
	}
	merged := []string{}
	seen := map[string]bool{}
	if cur, ok := doc["skills"].([]any); ok {
		for _, v := range cur {
			if s, ok := v.(string); ok && s != "" && !seen[s] {
				seen[s] = true
				merged = append(merged, s)
			}
		}
	}
	for _, d := range []string{builtinDir, installedDir} {
		if d != "" && !seen[d] {
			seen[d] = true
			merged = append(merged, d)
		}
	}
	doc["skills"] = merged
	doc["defaultTools"] = []string{}
	return json.MarshalIndent(doc, "", "  ")
}
