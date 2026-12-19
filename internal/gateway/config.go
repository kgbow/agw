package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Profile represents one saved custom gateway (e.g. New API / One API / LiteLLM).
type Profile struct {
	BaseURL    string `json:"base_url"`
	APIKey     string `json:"api_key"`
	ProviderID string `json:"provider_id,omitempty"`
}

// Config is stored at ~/.config/agw/config.json (mode 0600).
type Config struct {
	Default  string             `json:"default,omitempty"`
	Gateways map[string]Profile `json:"gateways,omitempty"`
}

var slugBadRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// SanitizeProviderID returns a safe identifier for TOML table names and JSON provider keys.
func SanitizeProviderID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if nonASCII.MatchString(s) {
		return fmt.Sprintf("gw-%x", sha256.Sum256([]byte(s)))[:15]
	}
	s = slugBadRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if s == "" {
		return "agw"
	}
	return s
}

// ProfileName keeps human-readable non-ASCII names separate from protocol identifiers.
func ProfileName(name string) string {
	name = strings.TrimSpace(name)
	if nonASCII.MatchString(name) {
		return name
	}
	return SanitizeProviderID(name)
}

var nonASCII = regexp.MustCompile("[^[:ascii:]]")

func ValidateURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid gateway URL (expected http(s)://host[/path], without credentials, query or fragment)")
	}
	return nil
}

// ConfigDir returns ~/.config/agw (or $XDG_CONFIG_HOME/agw).
func ConfigDir(home string) string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "agw")
	}
	return filepath.Join(home, ".config", "agw")
}

// ConfigPath returns the path to agw's own config file.
func ConfigPath(home string) string {
	return filepath.Join(ConfigDir(home), "config.json")
}

// BackupDir returns the directory where agw stores pre-edit config backups.
func BackupDir(home string) string {
	return filepath.Join(ConfigDir(home), "backups")
}

// LoadConfig loads agw's saved gateway profiles. Missing file returns an empty Config.
func LoadConfig(home string) (*Config, error) {
	p := ConfigPath(home)
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return &Config{Gateways: map[string]Profile{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if cfg.Gateways == nil {
		cfg.Gateways = map[string]Profile{}
	}
	return &cfg, nil
}

// SaveConfig writes agw's config atomically with mode 0600.
func SaveConfig(home string, cfg *Config) error {
	if cfg.Gateways == nil {
		cfg.Gateways = map[string]Profile{}
	}
	p := ConfigPath(home)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(p), ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, p)
}

// Upsert saves or updates a named gateway profile and optionally sets it as default.
func (c *Config) Upsert(name string, p Profile, setDefault bool) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(p.APIKey) == "" {
		return errors.New("gateway name and key are required")
	}
	if err := ValidateURL(p.BaseURL); err != nil {
		return err
	}
	if c.Gateways == nil {
		c.Gateways = map[string]Profile{}
	}
	name = ProfileName(name)
	p.BaseURL = NormalizeBaseURL(p.BaseURL)
	p.APIKey = strings.TrimSpace(p.APIKey)
	if p.ProviderID == "" {
		p.ProviderID = SanitizeProviderID(name)
	} else {
		p.ProviderID = SanitizeProviderID(p.ProviderID)
	}
	for n, other := range c.Gateways {
		if n != name && p.ProviderID == other.ProviderID {
			return fmt.Errorf("provider ID %q already belongs to %q, choose another --provider", p.ProviderID, n)
		}
	}
	c.Gateways[name] = p
	if setDefault || c.Default == "" {
		c.Default = name
	}
	return nil
}

// Names returns sorted gateway profile names.
func (c *Config) Names() []string {
	names := make([]string, 0, len(c.Gateways))
	for k := range c.Gateways {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// Delete removes a saved gateway profile by name and updates Default if needed.
func (c *Config) Delete(name string) (Profile, string, bool) {
	if len(c.Gateways) == 0 {
		return Profile{}, "", false
	}
	key := strings.TrimSpace(name)
	prof, ok := c.Gateways[key]
	if !ok {
		key = ProfileName(name)
		prof, ok = c.Gateways[key]
	}
	if !ok {
		return Profile{}, "", false
	}
	delete(c.Gateways, key)
	if c.Default == key {
		remaining := c.Names()
		if len(remaining) > 0 {
			c.Default = remaining[0]
		} else {
			c.Default = ""
		}
	}
	return prof, key, true
}

// Resolve picks the effective gateway profile from explicit overrides, env vars, or saved config.
func (c *Config) Resolve(profileName, urlOverride, keyOverride, providerOverride string) (Profile, string, error) {
	var p Profile
	chosenName := profileName
	if profileName != "" {
		chosenName = ProfileName(profileName)
	}

	if chosenName != "" {
		found, ok := c.Gateways[chosenName]
		if !ok {
			return Profile{}, "", fmt.Errorf("gateway profile %q not found", chosenName)
		}
		p = found
	} else if c.Default != "" {
		if found, ok := c.Gateways[c.Default]; ok {
			p = found
			chosenName = c.Default
		}
	} else if len(c.Gateways) == 1 {
		for k, v := range c.Gateways {
			p = v
			chosenName = k
		}
	}

	if envURL := strings.TrimSpace(os.Getenv("AGW_BASE_URL")); envURL != "" && urlOverride == "" && p.BaseURL == "" {
		p.BaseURL = envURL
	}
	if envKey := strings.TrimSpace(os.Getenv("AGW_API_KEY")); envKey != "" && keyOverride == "" && p.APIKey == "" {
		p.APIKey = envKey
	}
	if envProv := strings.TrimSpace(os.Getenv("AGW_PROVIDER_ID")); envProv != "" && providerOverride == "" && p.ProviderID == "" {
		p.ProviderID = envProv
	}

	if urlOverride != "" {
		if p.BaseURL != "" && NormalizeBaseURL(urlOverride) != NormalizeBaseURL(p.BaseURL) && keyOverride == "" {
			return Profile{}, "", errors.New("gateway address changed: supply its own --key or select a saved --gateway")
		}
		p.BaseURL = urlOverride
	}
	if keyOverride != "" {
		p.APIKey = keyOverride
	}
	if providerOverride != "" {
		p.ProviderID = providerOverride
	}

	p.BaseURL = NormalizeBaseURL(p.BaseURL)
	p.APIKey = strings.TrimSpace(p.APIKey)
	if p.ProviderID == "" {
		if chosenName != "" {
			p.ProviderID = SanitizeProviderID(chosenName)
		} else {
			p.ProviderID = "newapi"
		}
	} else {
		p.ProviderID = SanitizeProviderID(p.ProviderID)
	}

	if p.BaseURL == "" {
		return Profile{}, "", errors.New("gateway base URL is required (run `agw login` or pass --url)")
	}
	if p.APIKey == "" {
		return Profile{}, "", errors.New("gateway API key is required (run `agw login` or pass --key)")
	}
	if err := ValidateURL(p.BaseURL); err != nil {
		return Profile{}, "", err
	}
	return p, chosenName, nil
}
