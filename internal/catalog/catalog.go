package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// ModelsDevURL is the upstream public catalog endpoint.
var ModelsDevURL = "https://models.dev/api.json"

// LeastWindow is the smallest context window accepted as valid for a chat/coding model.
const LeastWindow = 2048

// Price holds model pricing in USD per 1M tokens.
type Price struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

// Spec holds authoritative metadata for one model from models.dev.
type Spec struct {
	ID               string
	Name             string
	Provider         string
	Family           string
	Type             string // e.g. "", "embedding", "image", "video"
	ContextWindow    int
	MaxOutput        int
	Reasoning        bool
	Efforts          []string
	InputModalities  []string
	OutputModalities []string
	Vision           bool
	Cost             *Price
	ReleaseDate      string
	LastUpdated      string
}

// Index stores indexed models.dev metadata for fast, accurate lookup.
type Index struct {
	Source     string
	byExact    map[string]rankedSpec
	byBare     map[string]rankedSpec
	bySame     map[string]rankedSpec
	byUndated  map[string]rankedSpec
	totalCount int
}

type rankedSpec struct {
	spec Spec
	rank int
}

// First-party lab providers take precedence over resellers/aggregators when the
// same model ID appears under multiple providers in models.dev.
var firstPartyProviders = map[string]int{
	"anthropic":               100,
	"openai":                  100,
	"google":                  100,
	"deepseek":                100,
	"xai":                     100,
	"moonshotai":              100,
	"zhipuai":                 95,
	"zai":                     90,
	"alibaba":                 95,
	"minimax":                 95,
	"mistral":                 95,
	"cohere":                  90,
	"xiaomi":                  90,
	"stepfun":                 90,
	"bytedance":               90,
	"meta":                    85,
	"google-vertex-anthropic": 60,
	"google-vertex":           60,
	"amazon-bedrock":          60,
	"azure":                   55,
	"openrouter":              40,
	"fireworks-ai":            40,
	"togetherai":              40,
	"groq":                    40,
	"cerebras":                40,
}

type mdProvider struct {
	ID     string             `json:"id"`
	Models map[string]mdModel `json:"models"`
}

type mdModel struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	Name             string `json:"name"`
	Family           string `json:"family"`
	Attachment       bool   `json:"attachment"`
	Reasoning        bool   `json:"reasoning"`
	ReasoningOptions []struct {
		Type   string   `json:"type"`
		Values []string `json:"values"`
	} `json:"reasoning_options"`
	ReleaseDate string `json:"release_date"`
	LastUpdated string `json:"last_updated"`
	Modalities  struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Limit struct {
		Context int `json:"context"`
		Input   int `json:"input"`
		Output  int `json:"output"`
	} `json:"limit"`
	Cost *struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cache_read"`
		CacheWrite float64 `json:"cache_write"`
	} `json:"cost"`
	CanonicalModelID string `json:"canonical_model_id"`
}

// Window sanitizes a reported context window, returning 0 if below LeastWindow.
func Window(n int) int {
	if n < LeastWindow {
		return 0
	}
	return n
}

func (m mdModel) window() int {
	in, ctx := Window(m.Limit.Input), Window(m.Limit.Context)
	if in > 0 {
		if ctx > 0 && ctx < in {
			return ctx
		}
		return in
	}
	return ctx
}

// EffortRank orders thinking/reasoning effort levels from weakest to strongest.
var EffortRank = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// EffortLevel normalizes vendor effort aliases to canonical names.
func EffortLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off", "none", "disabled":
		return "none"
	case "minimal", "min":
		return "minimal"
	case "low", "light":
		return "low"
	case "medium", "med", "moderate", "normal":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "extra_high", "extra-high", "very_high":
		return "xhigh"
	case "max", "ultra":
		return "max"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// ByStrength sorts effort levels from weakest to strongest using EffortRank.
func ByStrength(efforts []string) []string {
	rank := func(e string) int {
		if i := slices.Index(EffortRank, EffortLevel(e)); i >= 0 {
			return i
		}
		return len(EffortRank)
	}
	out := slices.Clone(efforts)
	slices.SortStableFunc(out, func(a, b string) int { return rank(a) - rank(b) })
	return out
}

var reasoningOffProviders = map[string]struct{}{
	"deepseek":              {},
	"kimi-code-plan-cn":     {},
	"kimi-code-plan-global": {},
}

func (m mdModel) efforts(providerID string) []string {
	var out []string
	toggle := false
	for _, opt := range m.ReasoningOptions {
		switch strings.ToLower(opt.Type) {
		case "toggle":
			toggle = true
		case "effort":
			if len(opt.Values) > 0 {
				out = slices.Clone(opt.Values)
			}
		}
	}
	if _, ok := reasoningOffProviders[strings.ToLower(providerID)]; ok && toggle && len(out) > 0 && !slices.Contains(out, "none") {
		out = append([]string{"none"}, out...)
	}
	return out
}

