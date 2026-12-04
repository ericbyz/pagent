// Package embedcfg manages the embedding-model configuration used by the
// semantic file index (Settings → 搜索).
package embedcfg

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// Config points at one OpenAI-compatible embeddings endpoint
// (POST {base_url}/embeddings). Kept separate from the chat providers:
// chat models usually cannot embed (DeepSeek has no embeddings API), and
// embedding needs a cheap, high-dimension model instead.
type Config struct {
	BaseURL string `json:"base_url"` // e.g. https://api.siliconflow.cn/v1
	APIKey  string `json:"api_key"`
	Model   string `json:"model"` // e.g. BAAI/bge-m3
}

// Valid reports whether the config can serve embeddings.
func (c Config) Valid() bool { return c.BaseURL != "" && c.Model != "" }

// Load reads the config from path. A missing file yields a zero config
// (first-run state), not an error.
func Load(path string) (Config, error) {
	var c Config
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("parse %s: %w", path, err)
	}
	return c, nil
}

// Save writes the config atomically with 0600 (it holds an API key).
func Save(path string, c Config) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
