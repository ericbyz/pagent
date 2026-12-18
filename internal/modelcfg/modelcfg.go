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
		// Keys ride on the child's environment ($NAME interpolation, see
		// pi docs/models-configuration.md) instead of the file (SEC-6).
		// Keyless endpoints (local Ollama & friends) get a literal
		// placeholder: pi's models.json schema rejects an empty apiKey
		// (minLength 1), which would invalidate the WHOLE file and take
		// every provider down. The placeholder satisfies the schema;
		// auth-less endpoints ignore the header. Keyed providers reference
		// the injected env var as before.
		apiKey := noAuthKey
		if p.APIKey != "" {
			apiKey = "$" + EnvVarName(i)
		}
		providers[fmt.Sprintf("%s-%d", providerPrefix, i)] = map[string]any{
			"name":    p.Name,
			"baseUrl": p.BaseURL,
			"apiKey":  apiKey,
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
	// 0600: the file names the endpoints; keys live in the child env
	// (SEC-6), but the endpoint list itself is worth protecting too.
	path := filepath.Join(dir, "models.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return false, err
	}
	// WriteFile keeps an existing file's mode; enforce 0600 on upgrades too
	if err := os.Chmod(path, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

// EnvVarName is the env var models.json references for provider i's key.
func EnvVarName(i int) string {
	return fmt.Sprintf("PAGENT_MODEL_KEY_%d", i)
}

// EnvVars returns KEY=VALUE strings carrying every stored API key, ready
// to append to a child process environment.
func EnvVars(c Config) []string {
	var out []string
	for i, p := range c.Providers {
		if p.APIKey != "" {
			out = append(out, EnvVarName(i)+"="+p.APIKey)
		}
	}
	return out
}

// SameEndpoint allows correcting a model ID without losing the stored key.
// Never carry a key across a change of URL or API protocol.
func (p Provider) SameEndpoint(other Provider) bool {
	return p.BaseURL == other.BaseURL && p.API == other.API &&
		(p.Model == other.Model || p.Name == other.Name)
}

// noAuthKey is the literal apiKey written for keyless providers: non-empty
// (pi schema requires minLength 1) and ignored by auth-less endpoints.
const noAuthKey = "pagent-noauth"
