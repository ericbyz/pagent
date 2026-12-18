// Package model implements the Model Registry (V2 M01): logical models,
// their artifacts, capability bindings and the embedding-space fingerprint.
// See docs/architecture-v2.md §3. API keys and other credentials must never
// be stored in a Manifest or in registry rows (SEC-6).
package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Artifact is one concrete model file (V2 §3.2). SHA256 pins content so a
// tampered or half-downloaded file can never be treated as installed.
type Artifact struct {
	Format       string `json:"format"`                 // "onnx"
	Quantization string `json:"quantization,omitempty"` // "fp32" | "int8" | "fp16"
	SHA256       string `json:"sha256"`                 // lowercase hex of the file
	TokenizerSHA string `json:"tokenizer_sha256,omitempty"`
	SizeBytes    int64  `json:"size_bytes,omitempty"`
	InstallPath  string `json:"install_path,omitempty"`
}

// Manifest describes one logical model: identity, capabilities, artifacts
// and inference-relevant shape. It is the registry's source of truth and is
// stored as JSON in ai_models.manifest_json.
type Manifest struct {
	ModelID      string   `json:"model_id"`
	DisplayName  string   `json:"display_name,omitempty"`
	Family       string   `json:"family,omitempty"`
	Revision     string   `json:"revision,omitempty"`
	Provider     string   `json:"provider"` // "onnx" | "openai-compat" | ...
	Backend      string   `json:"backend"`  // "onnxruntime" | "remote" | ...
	Capabilities []string `json:"capabilities"`

	Artifacts []Artifact `json:"artifacts,omitempty"`

	// Embedding shape. Dimensions>0 marks an embedding model; the space
	// fingerprint is derived from these fields plus the artifact hashes.
	Dimensions    int    `json:"dimensions,omitempty"`
	Pooling       string `json:"pooling,omitempty"`       // "cls" | "mean"
	Normalization string `json:"normalization,omitempty"` // "l2" | ""
	MaxTokens     int    `json:"max_tokens,omitempty"`

	// Remote models carry their endpoint identity. The endpoint URL is NOT
	// part of the space fingerprint (V2 §4.1): switching providers that
	// serve the same verified model must not invalidate vectors.
	BaseURL string `json:"base_url,omitempty"`
	// Verified marks a remote model whose server-side version could be
	// confirmed. Unverified remote models never share a space with anything.
	Verified bool `json:"verified,omitempty"`

	Resource struct {
		EstimatedMemoryMB int `json:"estimated_memory_mb,omitempty"`
	} `json:"resource,omitempty"`
}

var (
	idRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@:-]{0,127}$`)
	sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

var knownBackends = map[string]bool{
	"onnxruntime": true, "remote": true, "sherpa-onnx": true, "rapidocr": true,
}

// Validate enforces the registry's invariants (V2 §3.2 必须实现).
func (m *Manifest) Validate() error {
	if !idRe.MatchString(m.ModelID) {
		return fmt.Errorf("model: invalid model_id %q", m.ModelID)
	}
	if m.Provider == "" || m.Backend == "" {
		return errors.New("model: provider and backend are required")
	}
	if !knownBackends[m.Backend] {
		return fmt.Errorf("model: unknown backend %q", m.Backend)
	}
	if len(m.Capabilities) == 0 {
		return errors.New("model: at least one capability is required")
	}
	seen := map[string]bool{}
	for _, c := range m.Capabilities {
		if !idRe.MatchString(c) {
			return fmt.Errorf("model: invalid capability %q", c)
		}
		if seen[c] {
			return fmt.Errorf("model: duplicate capability %q", c)
		}
		seen[c] = true
	}
	for i, a := range m.Artifacts {
		if !sha256Re.MatchString(strings.ToLower(a.SHA256)) {
			return fmt.Errorf("model: artifact %d has no valid sha256", i)
		}
	}
	if m.Dimensions < 0 || m.Dimensions > 100000 {
		return errors.New("model: invalid dimensions")
	}
	return nil
}

// Parse decodes and validates a Manifest from JSON bytes.
func Parse(data []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("model: parse manifest: %w", err)
	}
	if err := (&m).Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}