func (p mdProvider) levels(m mdModel, providerID string) []string {
	if e := m.efforts(providerID); len(e) > 0 || !m.Reasoning || m.Family == "" {
		return e
	}
	var kinID, kinDate string
	var kin []string
	for id, x := range p.Models {
		if x.Family != m.Family || !x.Reasoning || id == m.ID {
			continue
		}
		if m.ReleaseDate != "" && x.ReleaseDate > m.ReleaseDate {
			continue
		}
		if kin != nil && (x.ReleaseDate < kinDate || (x.ReleaseDate == kinDate && id <= kinID)) {
			continue
		}
		if e := x.efforts(providerID); len(e) > 0 {
			kinID, kinDate, kin = id, x.ReleaseDate, e
		}
	}
	return kin
}

// CachePath returns ~/.cache/agw/models.dev.json (respecting $XDG_CACHE_HOME).
func CachePath(home string) string {
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" {
		return filepath.Join(xdg, "agw", "models.dev.json")
	}
	return filepath.Join(home, ".cache", "agw", "models.dev.json")
}

func openCodeCachePath(home string) string {
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" {
		return filepath.Join(xdg, "opencode", "models.json")
	}
	return filepath.Join(home, ".cache", "opencode", "models.json")
}

// Sync downloads the latest models.dev/api.json into agw's cache atomically.
func Sync(ctx context.Context, home string) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ModelsDevURL, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("fetch %s: %w", ModelsDevURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("fetch %s: HTTP %d", ModelsDevURL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "", 0, err
	}

	idx, err := Parse(body, ModelsDevURL)
	if err != nil {
		return "", 0, err
	}

	dst := CachePath(home)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".models.dev-*.tmp")
	if err != nil {
		return "", 0, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return "", 0, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return "", 0, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return "", 0, err
	}

	resetCache()
	return dst, idx.totalCount, nil
}

var (
	cacheMu    sync.Mutex
	cachedHome string
	cachedIdx  *Index
)

func resetCache() {
	cacheMu.Lock()
	cachedIdx = nil
	cachedHome = ""
	cacheMu.Unlock()
}

// Default loads the freshest available models.dev index for home:
//  1. ~/.cache/agw/models.dev.json (if newer than bundled snapshot)
//  2. ~/.cache/opencode/models.json (if newer than bundled snapshot)
//  3. embedded bundled/api.json.gz snapshot
func Default(home string) *Index {
	cacheMu.Lock()
	if cachedIdx != nil && cachedHome == home {
		idx := cachedIdx
		cacheMu.Unlock()
		return idx
	}
	cacheMu.Unlock()

	idx := loadBest(home)

	cacheMu.Lock()
	cachedHome = home
	cachedIdx = idx
	cacheMu.Unlock()
	return idx
}

func loadBest(home string) *Index {
	type candidate struct {
		path  string
		mtime time.Time
	}
	var cands []candidate
	if home != "" {
		for _, p := range []string{CachePath(home), openCodeCachePath(home)} {
			if st, err := os.Stat(p); err == nil && st.Size() > 1024 && !st.ModTime().Before(bundledAt) {
				cands = append(cands, candidate{path: p, mtime: st.ModTime()})
			}
		}
	}
	slices.SortFunc(cands, func(a, b candidate) int {
		if b.mtime.After(a.mtime) {
			return 1
		}
		if a.mtime.After(b.mtime) {
			return -1
		}
		return 0
	})
	for _, c := range cands {
		if raw, err := os.ReadFile(c.path); err == nil {
			if idx, err := Parse(raw, c.path); err == nil && idx.totalCount > 0 {
				return idx
			}
		}
	}

	if raw, err := unpackBundled(); err == nil {
		if idx, err := Parse(raw, "embedded models.dev snapshot"); err == nil {
			return idx
		}
	}
	return &Index{Source: "empty"}
}

// Parse builds a lookup Index from raw models.dev api.json bytes.
func Parse(raw []byte, source string) (*Index, error) {
	var providers map[string]mdProvider
	if err := json.Unmarshal(raw, &providers); err != nil {
		return nil, fmt.Errorf("parse models.dev catalog: %w", err)
	}
	if len(providers) == 0 {
		return nil, fmt.Errorf("models.dev catalog is empty")
	}

	idx := &Index{
		Source:    source,
		byExact:   make(map[string]rankedSpec, 4096),
		byBare:    make(map[string]rankedSpec, 4096),
		bySame:    make(map[string]rankedSpec, 4096),
		byUndated: make(map[string]rankedSpec, 4096),
	}

	for provID, p := range providers {
		for modelKey, m := range p.Models {
			id := strings.TrimSpace(m.ID)
			if id == "" {
				id = strings.TrimSpace(modelKey)
			}
			if id == "" {
				continue
			}

			spec := buildSpec(provID, id, m, p.levels(m, provID))
			rank := scoreSpec(provID, spec)
			idx.totalCount++

			putRanked(idx.byExact, strings.ToLower(id), spec, rank)
			if bare := bareID(id); bare != "" {
				putRanked(idx.byBare, bare, spec, rank)
			}
			if m.CanonicalModelID != "" {
				putRanked(idx.byExact, strings.ToLower(m.CanonicalModelID), spec, rank)
				if bare := bareID(m.CanonicalModelID); bare != "" {
					putRanked(idx.byBare, bare, spec, rank)
				}
			}

			same := SameModel(id)
			if same != "" {
				putRanked(idx.bySame, same, spec, rank)
				if u, ok := Undated(same); ok {
					putRanked(idx.byUndated, u, spec, rank)
				}
			}
			if m.CanonicalModelID != "" {
				if cs := SameModel(m.CanonicalModelID); cs != "" && cs != same {
					putRanked(idx.bySame, cs, spec, rank)
					if u, ok := Undated(cs); ok {
						putRanked(idx.byUndated, u, spec, rank)
					}
				}
			}
		}
	}

	return idx, nil
}

