package modelcfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCorrectModelKeepsKeyOnlyAtSameEndpoint(t *testing.T) {
	old := Provider{Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", API: "openai-completions", Model: "invalid"}
	next := old
	next.Model = "deepseek-flash"
	if !old.SameEndpoint(next) {
		t.Fatal("correcting the model should preserve the key")
	}
	next.BaseURL = "https://other.example/v1"
	if old.SameEndpoint(next) {
		t.Fatal("must not reuse a key at another URL")
	}
}

func TestLoadMissingReturnsZeroConfig(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Valid() {
		t.Errorf("zero config should not be valid")
	}
}

func TestLegacySingleProviderMigrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.cfg.json")
	legacy := `{"base_url":"http://x/v1","api_key":"k","model":"m"}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.Valid() || len(c.Providers) != 1 || c.Providers[0].Model != "m" {
		t.Fatalf("legacy migration failed: %+v", c)
	}
}

func TestSaveLoadRoundTripMultiProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.cfg.json")
	in := Config{
		Providers: []Provider{
			{Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", APIKey: "sk-x", Model: "deepseek-chat"},
			{Name: "Local", BaseURL: "http://127.0.0.1:8099/v1", APIKey: "stub", Model: "stub-chat", Context: 32000},
		},
		Active: 1,
	}
	if err := Save(path, in); err != nil {
		t.Fatalf("Save: %v", err)
	}
	out, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(out.Providers) != 2 || out.Active != 1 || out.Providers[1].Context != 32000 {
		t.Fatalf("round trip mismatch: %+v", out)
	}
	if !out.Valid() || out.ActiveProvider().Model != "stub-chat" {
		t.Errorf("active provider wrong: %+v", out.ActiveProvider())
	}
}

func TestSaveClampsActive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	in := Config{Providers: []Provider{{BaseURL: "http://x", Model: "m"}}, Active: 5}
	if err := Save(path, in); err != nil {
		t.Fatal(err)
	}
	out, _ := Load(path)
	if out.Active != 0 {
		t.Errorf("Active = %d, want clamped 0", out.Active)
	}
}

func TestWritePiModelsMulti(t *testing.T) {
	dir := t.TempDir()
	ok, err := WritePiModels(dir, Config{})
	if err != nil || ok {
		t.Fatalf("invalid config: ok=%v err=%v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "models.json")); !os.IsNotExist(err) {
		t.Errorf("stale models.json should be removed")
	}

	c := Config{Providers: []Provider{
		{Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", APIKey: "sk-a", Model: "deepseek-chat"},
		{Name: "Local", BaseURL: "http://x/v1", APIKey: "k", API: "anthropic-messages", Model: "q", Context: 32000},
	}}
	if _, err := WritePiModels(dir, c); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "models.json"))
	s := string(data)
	for _, want := range []string{
		`"pagent-0"`, `"pagent-1"`,
		`"baseUrl": "https://api.deepseek.com/v1"`,
		`"api": "anthropic-messages"`,
		`"contextWindow": 32000`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("models.json missing %s\ngot: %s", want, s)
		}
	}
}

// pi 1.7.0 schema rejects an empty apiKey (minLength 1) — which used to
// invalidate the WHOLE models.json and take every provider down (the
// "聊天无法连接" regression). Keyless endpoints must get a non-empty
// placeholder; keyed ones keep the $ENV reference.
func TestWritePiModelsKeylessPlaceholder(t *testing.T) {
	dir := t.TempDir()
	c := Config{Providers: []Provider{
		{Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", APIKey: "sk-a", Model: "deepseek-chat"},
		{Name: "Ollama", BaseURL: "http://127.0.0.1:11434/v1", Model: "qwen3"},
	}}
	if _, err := WritePiModels(dir, c); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "models.json"))
	s := string(data)
	if strings.Contains(s, `"apiKey": ""`) || strings.Contains(s, `"apiKey":""`) {
		t.Fatalf("empty apiKey still written:\n%s", s)
	}
	if !strings.Contains(s, `$PAGENT_MODEL_KEY_0`) {
		t.Fatalf("keyed provider lost its env reference:\n%s", s)
	}
	if !strings.Contains(s, `"apiKey": "pagent-noauth"`) {
		t.Fatalf("keyless provider missing placeholder:\n%s", s)
	}
	// the placeholder must never leak the stored key into the file (SEC-6)
	if strings.Contains(s, "sk-a") {
		t.Fatalf("plaintext key leaked into models.json:\n%s", s)
	}
}
