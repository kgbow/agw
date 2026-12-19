// Package service provides shared CLI and TUI configuration operations.
package service

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/configedit"
	"github.com/kgbow/agw/internal/gateway"
)

type edit struct {
	path          string
	before, after []byte
	existed       bool
}
type change struct {
	agent adapter.Adapter
	files []edit
}
type Plan struct {
	Home    string
	Lines   []string
	changes []change
}

func read(path string) ([]byte, bool, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	return b, true, err
}

// Stage in isolation so a failed validation never modifies live configuration.
// Adapter paths can be outside HOME, including via per-agent env overrides.
func (p *Plan) stage(a adapter.Adapter, run func(adapter.Adapter) error) error {
	dir, err := os.MkdirTemp("", "agw-plan-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	c := change{agent: a}
	for _, path := range a.TargetFiles(p.Home) {
		b, exists, err := read(path)
		if err != nil {
			return err
		}
		c.files = append(c.files, edit{path: path, before: b, existed: exists})
		if exists {
			if err := os.WriteFile(filepath.Join(dir, filepath.Base(path)), b, 0600); err != nil {
				return err
			}
		}
	}
	staged := adapter.InDir(a, dir)
	if _, err := adapter.ReadState(p.Home, a); err != nil {
		return err
	}
	if err := run(staged); err != nil {
		return err
	}
	if _, err := adapter.ReadState(dir, staged); err != nil {
		return err
	}
	changed := false
	for i, f := range c.files {
		b, exists, err := read(filepath.Join(dir, filepath.Base(f.path)))
		if err != nil {
			return err
		}
		if exists && (!f.existed || !bytes.Equal(f.before, b)) {
			c.files[i].after = b
			changed = true
		}
	}
	if changed {
		p.changes = append(p.changes, c)
	}
	return nil
}

func (p *Plan) Remove(a adapter.Adapter, spec adapter.RemoveSpec) error {
	return p.stage(a, func(tmp adapter.Adapter) error {
		removed, _, err := tmp.Remove(p.Home, spec)
		if removed {
			p.Lines = append(p.Lines, fmt.Sprintf("%s · remove %s · %v", a.Name(), spec.ProviderID, a.TargetFiles(p.Home)))
		}
		return err
	})
}

func (p *Plan) Commit(backup bool, finish func() error) (err error) {
	for _, c := range p.changes {
		for _, f := range c.files {
			b, exists, err := read(f.path)
			if err != nil {
				return err
			}
			if exists != f.existed || !bytes.Equal(b, f.before) {
				return fmt.Errorf("%s changed since preview; retry", f.path)
			}
		}
	}
	if backup {
		for _, c := range p.changes {
			snap, err := configedit.BackupFiles(c.agent.TargetFiles(p.Home), gateway.BackupDir(p.Home), c.agent.ID())
			if err != nil {
				return fmt.Errorf("backup %s: %w", c.agent.Name(), err)
			}
			fmt.Printf("Backup: %s\n", snap)
		}
	}
	var written []edit
	defer func() {
		if err == nil {
			return
		}
		for i := len(written) - 1; i >= 0; i-- {
			f := written[i]
			var restore error
			if f.existed {
				restore = configedit.WriteAtomic(f.path, f.before, 0600)
			} else {
				restore = os.Remove(f.path)
			}
			if restore != nil {
				err = errors.Join(err, fmt.Errorf("rollback %s: %w", f.path, restore))
			}
		}
	}()
	for _, c := range p.changes {
		for _, f := range c.files {
			if f.after == nil {
				continue
			}
			if err := configedit.WriteAtomic(f.path, f.after, 0600); err != nil {
				return err
			}
			written = append(written, f)
			saved, err := os.ReadFile(f.path)
			if err != nil {
				return err
			}
			if !bytes.Equal(saved, f.after) {
				return fmt.Errorf("verify %s failed", f.path)
			}
		}
	}
	if finish != nil {
		return finish()
	}
	return nil
}

func (p *Plan) Print() {
	for _, line := range p.Lines {
		fmt.Println("  " + line)
	}
	if len(p.changes) == 0 {
		fmt.Println("No agent configuration changes.")
	}
}

// RemovalPlan never infers Claude's ownership from a provider ID alone.
func RemovalPlan(home string, targets []adapter.Adapter, spec adapter.RemoveSpec) (*Plan, error) {
	p := &Plan{Home: home}
	for _, a := range targets {
		if a.ID() == "claude" && spec.BaseURL == "" && (len(targets) > 1 || spec.ProviderID != "") {
			continue
		}
		if err := p.Remove(a, spec); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func DeleteGateway(home string, cfg *gateway.Config, deleted gateway.Profile, purge, backup bool) error {
	save := func() error { return gateway.SaveConfig(home, cfg) }
	if !purge {
		return save()
	}
	p, err := RemovalPlan(home, adapter.All(), adapter.RemoveSpec{ProviderID: deleted.ProviderID, BaseURL: deleted.BaseURL, APIKey: deleted.APIKey})
	if err != nil {
		return err
	}
	p.Print()
	return p.Commit(backup, save)
}
