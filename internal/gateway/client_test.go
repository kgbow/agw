package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kgbow/agw/internal/catalog"
)

func TestNormalizeBaseURL(t *testing.T) {
	cases := map[string]string{
		"https://api.example.com":                     "https://api.example.com",
		"https://api.example.com/":                    "https://api.example.com",
		"https://api.example.com/v1":                  "https://api.example.com",
		"https://api.example.com/v1/":                 "https://api.example.com",
		"https://api.example.com/v1/chat/completions": "https://api.example.com",
		"https://api.example.com/v1/messages":         "https://api.example.com",
		"https://api.example.com/v1/responses":        "https://api.example.com",
		"http://10.0.0.5:3000/v1/models/":             "http://10.0.0.5:3000",
	}
	for in, want := range cases {
		if got := NormalizeBaseURL(in); got != want {
			t.Errorf("NormalizeBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInferProtocol(t *testing.T) {
	tests := []struct {
		id    string
		owned string
		types []string
		want  Protocol
	}{
		{"claude-sonnet-4-5", "anthropic", nil, ProtoAnthropic},
		{"anthropic/claude-opus-4-6", "", nil, ProtoAnthropic},
		{"gpt-5.3-codex", "openai", nil, ProtoOpenAIResponses},
		{"o3-mini", "openai", nil, ProtoOpenAIResponses},
		{"deepseek-chat", "deepseek", nil, ProtoOpenAIChat},
		{"custom-model", "", []string{"openai-response"}, ProtoOpenAIResponses},
		{"custom-claude", "", []string{"anthropic"}, ProtoAnthropic},
	}
	for _, tc := range tests {
		if got := InferProtocol(tc.id, tc.owned, tc.types); got != tc.want {
			t.Errorf("InferProtocol(%q) = %q, want %q", tc.id, got, tc.want)
		}
	}
}

func TestFetchModelsAndProbe(t *testing.T) {
	var seenPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer sk-test" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "gpt-5.3-codex", "owned_by": "openai"},
					{"id": "claude-sonnet-4-5", "owned_by": "anthropic"},
					{"id": "deepseek-chat", "owned_by": "deepseek", "context_length": 65536, "max_output_tokens": 8192},
					{"id": "claude-sonnet-4-5", "owned_by": "anthropic"}, // duplicate
				},
			})
		case "/v1/messages":
			if r.Header.Get("x-api-key") != "sk-test" {
				http.Error(w, "bad key", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"msg_1"}`))
		case "/v1/responses":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"resp_1"}`))
		case "/v1/chat/completions":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"chat_1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cat := catalog.Default("")
	models, err := FetchModels(context.Background(), srv.URL+"/v1", "sk-test", cat)
	if err != nil {
		t.Fatalf("FetchModels failed: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("got %d models, want 3", len(models))
	}
	if models[0].ID != "claude-sonnet-4-5" || models[0].Protocol != ProtoAnthropic {
		t.Errorf("unexpected first model: %+v", models[0])
	}
	if models[0].ContextWindow == 0 || models[0].MaxOutput == 0 || !models[0].MatchedCatalog {
		t.Errorf("expected claude-sonnet-4-5 enriched from catalog: %+v", models[0])
	}
	// deepseek-chat had explicit gateway context_length/max_output_tokens -> gateway live values win.
	if models[1].ID != "deepseek-chat" || models[1].ContextWindow != 65536 || models[1].MaxOutput != 8192 {
		t.Errorf("expected gateway live limits to take precedence: %+v", models[1])
	}

	for _, p := range AllProtocols() {
		if err := ProbeEndpoint(context.Background(), srv.URL, "sk-test", "test-model", p); err != nil {
			t.Errorf("ProbeEndpoint(%s) failed: %v", p, err)
		}
	}
}

func TestConfigRoundTrip(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	home := t.TempDir()

	cfg, err := LoadConfig(home)
	if err != nil {
		t.Fatalf("LoadConfig empty: %v", err)
	}
	cfg.Upsert("My NewAPI", Profile{BaseURL: "https://api.example.com/v1/", APIKey: "sk-123"}, true)
	if err := SaveConfig(home, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	reloaded, err := LoadConfig(home)
	if err != nil {
		t.Fatalf("LoadConfig reload: %v", err)
	}
	prof, name, err := reloaded.Resolve("", "", "", "")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if name != "my-newapi" || prof.BaseURL != "https://api.example.com" || prof.ProviderID != "my-newapi" {
		t.Fatalf("unexpected resolved profile: name=%q prof=%+v", name, prof)
	}
}
