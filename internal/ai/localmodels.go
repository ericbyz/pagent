package ai

import "github.com/ericbyz/pagent/internal/model"

// PinnedLocalEmbedders declares the local ONNX embedding models the host
// knows about. The hashes mirror /opt/pagent-embed/embed_catalog.py, which
// stays the operational source of truth: the Python service performs the
// download and byte-exact sha256 verification, this table only declares
// identity so the registry can fingerprint spaces without asking Python.
// When embed_catalog.py gains a model, extend this table in the same
// commit (documented in docs/architecture-v2.md §3).

const tokenizerSHAZh = "48cea5d44424912a6fd1ea647bf4fe50b55ab8b1e5879c3275f80e339e8fae26"
const tokenizerSHAEn = "d241a60d5e8f04cc1b2b3e9ef7a4921b27bf526d9f6050ab90f9267a1f9e5c66"
const tokenizerSHAMulti = "b60b6b43406a48bf3638526314f3d232d97058bc93472ff2de930d43686fa441"

const (
	modelBGEZh    = "bge-small-zh-v1.5"
	modelBGEEn    = "bge-small-en-v1.5"
	modelBGeMulti = "paraphrase-multilingual-MiniLM-L12-v2"
)

// PinnedLocalEmbedders returns manifests for every known local embedding
// model, newest pins first.
func PinnedLocalEmbedders() []*model.Manifest {
	pin := func(id string, modelSHA, tokenizerSHA string, size int64, dims int, pooling string) *model.Manifest {
		return &model.Manifest{
			ModelID:      id,
			DisplayName:  id,
			Family:       "sentence-transformers",
			Provider:     "onnx",
			Backend:      "onnxruntime",
			Capabilities: []string{"document_embedding"},
			Artifacts: []model.Artifact{{
				Format: "onnx", Quantization: "int8",
				SHA256: modelSHA, TokenizerSHA: tokenizerSHA, SizeBytes: size,
			}},
			Dimensions: dims, Pooling: pooling, Normalization: "l2", MaxTokens: 512,
		}
	}
	return []*model.Manifest{
		pin(modelBGEZh,
			"15b717c382bcb518ba457b93ea6850ede7f4f1cd8937454aa06972366cd19bcc",
			tokenizerSHAZh, 24010842, 512, "cls"),
		pin(modelBGEEn,
			"6c9c6101a956d62dfb5e7190c538226c0c5bb9cb27b651234b6df063ee7dbfe4",
			tokenizerSHAEn, 34014426, 384, "cls"),
		pin(modelBGeMulti,
			"66fc00f5f29afcaff34092e1bdd20008ca3918265a82fb9695a551e510cc4ebc",
			tokenizerSHAMulti, 118308126, 384, "mean"),
	}
}

// PinnedLocalModel reports whether id is one of the pinned local models.
func PinnedLocalModel(id string) bool {
	for _, m := range PinnedLocalEmbedders() {
		if m.ModelID == id {
			return true
		}
	}
	return false
}
