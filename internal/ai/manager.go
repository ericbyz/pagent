package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/model"
)

// Manager is the unified inference entry point (V2 §3.4). It owns the
// registry, the provider table and the in-memory lifecycle states. Runtime
// facts (loaded/ready) are memory-only: after a restart they are re-derived
// from probes, never trusted from the database (V2 §8.2).
type Manager struct {
	reg *model.Registry

	mu        sync.RWMutex
	providers map[string]EmbeddingProvider
	// installed probes a model's on-device presence (nil = unknown).
	installed func(ctx context.Context, modelID string) (bool, error)
}

// NewManager wires a manager on top of an open registry.
func NewManager(reg *model.Registry) *Manager {
	return &Manager{reg: reg, providers: map[string]EmbeddingProvider{}}
}

// SetInstalledProbe installs the device-presence probe (e.g. the :18261
// catalog). Optional; status reporting degrades gracefully without it.
func (m *Manager) SetInstalledProbe(fn func(ctx context.Context, modelID string) (bool, error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.installed = fn
}

// RegisterEmbedder attaches an embedding provider for a model. Re-register
// on endpoint/config change; the call is idempotent per model.
func (m *Manager) RegisterEmbedder(modelID string, p EmbeddingProvider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providers[modelID] = p
}

// Embed runs capability-based embedding (V2 §3.4). modelIDOverride selects
// a specific model (else the capability's default binding). The request
// never touches an endpoint directly.
func (m *Manager) Embed(ctx context.Context, capability string, texts []string, modelIDOverride string) ([][]float32, error) {
	id := modelIDOverride
	if id == "" {
		var err error
		id, err = m.reg.DefaultModel(capability)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrNoBinding, err)
		}
	}
	m.mu.RLock()
	p := m.providers[id]
	m.mu.RUnlock()
	if p == nil {
		return nil, fmt.Errorf("%w: %s", ErrNoProvider, id)
	}
	return p.Embed(ctx, texts)
}

// Capabilities lists the bound capabilities with their default model and
// space fingerprint (registry pass-through).
func (m *Manager) Capabilities(ctx context.Context) ([]model.Capability, error) {
	return m.reg.Capabilities()
}

// Model returns one registry entry (registry pass-through).
func (m *Manager) Model(id string) (*model.Entry, error) {
	return m.reg.Model(id)
}

// SetBinding makes modelID the default for a capability (registry
// pass-through; the previous default is demoted atomically).
func (m *Manager) SetBinding(capability, modelID string) error {
	return m.reg.SetBinding(capability, modelID, true)
}

// ModelStatus is the API view of one model (identity + runtime facts).
type ModelStatus struct {
	ModelID      string   `json:"model_id"`
	DisplayName  string   `json:"display_name"`
	Family       string   `json:"family,omitempty"`
	Provider     string   `json:"provider"`
	Backend      string   `json:"backend"`
	Revision     string   `json:"revision,omitempty"`
	Capabilities []string `json:"capabilities"`
	Dimensions   int      `json:"dimensions,omitempty"`
	Enabled      bool     `json:"enabled"`
	Installed    *bool    `json:"installed"` // nil = unknown (no probe)
	Fingerprint  string   `json:"fingerprint"`
	SpaceStatus  string   `json:"space_status"`
	DefaultFor   []string `json:"default_for"`
}

