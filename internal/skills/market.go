package skills

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Only pinned documentation and licenses are shipped. No remote repository,
// shell, or installer is invoked by a marketplace request.
//
//go:embed market.json market
var marketFS embed.FS

type Listing struct {
	Name       string `json:"name"`
	Title      string `json:"title"`
	Category   string `json:"category"`
	Summary    string `json:"summary"`
	Example    string `json:"example"`
	Repository string `json:"repository"`
	Revision   string `json:"revision"`
	Folder     string `json:"folder"`
	License    string `json:"license"`
}

var ErrSkillExists = errors.New("已存在同名技能，请先在我的技能中确认")

func Market() ([]Listing, error) {
	data, err := marketFS.ReadFile("market.json")
	if err != nil {
		return nil, err
	}
	var items []Listing
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// MarketFiles serves the exact files that the install action will publish.
func MarketFiles(name string) (map[string]string, error) {
	if !validName(name) {
		return nil, fs.ErrNotExist
	}
	items, err := Market()
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item.Name != name {
			continue
		}
		root, err := fs.Sub(marketFS, "market/"+name)
		if err != nil {
			return nil, err
		}
		files := make(map[string]string)
		err = fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if !strings.HasSuffix(path, ".md") && path != "LICENSE.txt" {
				return fmt.Errorf("unexpected skill file %q", path)
			}
			data, err := fs.ReadFile(root, path)
			if err == nil {
				files[path] = string(data)
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		id, desc := parseFrontMatter(files["SKILL.md"], "")
		if id != name || desc == "" || files["LICENSE.txt"] == "" {
			return nil, errors.New("技能包信息不完整")
		}
		return files, nil
	}
	return nil, fs.ErrNotExist
}

func matchesMarket(name string, md []byte) bool {
	if !validName(name) {
		return false
	}
	original, err := marketFS.ReadFile("market/" + name + "/SKILL.md")
	return err == nil && bytes.Equal(md, original)
}

func InstallMarket(name, builtinDir, installedDir string) (Info, error) {
	files, err := MarketFiles(name)
	if err != nil {
		return Info{}, err
	}
	for _, s := range List(builtinDir, installedDir) {
		if s.Name == name {
			return Info{}, ErrSkillExists
		}
	}
	final := filepath.Join(installedDir, name)
	if _, err := os.Lstat(final); err == nil {
		return Info{}, ErrSkillExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Info{}, err
	}
	if err := os.MkdirAll(installedDir, 0755); err != nil {
		return Info{}, err
	}
	tmp, err := os.MkdirTemp(installedDir, ".market-")
	if err != nil {
		return Info{}, err
	}
	defer os.RemoveAll(tmp)
	for path, content := range files {
		target := filepath.Join(tmp, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return Info{}, err
		}
		if err := os.WriteFile(target, []byte(content), 0644); err != nil {
			return Info{}, err
		}
	}
	if err := os.Rename(tmp, final); err != nil {
		return Info{}, err
	}
	_, desc := parseFrontMatter(files["SKILL.md"], "")
	return Info{Name: name, Dir: final, Description: desc, Market: true}, nil
}
