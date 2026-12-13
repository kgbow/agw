package catalog

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"time"
)

//go:generate sh -c "curl -fsS https://models.dev/api.json | gzip -9n > bundled/api.json.gz"

//go:embed bundled/api.json.gz
var bundledGz []byte

var bundledAt = time.Date(2026, 12, 13, 7, 6, 0, 0, time.UTC)

func unpackBundled() ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(bundledGz))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}