// Status lists every registered model with its runtime view. Errors from
// the installed probe degrade to nil (unknown), never fail the listing.
func (m *Manager) Status(ctx context.Context) ([]ModelStatus, error) {
	entries, err := m.reg.ListModels()
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	probe := m.installed
	m.mu.RUnlock()
	out := make([]ModelStatus, 0, len(entries))
	for _, e := range entries {
		s := ModelStatus{
			ModelID:      e.Manifest.ModelID,
			DisplayName:  e.Manifest.DisplayName,
			Family:       e.Manifest.Family,
			Provider:     e.Manifest.Provider,
			Backend:      e.Manifest.Backend,
			Revision:     e.Manifest.Revision,
			Capabilities: e.Manifest.Capabilities,
			Dimensions:   e.Manifest.Dimensions,
			Enabled:      e.Enabled,
			Fingerprint:  model.FingerprintFromManifest(e.Manifest),
			SpaceStatus:  e.SpaceStatus(),
			DefaultFor:   e.DefaultFor,
		}
		if probe != nil {
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			installed, err := probe(pctx, s.ModelID)
			cancel()
			if err == nil {
				s.Installed = &installed
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// SyncEmbeddingConfig imports the current embedding settings into the
// registry and registers the matching provider (V2 Phase 1 acceptance:
// "旧配置可以安全导入新注册表"). Idempotent: boot can call it every time.
//
// Local pinned models keep their catalog id; remote models live in a
// "remote:" namespace so the same served name can never collide with a
// local ONNX model.
func (m *Manager) SyncEmbeddingConfig(ctx context.Context, cfg embedcfg.Config) error {
	if !cfg.Valid() {
		return nil
	}
	for _, pin := range PinnedLocalEmbedders() {
		if err := m.reg.PutModel(pin, true); err != nil {
			return err
		}
	}
	var id string
	switch {
	case PinnedLocalModel(cfg.Model):
		id = cfg.Model
	default:
		id = "remote:" + cfg.Model
		// a remote model's served identity is the model name; the endpoint
		// is connection detail, not space identity (V2 §4.1)
		if err := m.reg.PutModel(&model.Manifest{
			ModelID: id, DisplayName: cfg.Model, Provider: "openai-compat",
			Backend: "remote", Capabilities: []string{"document_embedding"},
			Dimensions: 0, // unknown until probed; fingerprint marked unverified
			BaseURL:    cfg.BaseURL,
		}, true); err != nil {
			return err
		}
	}
	if err := m.reg.SetBinding("document_embedding", id, true); err != nil {
		return err
	}
	m.RegisterEmbedder(id, &OpenAICompatEmbedder{
		BaseURL: cfg.BaseURL, APIKey: cfg.APIKey, Model: cfg.Model,
	})
	// register every pinned model against the configured local endpoint so
	// users can switch spaces without a restart (the endpoint serves them)
	if PinnedLocalModel(cfg.Model) {
		for _, pin := range PinnedLocalEmbedders() {
			if pin.ModelID == id {
				continue
			}
			m.RegisterEmbedder(pin.ModelID, &OpenAICompatEmbedder{
				BaseURL: cfg.BaseURL, APIKey: cfg.APIKey, Model: pin.ModelID,
			})
		}
	}
	return nil
}

// OpenAICompatEmbedder calls an OpenAI-compatible /embeddings endpoint.
// It is a temporary duplicate of search.Embed (kept until Search V2 moves
// the index path onto the manager — docs/architecture-v2-audit.md §7);
// credentials stay in embed.cfg.json and are never logged here (SEC-6).
type OpenAICompatEmbedder struct {
	BaseURL string
	APIKey  string
	Model   string
	Client  *http.Client // optional
}

type embedRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embedResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
	Error any `json:"error"`
}

// Embed posts one batch. The endpoint decides its own batching limits.
func (p *OpenAICompatEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	url := strings.TrimRight(p.BaseURL, "/")
	if !strings.HasSuffix(url, "/embeddings") {
		url += "/embeddings"
	}
	body, err := json.Marshal(embedRequest{Model: p.Model, Input: texts})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ai: embeddings %d: %s", resp.StatusCode,
			strings.TrimSpace(string(data)))
	}
	var out embedResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if len(out.Data) != len(texts) {
		return nil, fmt.Errorf("ai: embeddings: got %d vectors for %d inputs",
			len(out.Data), len(texts))
	}
	vecs := make([][]float32, len(texts))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vecs) {
			return nil, fmt.Errorf("ai: embeddings: index %d out of range", d.Index)
		}
		v := make([]float32, len(d.Embedding))
		for i, f := range d.Embedding {
			v[i] = float32(f)
		}
		vecs[d.Index] = v
	}
	return vecs, nil
}
