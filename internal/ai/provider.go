// Package ai implements the AI Manager (V2 M02): a single capability-based
// entry point for model inference. Business code never addresses a model or
// endpoint directly; the manager resolves capability → bound model →
// provider. The local :18261 service and the media worker remain separate
// processes and are wrapped as providers — see docs/architecture-v2.md §2.
package ai

import (
	"context"
	"errors"
)

// ErrNoBinding means no default model is bound to a capability.
var ErrNoBinding = errors.New("ai: capability has no default model")

// ErrNoProvider means the bound model has no registered inference provider.
var ErrNoProvider = errors.New("ai: model has no inference provider")

// EmbeddingProvider produces text embeddings. One request, one model space.
type EmbeddingProvider interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// ModelRuntime is the lifecycle contract for loadable models (V2 §3.3).
// Local ONNX models are loaded/unloaded inside the :18261 service, so the
// runtime for them is a thin status view; future backends (GPU worker)
// implement real load/unload.
type ModelRuntime interface {
	Load(ctx context.Context, modelID string) error
	Unload(ctx context.Context, modelID string) error
	Health(ctx context.Context, modelID string) error
}
