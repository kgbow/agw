package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kgbow/agw/internal/catalog"
)

// Protocol is the wire API dialect used to talk to the gateway.
type Protocol string

const (
	ProtoAuto            Protocol = ""
	ProtoOpenAIChat      Protocol = "openai-completions"
	ProtoOpenAIResponses Protocol = "openai-responses"
	ProtoAnthropic       Protocol = "anthropic-messages"
)

// AllProtocols returns the explicit selectable protocols.
func AllProtocols() []Protocol {
	return []Protocol{ProtoOpenAIChat, ProtoOpenAIResponses, ProtoAnthropic}
}

// Model represents one model returned by GET /v1/models enriched with models.dev metadata.
type Model struct {
	ID              string
	Name            string
	OwnedBy         string
	Protocol        Protocol
	Supported       []Protocol
	ContextWindow   int
	MaxOutput       int
	Reasoning       bool
	Efforts         []string
	InputModalities []string
	Vision          bool
	Cost            *catalog.Price
	MatchedCatalog  bool
}

// NormalizeBaseURL strips trailing slashes and common API path suffixes so
// every adapter can reliably append the exact path its SDK expects.
func NormalizeBaseURL(raw string) string {
	u := strings.TrimSpace(raw)
	u = strings.TrimRight(u, "/")
	for _, suffix := range []string{
		"/v1/chat/completions",
		"/v1/responses",
		"/v1/messages",
		"/v1/models",
		"/v1beta",
		"/v1",
	} {
		if strings.HasSuffix(strings.ToLower(u), suffix) {
			u = u[:len(u)-len(suffix)]
			u = strings.TrimRight(u, "/")
		}
	}
	return u
}

type liveModelRow struct {
	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	OwnedBy                string   `json:"owned_by"`
	SupportedEndpointTypes []string `json:"supported_endpoint_types"`
	SupportedEndpoints     []string `json:"supported_endpoints"`
	NativeEndpoints        []string `json:"native_endpoints"`
	ContextLength          any      `json:"context_length"`
	ContextWindow          any      `json:"context_window"`
	MaxInputTokens         any      `json:"max_input_tokens"`
	MaxOutputTokens        any      `json:"max_output_tokens"`
	MaxOutputLength        any      `json:"max_output_length"`
	MaxTokens              any      `json:"max_tokens"`
	Reasoning              any      `json:"reasoning"`
	InputModalities        []string `json:"input_modalities"`
	Modalities             *struct {
		Input []string `json:"input"`
	} `json:"modalities"`
	Limit *struct {
		Context any `json:"context"`
		Input   any `json:"input"`
		Output  any `json:"output"`
	} `json:"limit"`
}

