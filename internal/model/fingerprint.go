package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// Fingerprint derives the embedding-space identity (V2 §4.1). Two vectors
// may be compared with cosine similarity only when their spaces share the
// same fingerprint: it covers everything that can change vector geometry —
// the model artifacts, tokenizer, revision, preprocessing, pooling,
// normalization and output dimensions. Device (CPU/GPU) and endpoint URL
// are deliberately excluded.
//
// Unknown inputs are hashed as empty strings but callers must treat a
// fingerprint computed from unknown artifact hashes as unverified (see
// Status values in registry.go).
func Fingerprint(artifactSHA, tokenizerSHA, revision, preprocessing, pooling, normalization string, dimensions int) string {
	h := sha256.New()
	for _, s := range []string{artifactSHA, tokenizerSHA, revision, preprocessing, pooling, normalization, strconv.Itoa(dimensions)} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// FingerprintFromManifest computes the space fingerprint of an embedding
// manifest. A remote model without artifacts yields a fingerprint over its
// verified identity (provider + model id + revision); the Verified flag on
// the manifest still gates whether the space may be trusted.
func FingerprintFromManifest(m *Manifest) string {
	if len(m.Artifacts) > 0 {
		a := m.Artifacts[0]
		return Fingerprint(strings.ToLower(a.SHA256), strings.ToLower(a.TokenizerSHA),
			m.Revision, "", m.Pooling, m.Normalization, m.Dimensions)
	}
	// remote: identity is the model name as served, not the endpoint
	h := sha256.New()
	for _, s := range []string{"remote", m.Provider, m.ModelID, m.Revision,
		m.Pooling, m.Normalization, strconv.Itoa(m.Dimensions)} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// LegacyEndpointHash reproduces the pre-V2 per-file model tag written by
// search storeFor: hex(sha256(trimRight(baseURL,"/") + "\x00" + modelName)).
// It is only used to recognize vectors produced before the registry existed
// (docs/migration-plan.md §1); new code never writes it.
func LegacyEndpointHash(baseURL, modelName string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(baseURL, "/") + "\x00" + modelName))
	return fmt.Sprintf("%x", sum)
}
