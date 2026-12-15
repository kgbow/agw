package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const defaultRepo = "kgbow/agw"

// Options controls self-update behavior.
type Options struct {
	CurrentVersion string
	TargetVersion  string // "" or "latest", or explicit tag like "v0.2.0"
	Proxy          string // optional GitHub proxy prefix (or GH_PROXY env)
	CheckOnly      bool
	Force          bool
	ExePath        string // optional override for tests; defaults to os.Executable()
	BaseGitHubURL  string // optional override for tests; defaults to "https://github.com"
	BaseAPIURL     string // optional override for tests; defaults to "https://api.github.com"
}

// Result describes the outcome of Check / Update.
type Result struct {
	CurrentVersion string
	TargetVersion  string
	AlreadyCurrent bool
	Updated        bool
	ExePath        string
}

// Run checks for updates and (unless opts.CheckOnly) downloads, verifies SHA256,
// and atomically replaces the running agw binary.
func Run(ctx context.Context, opts Options) (Result, error) {
	ghBase := strings.TrimRight(opts.BaseGitHubURL, "/")
	if ghBase == "" {
		ghBase = "https://github.com"
	}
	apiBase := strings.TrimRight(opts.BaseAPIURL, "/")
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	proxy := strings.TrimSpace(opts.Proxy)
	if proxy == "" {
		proxy = strings.TrimSpace(os.Getenv("GH_PROXY"))
	}

	tag := strings.TrimSpace(opts.TargetVersion)
	if tag == "" || strings.EqualFold(tag, "latest") {
		resolved, err := resolveLatestTag(ctx, ghBase, apiBase, proxy)
		if err != nil {
			return Result{}, err
		}
		tag = resolved
	} else if !strings.HasPrefix(tag, "v") {
		tag = "v" + tag
	}

	res := Result{
		CurrentVersion: opts.CurrentVersion,
		TargetVersion:  tag,
	}

	if !opts.Force && SameVersion(opts.CurrentVersion, tag) {
		res.AlreadyCurrent = true
		return res, nil
	}
	if opts.CheckOnly {
		return res, nil
	}

	exePath := opts.ExePath
	if exePath == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return res, fmt.Errorf("locate current executable: %w", err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	res.ExePath = exePath

	goos, goarch := runtime.GOOS, runtime.GOARCH
	archiveName, binName, isZip, err := archiveForPlatform(goos, goarch)
	if err != nil {
		return res, err
	}

	dlBase := withProxy(proxy, fmt.Sprintf("%s/%s/releases/download/%s", ghBase, defaultRepo, tag))
	archiveBytes, err := httpGetBytes(ctx, dlBase+"/"+archiveName, 64<<20)
	if err != nil {
		return res, fmt.Errorf("download %s: %w", archiveName, err)
	}

	checksumBytes, err := httpGetBytes(ctx, dlBase+"/checksums.txt", 1<<20)
	if err != nil {
		return res, fmt.Errorf("download checksums.txt: %w", err)
	}
	if err := verifyChecksum(archiveName, archiveBytes, string(checksumBytes)); err != nil {
		return res, err
	}

	var binBytes []byte
	if isZip {
		binBytes, err = extractFromZip(archiveBytes, binName)
	} else {
		binBytes, err = extractFromTarGz(archiveBytes, binName)
	}
	if err != nil {
		return res, err
	}

	if err := replaceExecutable(exePath, binBytes); err != nil {
		return res, err
	}
	res.Updated = true
	return res, nil
}

// SameVersion compares two version strings ignoring a leading "v".
func SameVersion(cur, target string) bool {
	c := strings.TrimPrefix(strings.TrimSpace(cur), "v")
	t := strings.TrimPrefix(strings.TrimSpace(target), "v")
	if c == "" || c == "dev" || t == "" {
		return false
	}
	return c == t
}

func archiveForPlatform(goos, goarch string) (archiveName, binName string, isZip bool, err error) {
	switch goarch {
	case "amd64", "arm64":
	default:
		return "", "", false, fmt.Errorf("unsupported architecture for prebuilt binary: %s/%s", goos, goarch)
	}
	switch goos {
	case "linux", "darwin":
		return fmt.Sprintf("agw_%s_%s.tar.gz", goos, goarch), "agw", false, nil
	case "windows":
		if goarch != "amd64" {
			return "", "", false, fmt.Errorf("unsupported Windows architecture: %s", goarch)
		}
		return "agw_windows_amd64.zip", "agw.exe", true, nil
	default:
		return "", "", false, fmt.Errorf("unsupported OS for prebuilt binary: %s", goos)
	}
}

func withProxy(proxy, targetURL string) string {
	if proxy == "" {
		return targetURL
	}
	return strings.TrimRight(proxy, "/") + "/" + targetURL
}

func resolveLatestTag(ctx context.Context, ghBase, apiBase, proxy string) (string, error) {
	// 1. Prefer GitHub /releases/latest HTTP redirect -> /releases/tag/<tag> (no API rate limit).
	latestURL := withProxy(proxy, fmt.Sprintf("%s/%s/releases/latest", ghBase, defaultRepo))
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, latestURL, nil)
	if err == nil {
		client := &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if strings.Contains(req.URL.Path, "/releases/tag/") {
					return http.ErrUseLastResponse
				}
				if len(via) >= 5 {
					return errors.New("too many redirects")
				}
				return nil
			},
		}
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			if loc := resp.Header.Get("Location"); loc != "" {
				if tag := extractTagFromURL(loc); tag != "" {
					return tag, nil
				}
			}
			if tag := extractTagFromURL(resp.Request.URL.Path); tag != "" {
				return tag, nil
			}
		}
	}

	// 2. Fallback to GitHub Releases REST API.
	apiURL := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, defaultRepo)
	raw, err := httpGetBytes(ctx, apiURL, 2<<20)
	if err != nil {
		return "", fmt.Errorf("resolve latest release version: %w", err)
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || strings.TrimSpace(payload.TagName) == "" {
		return "", errors.New("could not determine latest release tag from GitHub")
	}
	return strings.TrimSpace(payload.TagName), nil
}