func buildSpec(provID, id string, m mdModel, efforts []string) Spec {
	ctxWin := m.window()
	maxOut := m.Limit.Output
	if maxOut < 0 {
		maxOut = 0
	}
	if ctxWin > 0 && maxOut > ctxWin {
		maxOut = ctxWin
	}

	inMod := normalizeModalities(m.Modalities.Input)
	outMod := normalizeModalities(m.Modalities.Output)
	vision := slices.Contains(inMod, "image")

	var cost *Price
	if m.Cost != nil && (m.Cost.Input > 0 || m.Cost.Output > 0 || m.Cost.CacheRead > 0 || m.Cost.CacheWrite > 0) {
		cost = &Price{
			Input:      m.Cost.Input,
			Output:     m.Cost.Output,
			CacheRead:  m.Cost.CacheRead,
			CacheWrite: m.Cost.CacheWrite,
		}
	}

	return Spec{
		ID:               id,
		Name:             strings.TrimSpace(m.Name),
		Provider:         provID,
		Family:           strings.TrimSpace(m.Family),
		Type:             strings.TrimSpace(m.Type),
		ContextWindow:    ctxWin,
		MaxOutput:        maxOut,
		Reasoning:        m.Reasoning || len(efforts) > 0,
		Efforts:          efforts,
		InputModalities:  inMod,
		OutputModalities: outMod,
		Vision:           vision,
		Cost:             cost,
		ReleaseDate:      m.ReleaseDate,
		LastUpdated:      m.LastUpdated,
	}
}

func normalizeModalities(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, v := range in {
		k := strings.ToLower(strings.TrimSpace(v))
		if idx := strings.IndexByte(k, '/'); idx > 0 {
			k = k[:idx]
		}
		if k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

func scoreSpec(provID string, s Spec) int {
	score := firstPartyProviders[strings.ToLower(provID)]
	if s.ContextWindow > 0 {
		score += 20
	}
	if s.MaxOutput > 0 {
		score += 10
	}
	if s.Cost != nil {
		score += 5
	}
	if len(s.InputModalities) > 0 {
		score += 3
	}
	if len(s.Efforts) > 0 {
		score += 2
	}
	return score
}

func putRanked(m map[string]rankedSpec, key string, spec Spec, rank int) {
	if key == "" {
		return
	}
	if cur, ok := m[key]; ok {
		if rank < cur.rank {
			return
		}
		if rank == cur.rank && spec.ReleaseDate <= cur.spec.ReleaseDate {
			return
		}
	}
	m[key] = rankedSpec{spec: spec, rank: rank}
}

func bareID(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// Lookup finds the most accurate Spec for a raw model ID from a gateway.
// It evaluates exact, bare, SameModel, and undated matches and prefers
// higher-trust first-party / official cloud / major aggregator entries over
// noisy third-party resellers.
func (idx *Index) Lookup(modelID string) (Spec, bool) {
	if idx == nil || modelID == "" {
		return Spec{}, false
	}
	low := strings.ToLower(strings.TrimSpace(modelID))
	bare := bareID(low)
	same := SameModel(low)

	var best rankedSpec
	found := false
	consider := func(r rankedSpec, ok bool, bonus int) {
		if !ok {
			return
		}
		total := r.rank + bonus
		if !found || total > best.rank || (total == best.rank && r.spec.ReleaseDate > best.spec.ReleaseDate) {
			best = rankedSpec{spec: r.spec, rank: total}
			found = true
		}
	}

	if r, ok := idx.byExact[low]; ok {
		consider(r, true, 15)
	}
	if r, ok := idx.byBare[bare]; ok {
		consider(r, true, 10)
	}
	if r, ok := idx.bySame[same]; ok {
		consider(r, true, 5)
	}
	if u, ok := Undated(same); ok {
		if r, ok := idx.bySame[u]; ok {
			consider(r, true, 2)
		}
		if r, ok := idx.byUndated[u]; ok {
			consider(r, true, 0)
		}
	}
	if found {
		return best.spec, true
	}
	if stripped, ok := StripColonVariant(low); ok {
		return idx.Lookup(stripped)
	}
	return Spec{}, false
}

// Count returns how many total provider model entries were indexed.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.totalCount
}
