package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/kgbow/agw/internal/catalog"
	"github.com/kgbow/agw/internal/configedit"
)

// Cache entries belong to a single endpoint and credential. Never store the key.
func cachePath(home string, p Profile) string {
	sum := sha256.Sum256([]byte(p.BaseURL + "\x00" + p.APIKey))
	return filepath.Join(filepath.Dir(catalog.CachePath(home)), "gateways", fmt.Sprintf("%x.json", sum))
}

func Models(ctx context.Context, home string, p Profile, refresh, offline bool) ([]Model, error) {
	path := cachePath(home, p)
	if !refresh || offline {
		if st, err := os.Stat(path); err == nil && (offline || time.Since(st.ModTime()) < 10*time.Minute) {
			var models []Model
			if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &models) == nil && len(models) > 0 {
				return models, nil
			}
		}
	}
	if offline {
		return nil, fmt.Errorf("no cached models for %s", p.BaseURL)
	}
	if err := ValidateURL(p.BaseURL); err != nil {
		return nil, err
	}
	list, err := FetchModels(ctx, p.BaseURL, p.APIKey, catalog.Default(home))
	if err != nil {
		return nil, err
	}
	if b, err := json.Marshal(list); err == nil {
		_ = configedit.WriteAtomic(path, b, 0600)
	}
	return list, nil
}

func Lookup(list []Model, id string) (Model, bool) {
	for _, m := range list {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}
