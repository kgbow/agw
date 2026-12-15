package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func buildTestTarGz(t *testing.T, binName string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{
		Name: binName,
		Mode: 0o755,
		Size: int64(len(payload)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSelfUpdateFlowAndChecksumVerification(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("tar.gz self-update test targets unix")
	}

	archiveName := fmt.Sprintf("agw_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	newBinary := []byte("#!/bin/sh\necho agw v0.2.0\n")
	archiveBytes := buildTestTarGz(t, "agw", newBinary)
	sum := sha256.Sum256(archiveBytes)
	goodHash := hex.EncodeToString(sum[:])

	serveBadChecksum := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/kgbow/agw/releases/latest":
			http.Redirect(w, r, "/kgbow/agw/releases/tag/v0.2.0", http.StatusFound)
		case "/kgbow/agw/releases/download/v0.2.0/" + archiveName:
			_, _ = w.Write(archiveBytes)
		case "/kgbow/agw/releases/download/v0.2.0/checksums.txt":
			hash := goodHash
			if serveBadChecksum {
				hash = "0000000000000000000000000000000000000000000000000000000000000000"
			}
			_, _ = fmt.Fprintf(w, "%s  %s\n", hash, archiveName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exePath := filepath.Join(dir, "agw")
	oldBinary := []byte("old-binary")
	if err := os.WriteFile(exePath, oldBinary, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. CheckOnly should detect v0.2.0 without modifying binary.
	res, err := Run(context.Background(), Options{
		CurrentVersion: "v0.1.1",
		CheckOnly:      true,
		ExePath:        exePath,
		BaseGitHubURL:  srv.URL,
	})
	if err != nil {
		t.Fatalf("CheckOnly failed: %v", err)
	}
	if res.TargetVersion != "v0.2.0" || res.Updated || res.AlreadyCurrent {
		t.Fatalf("unexpected CheckOnly result: %+v", res)
	}

	// 2. Bad checksum must abort and leave existing binary untouched.
	serveBadChecksum = true
	_, err = Run(context.Background(), Options{
		CurrentVersion: "v0.1.1",
		ExePath:        exePath,
		BaseGitHubURL:  srv.URL,
	})
	if err == nil {
		t.Fatalf("expected SHA256 mismatch error")
	}
	if got, _ := os.ReadFile(exePath); !bytes.Equal(got, oldBinary) {
		t.Fatalf("binary modified despite checksum failure")
	}

	// 3. Valid checksum updates atomically.
	serveBadChecksum = false
	res, err = Run(context.Background(), Options{
		CurrentVersion: "v0.1.1",
		ExePath:        exePath,
		BaseGitHubURL:  srv.URL,
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if !res.Updated || res.TargetVersion != "v0.2.0" {
		t.Fatalf("unexpected Update result: %+v", res)
	}
	if got, _ := os.ReadFile(exePath); !bytes.Equal(got, newBinary) {
		t.Fatalf("updated binary mismatch: got %q", string(got))
	}

	// 4. Running again on v0.2.0 reports AlreadyCurrent.
	res, err = Run(context.Background(), Options{
		CurrentVersion: "0.2.0",
		ExePath:        exePath,
		BaseGitHubURL:  srv.URL,
	})
	if err != nil || !res.AlreadyCurrent {
		t.Fatalf("expected AlreadyCurrent, got res=%+v err=%v", res, err)
	}
}