func extractTagFromURL(u string) string {
	const marker = "/releases/tag/"
	idx := strings.Index(u, marker)
	if idx < 0 {
		return ""
	}
	tag := u[idx+len(marker):]
	if q := strings.IndexAny(tag, "?#/"); q >= 0 {
		tag = tag[:q]
	}
	return strings.TrimSpace(tag)
}

func httpGetBytes(ctx context.Context, u string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "agw-updater")
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s returned HTTP %d", u, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxBytes))
}

func verifyChecksum(archiveName string, data []byte, checksumsTxt string) error {
	var expected string
	for _, line := range strings.Split(checksumsTxt, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && strings.TrimPrefix(fields[1], "*") == archiveName {
			expected = strings.ToLower(fields[0])
			break
		}
	}
	if expected == "" {
		return fmt.Errorf("checksum for %s not found in checksums.txt", archiveName)
	}
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	if actual != expected {
		return fmt.Errorf("SHA256 mismatch for %s: expected %s, got %s", archiveName, expected, actual)
	}
	return nil
}

func extractFromTarGz(archiveBytes []byte, wantName string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return nil, fmt.Errorf("gunzip archive: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == wantName {
			return io.ReadAll(io.LimitReader(tr, 64<<20))
		}
	}
	return nil, fmt.Errorf("binary %q not found inside tar.gz archive", wantName)
}

func extractFromZip(archiveBytes []byte, wantName string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archiveBytes), int64(len(archiveBytes)))
	if err != nil {
		return nil, fmt.Errorf("open zip archive: %w", err)
	}
	for _, f := range zr.File {
		if filepath.Base(f.Name) == wantName {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(io.LimitReader(rc, 64<<20))
		}
	}
	return nil, fmt.Errorf("binary %q not found inside zip archive", wantName)
}

func replaceExecutable(exePath string, binBytes []byte) error {
	if len(binBytes) == 0 {
		return errors.New("extracted binary is empty")
	}
	dir := filepath.Dir(exePath)
	perm := fs.FileMode(0o755)
	if st, err := os.Stat(exePath); err == nil {
		perm = st.Mode().Perm()
		if perm&0o111 == 0 {
			perm |= 0o755
		}
	}

	tmp, err := os.CreateTemp(dir, ".agw-update-*.tmp")
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("permission denied writing to %s (try running with sudo)", dir)
		}
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(binBytes); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	if runtime.GOOS == "windows" {
		oldPath := exePath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(exePath, oldPath); err != nil {
			return err
		}
		if err := os.Rename(tmpName, exePath); err != nil {
			_ = os.Rename(oldPath, exePath)
			return err
		}
		_ = os.Remove(oldPath)
		return nil
	}

	if err := os.Rename(tmpName, exePath); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("permission denied replacing %s (try running with sudo)", exePath)
		}
		return err
	}
	return nil
}
