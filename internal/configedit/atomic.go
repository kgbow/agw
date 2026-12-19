package configedit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// WriteAtomic writes data to path via temp file + rename.
// If path is a symlink, it writes to the symlink target so dotfiles symlinks stay intact.
func WriteAtomic(path string, data []byte, defaultPerm fs.FileMode) error {
	target := path
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		target = resolved
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	perm := defaultPerm
	if st, err := os.Stat(target); err == nil {
		perm = st.Mode().Perm() & defaultPerm
	}

	tmp, err := os.CreateTemp(dir, ".agw-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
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
	return os.Rename(tmpName, target)
}

type backupEntry struct {
	OriginalPath string `json:"original_path"`
	BackupFile   string `json:"backup_file,omitempty"`
	Existed      bool   `json:"existed"`
	Perm         uint32 `json:"perm,omitempty"`
}

type backupManifest struct {
	Agent     string        `json:"agent"`
	CreatedAt string        `json:"created_at"`
	Entries   []backupEntry `json:"entries"`
}

// BackupFiles snapshots the given target files before editing.
// Returns the snapshot directory path.
func BackupFiles(files []string, backupRoot, agentID string) (string, error) {
	stamp := time.Now().Format("20060102-150405.000000000")
	snapDir := filepath.Join(backupRoot, agentID, stamp)
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		return "", err
	}

	manifest := backupManifest{
		Agent:     agentID,
		CreatedAt: time.Now().Format(time.RFC3339),
	}

	for i, orig := range files {
		entry := backupEntry{OriginalPath: orig}
		st, err := os.Stat(orig)
		if errors.Is(err, fs.ErrNotExist) {
			entry.Existed = false
			manifest.Entries = append(manifest.Entries, entry)
			continue
		}
		if err != nil {
			return "", fmt.Errorf("stat %s: %w", orig, err)
		}
		raw, err := os.ReadFile(orig)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", orig, err)
		}
		name := fmt.Sprintf("%02d-%s", i, filepath.Base(orig))
		if err := WriteAtomic(filepath.Join(snapDir, name), raw, 0o600); err != nil {
			return "", fmt.Errorf("write backup %s: %w", name, err)
		}
		entry.Existed = true
		entry.BackupFile = name
		entry.Perm = uint32(st.Mode().Perm())
		manifest.Entries = append(manifest.Entries, entry)
	}

	mb, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", err
	}
	mb = append(mb, '\n')
	if err := WriteAtomic(filepath.Join(snapDir, "manifest.json"), mb, 0o600); err != nil {
		return "", err
	}
	return snapDir, nil
}

// RestoreLatest restores the most recent snapshot for agentID.
// Returns the restored snapshot directory and list of touched files.
func RestoreLatest(backupRoot, agentID string) (string, []string, error) {
	latest, manifest, err := loadLatest(backupRoot, agentID)
	if err != nil {
		return "", nil, err
	}
	var touched []string
	for _, e := range manifest.Entries {
		if !e.Existed {
			if err := os.Remove(e.OriginalPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", nil, fmt.Errorf("remove %s: %w", e.OriginalPath, err)
			}
			touched = append(touched, e.OriginalPath+" (removed)")
			continue
		}
		raw, err := os.ReadFile(filepath.Join(latest, e.BackupFile))
		if err != nil {
			return "", nil, fmt.Errorf("read backup file %s: %w", e.BackupFile, err)
		}
		perm := fs.FileMode(e.Perm)
		if perm == 0 {
			perm = 0o600
		}
		if err := WriteAtomic(e.OriginalPath, raw, perm); err != nil {
			return "", nil, fmt.Errorf("restore %s: %w", e.OriginalPath, err)
		}
		touched = append(touched, e.OriginalPath)
	}
	return latest, touched, nil
}

func loadLatest(backupRoot, agentID string) (string, *backupManifest, error) {
	agentDir := filepath.Join(backupRoot, agentID)
	entries, err := os.ReadDir(agentDir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, fmt.Errorf("no backups found for %s", agentID)
	}
	if err != nil {
		return "", nil, err
	}

	var snaps []string
	for _, e := range entries {
		if e.IsDir() {
			snaps = append(snaps, e.Name())
		}
	}
	if len(snaps) == 0 {
		return "", nil, fmt.Errorf("no backups found for %s", agentID)
	}
	sort.Strings(snaps)
	latest := filepath.Join(agentDir, snaps[len(snaps)-1])

	mb, err := os.ReadFile(filepath.Join(latest, "manifest.json"))
	if err != nil {
		return "", nil, fmt.Errorf("read backup manifest: %w", err)
	}
	var manifest backupManifest
	if err := json.Unmarshal(mb, &manifest); err != nil {
		return "", nil, fmt.Errorf("parse backup manifest: %w", err)
	}

	return latest, &manifest, nil
}

// CopyLatest materializes a snapshot without touching the original files.
func CopyLatest(root, id, dir string, targets []string) error {
	latest, m, err := loadLatest(root, id)
	if err != nil {
		return err
	}
	for i, e := range m.Entries {
		if i >= len(targets) || targets[i] != e.OriginalPath {
			return fmt.Errorf("latest backup belongs to another configuration directory")
		}
		if !e.Existed {
			continue
		}
		b, err := os.ReadFile(filepath.Join(latest, e.BackupFile))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(e.OriginalPath)), b, 0600); err != nil {
			return err
		}
	}
	return nil
}
