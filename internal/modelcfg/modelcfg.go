// Package modelcfg manages the chat model configuration and renders it as
// pi's models.json so every pi child process picks the model up.
package modelcfg

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Config is a single OpenAI-compatible endpoint. Kept deliberately small:
// baseUrl + apiKey + one model covers DeepSeek, Qwen, GLM, Kimi, Ollama,
// vLLM, new-api and friends. Anthropic-native endpoints work through the
// same shape by setting API to anthropic-messages.
type Config struct {
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
	API     string `json:"api"`     // openai-completions | anthropic-messages | ...
	Model   string `json:"model"`   // model id sent to the API
	Context int    `json:"context"` // context window tokens, 0 = pi default
}

// Valid reports whether the config has everything pi needs for chat.
func (c Config) Valid() bool {
	return c.BaseURL != "" && c.Model != "" && (c.API == "" || validAPI(c.API))
}

func validAPI(api string) bool {
	switch api {
	case "openai-completions", "openai-responses", "anthropic-messages", "google-generative-ai":
		return true
	}
	return false
}

// Load reads the config from path. Missing file yields an invalid zero
// config, not an error (first-run state: the UI shows the settings form).
func Load(path string) (Config, error) {
	var c Config
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return c, nil
	case err != nil:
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

// PiModelsJSON renders the config as the contents of pi's models.json
// (docs/models-configuration.md). providerID is the custom provider key.
func PiModelsJSON(providerID string, c Config) ([]byte, error) {
	if !c.Valid() {
		return nil, errors.New("model config incomplete")
	}
	context := c.Context
	if context == 0 {
		context = 128000
	}
	doc := map[string]any{
		"providers": map[string]any{
			providerID: map[string]any{
				"name":    "pagent",
				"baseUrl": c.BaseURL,
				"apiKey":  c.APIKey,
				"api":     apiOr(c.API),
				"models": []map[string]any{{
					"id":            c.Model,
					"name":          c.Model,
					"contextWindow": context,
					"maxTokens":     16384,
					"cost": map[string]any{
						"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0,
					},
				}},
			},
		},
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func apiOr(api string) string {
	if api == "" {
		return "openai-completions"
	}
	return api
}

// WritePiModels renders the config and writes it to dir/models.json,
// creating dir if needed. Returns whether anything was written.
func WritePiModels(dir, providerID string, c Config) (bool, error) {
	if !c.Valid() {
		// remove a stale models.json so pi does not offer dead models
		_ = os.Remove(filepath.Join(dir, "models.json"))
		return false, nil
	}
	data, err := PiModelsJSON(providerID, c)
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
