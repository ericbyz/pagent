// Package modelcfg manages the chat model configuration and renders it as
// pi's models.json so every pi child process picks the models up.
package modelcfg

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Provider is one OpenAI-compatible (or anthropic/google) endpoint. Kept
// deliberately small: baseUrl + apiKey + one model covers DeepSeek, Qwen,
// GLM, Kimi, Ollama, vLLM, new-api and friends.
type Provider struct {
	Name    string `json:"name"` // display name
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
	API     string `json:"api"`   // openai-completions | anthropic-messages | ...
	Model   string `json:"model"` // model id sent to the API
	Context int    `json:"context,omitempty"`
}

// Config holds every configured provider; Active indexes the default.
type Config struct {
	Providers []Provider `json:"providers"`
	Active    int        `json:"active"`
}

// Valid reports whether at least one provider is complete.
func (c Config) Valid() bool {
	return c.ActiveProvider().complete()
}

// DefaultModelID renders the active provider as pi's "provider/model" id,
// passed as the --model spawn flag so children never fall back to pi's own
// default (which silently lands on a dead endpoint). Empty when no usable
// provider is configured.
func (c Config) DefaultModelID() string {
	if !c.Valid() {
		return ""
	}
	return fmt.Sprintf("pagent-%d/%s", c.Active, c.ActiveProvider().Model)
}

// ActiveProvider returns the default provider, or an empty one.
func (c Config) ActiveProvider() Provider {
	if c.Active >= 0 && c.Active < len(c.Providers) {
		return c.Providers[c.Active]
	}
	return Provider{}
}

func (p Provider) complete() bool {
	return p.BaseURL != "" && p.Model != "" && (p.API == "" || validAPI(p.API))
}

func validAPI(api string) bool {
	switch api {
	case "openai-completions", "openai-responses", "anthropic-messages", "google-generative-ai":
		return true
	}
	return false
}

// Load reads the config from path. A missing file yields an invalid zero
// config, not an error (first-run state: the UI shows the settings form).
// The legacy single-provider shape ({"base_url":...}) is migrated.
func Load(path string) (Config, error) {
	var c Config
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return c, nil
	case err != nil:
		return c, fmt.Errorf("read %s: %w", path, err)
	}
	// legacy shape?
	var legacy Provider
	if err := json.Unmarshal(data, &legacy); err == nil && legacy.BaseURL != "" {
		c.Providers = []Provider{legacy}
		return c, nil
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("parse %s: %w", path, err)
	}
	if c.Active < 0 || c.Active >= len(c.Providers) {
		c.Active = 0
	}
	return c, nil
}

// Save writes the config atomically with 0600 (it holds API keys).
func Save(path string, c Config) error {
	if c.Active < 0 || c.Active >= len(c.Providers) {
		c.Active = 0
	}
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

// providerID is the stable custom provider key in pi's models.json.
const providerPrefix = "pagent"

// PiModelsJSON renders the config as pi's models.json
// (docs/models-configuration.md): one custom provider per endpoint.
func PiModelsJSON(c Config) ([]byte, error) {
	if !c.Valid() {
		return nil, errors.New("model config incomplete")
	}
	providers := map[string]any{}
	for i, p := range c.Providers {
		if !p.complete() {
			continue
		}
		context := p.Context
		if context == 0 {
			context = 128000
		}
		providers[fmt.Sprintf("%s-%d", providerPrefix, i)] = map[string]any{
			"name":    p.Name,
			"baseUrl": p.BaseURL,
			"apiKey":  p.APIKey,
			"api":     apiOr(p.API),
			"models": []map[string]any{{
				"id":            p.Model,
				"name":          displayName(p, i),
				"contextWindow": context,
				"maxTokens":     16384,
				"cost": map[string]any{
					"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0,
				},
			}},
		}
	}
	doc := map[string]any{"providers": providers}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func displayName(p Provider, i int) string {
	if p.Name != "" {
		return p.Name
	}
	return fmt.Sprintf("%s-%d", providerPrefix, i)
}

func apiOr(api string) string {
	if api == "" {
		return "openai-completions"
	}
	return api
}

// WritePiModels renders the config and writes it to dir/models.json,
// creating dir if needed. Returns whether anything was written.
func WritePiModels(dir string, c Config) (bool, error) {
	if !c.Valid() {
		// remove a stale models.json so pi does not offer dead models
		_ = os.Remove(filepath.Join(dir, "models.json"))
		return false, nil
	}
	data, err := PiModelsJSON(c)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(dir, "models.json"), data, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// sameEndpoint reports whether two providers point at the same configured
// endpoint (used to preserve stored API keys when the form omits them).
// SameEndpoint reports whether two providers point at the same configured
// endpoint (used to preserve stored API keys when the form omits them).
func (p Provider) SameEndpoint(other Provider) bool {
	return p.BaseURL == other.BaseURL && p.Model == other.Model
}