// FetchModels queries GET <baseURL>/v1/models and enriches each model from the
// live payload first and then from the models.dev catalog index.
func FetchModels(ctx context.Context, baseURL, apiKey string, cat *catalog.Index) ([]Model, error) {
	endpoint := NormalizeBaseURL(baseURL) + "/v1/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: noRedirect}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.ReplaceAll(strings.TrimSpace(string(body)), apiKey, "***")
		if len(msg) > 200 {
			msg = msg[:200] + "..."
		}
		return nil, fmt.Errorf("GET %s returned HTTP %d: %s", endpoint, resp.StatusCode, msg)
	}

	var payload struct {
		Data []liveModelRow `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode %s: %w", endpoint, err)
	}

	seen := make(map[string]bool, len(payload.Data))
	out := make([]Model, 0, len(payload.Data))
	for _, row := range payload.Data {
		id := strings.TrimSpace(row.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, modelFromLiveRow(row, cat))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func modelFromLiveRow(row liveModelRow, cat *catalog.Index) Model {
	endpoints := append([]string(nil), row.SupportedEndpointTypes...)
	endpoints = append(endpoints, row.SupportedEndpoints...)
	endpoints = append(endpoints, row.NativeEndpoints...)

	m := Model{
		ID:        strings.TrimSpace(row.ID),
		Name:      strings.TrimSpace(row.Name),
		OwnedBy:   strings.TrimSpace(row.OwnedBy),
		Protocol:  InferProtocol(row.ID, row.OwnedBy, endpoints),
		Supported: endpointProtocols(endpoints),
	}

	// 1. Live gateway-provided limits (when present and sane).
	var liveInput, liveCtx int
	if row.Limit != nil {
		liveInput = catalog.Window(anyInt(row.Limit.Input))
		liveCtx = catalog.Window(anyInt(row.Limit.Context))
	}
	if liveInput == 0 {
		liveInput = catalog.Window(anyInt(row.MaxInputTokens))
	}
	if liveCtx == 0 {
		liveCtx = catalog.Window(firstPositive(anyInt(row.ContextWindow), anyInt(row.ContextLength)))
	}
	if liveInput > 0 {
		if liveCtx > 0 && liveCtx < liveInput {
			m.ContextWindow = liveCtx
		} else {
			m.ContextWindow = liveInput
		}
	} else {
		m.ContextWindow = liveCtx
	}

	var liveOut int
	if row.Limit != nil {
		liveOut = anyInt(row.Limit.Output)
	}
	if liveOut <= 0 {
		liveOut = firstPositive(anyInt(row.MaxOutputTokens), anyInt(row.MaxOutputLength), anyInt(row.MaxTokens))
	}
	if liveOut > 0 {
		m.MaxOutput = liveOut
	}

	if b, ok := row.Reasoning.(bool); ok && b {
		m.Reasoning = true
	}

	var liveMods []string
	if len(row.InputModalities) > 0 {
		liveMods = row.InputModalities
	} else if row.Modalities != nil && len(row.Modalities.Input) > 0 {
		liveMods = row.Modalities.Input
	}
	if len(liveMods) > 0 {
		m.InputModalities = normalizeModalities(liveMods)
		m.Vision = slices.Contains(m.InputModalities, "image")
	}

	// 2. Fill missing authoritative fields from models.dev catalog.
	return EnrichWithCatalog(m, cat)
}

// BuildModel constructs a Model from an ID (e.g. non-interactive CLI flags) and
// enriches it from the models.dev catalog index.
func BuildModel(id, ownedBy string, endpointTypes []string, cat *catalog.Index) Model {
	m := Model{
		ID:       strings.TrimSpace(id),
		OwnedBy:  strings.TrimSpace(ownedBy),
		Protocol: InferProtocol(id, ownedBy, endpointTypes),
	}
	return EnrichWithCatalog(m, cat)
}

// EnrichWithCatalog fills any unset metadata fields from models.dev.
func EnrichWithCatalog(m Model, cat *catalog.Index) Model {
	if cat != nil {
		if spec, ok := cat.Lookup(m.ID); ok {
			m.MatchedCatalog = true
			if m.Name == "" || m.Name == m.ID {
				m.Name = spec.Name
			}
			if m.ContextWindow == 0 && spec.ContextWindow > 0 {
				m.ContextWindow = spec.ContextWindow
			}
			if m.MaxOutput == 0 && spec.MaxOutput > 0 {
				m.MaxOutput = spec.MaxOutput
			}
			m.Reasoning = m.Reasoning || spec.Reasoning
			if len(m.Efforts) == 0 && len(spec.Efforts) > 0 {
				m.Efforts = slices.Clone(spec.Efforts)
			}
			if len(m.InputModalities) == 0 && len(spec.InputModalities) > 0 {
				m.InputModalities = slices.Clone(spec.InputModalities)
				m.Vision = spec.Vision
			}
			if m.Cost == nil && spec.Cost != nil {
				c := *spec.Cost
				m.Cost = &c
			}
		}
	}

	if m.Name == "" {
		m.Name = m.ID
	}
	if m.ContextWindow > 0 && m.MaxOutput > m.ContextWindow {
		m.MaxOutput = m.ContextWindow
	}
	return m
}

func endpointProtocols(types []string) []Protocol {
	var out []Protocol
	for _, t := range types {
		var p Protocol
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "anthropic", "anthropic-messages", "/v1/messages", "/messages", "messages":
			p = ProtoAnthropic
		case "openai-response", "openai-responses", "responses", "/v1/responses", "/responses":
			p = ProtoOpenAIResponses
		case "openai", "openai-completions", "/v1/chat/completions", "/chat/completions", "chat/completions":
			p = ProtoOpenAIChat
		default:
			continue
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// InferProtocol only uses name heuristics within the gateway's advertised protocols.
func InferProtocol(modelID, ownedBy string, endpointTypes []string) Protocol {
	preferred := protocolByName(modelID, ownedBy)
	protocols := endpointProtocols(endpointTypes)
	if len(protocols) == 0 || slices.Contains(protocols, preferred) {
		return preferred
	}
	if slices.Contains(protocols, ProtoOpenAIResponses) {
		return ProtoOpenAIResponses
	}
	return protocols[0]
}

func protocolByName(modelID, ownedBy string) Protocol {
	id := strings.ToLower(modelID)
	bare := id
	if i := strings.LastIndex(bare, "/"); i >= 0 {
		bare = bare[i+1:]
	}

	switch {
	case strings.Contains(bare, "claude"):
		return ProtoAnthropic
	case strings.Contains(bare, "codex"),
		strings.HasPrefix(bare, "gpt-5"),
		strings.HasPrefix(bare, "gpt-6"),
		strings.HasPrefix(bare, "o1"),
		strings.HasPrefix(bare, "o3"),
		strings.HasPrefix(bare, "o4"):
		return ProtoOpenAIResponses
	default:
		if strings.EqualFold(ownedBy, "anthropic") {
			return ProtoAnthropic
		}
		return ProtoOpenAIChat
	}
}

func anyInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		if x > 0 {
			return int(x)
		}
	case json.Number:
		if n, err := x.Int64(); err == nil && n > 0 {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func firstPositive(nums ...int) int {
	for _, n := range nums {
		if n > 0 {
			return n
		}
	}
	return 0
}

func normalizeModalities(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		k := strings.ToLower(strings.TrimSpace(s))
		if i := strings.IndexByte(k, '/'); i > 0 {
			k = k[:i]
		}
		if k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// ProbeEndpoint sends a short test call to verify the gateway actually
// serves the chosen model on the given wire protocol.
func ProbeEndpoint(ctx context.Context, baseURL, apiKey, modelID string, proto Protocol) error {
	base := NormalizeBaseURL(baseURL)
	var endpoint string
	var body any
	headers := map[string]string{
		"Content-Type": "application/json",
	}

	switch proto {
	case ProtoAnthropic:
		endpoint = base + "/v1/messages"
		headers["x-api-key"] = apiKey
		headers["anthropic-version"] = "2023-06-01"
		body = map[string]any{
			"model":      modelID,
			"max_tokens": 1,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		}
	case ProtoOpenAIResponses:
		endpoint = base + "/v1/responses"
		headers["Authorization"] = "Bearer " + apiKey
		body = map[string]any{
			"model":             modelID,
			"max_output_tokens": 16,
			"input":             "hi",
		}
	default:
		endpoint = base + "/v1/chat/completions"
		headers["Authorization"] = "Bearer " + apiKey
		body = map[string]any{
			"model":      modelID,
			"max_tokens": 1,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		}
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	client := &http.Client{Timeout: 25 * time.Second, CheckRedirect: noRedirect}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.ReplaceAll(strings.TrimSpace(string(respBody)), apiKey, "***")
		if len(msg) > 240 {
			msg = msg[:240] + "..."
		}
		return fmt.Errorf("POST %s returned HTTP %d: %s", endpoint, resp.StatusCode, msg)
	}
	var result struct {
		ID      string            `json:"id"`
		Error   any               `json:"error"`
		Status  string            `json:"status"`
		Choices []json.RawMessage `json:"choices"`
		Content []json.RawMessage `json:"content"`
		Output  []json.RawMessage `json:"output"`
	}
	if json.Unmarshal(respBody, &result) != nil || result.Error != nil || result.Status == "failed" || (result.ID == "" && len(result.Choices)+len(result.Content)+len(result.Output) == 0) {
		return fmt.Errorf("POST %s: invalid model response (check API URL, credentials and protocol)", endpoint)
	}
	return nil
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
