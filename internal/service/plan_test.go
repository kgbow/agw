package service

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/gateway"
)

func TestPlanRollbackAndConflict(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	a := adapter.Pi{}
	files := a.TargetFiles(dir)
	original := []byte(`{"theme":"dark"}`)
	if err := os.WriteFile(files[1], original, 0600); err != nil {
		t.Fatal(err)
	}
	p := Plan{Home: dir}
	spec := adapter.ApplySpec{ProviderID: "work", BaseURL: "https://example.com", APIKey: "dummy", Primary: gateway.BuildModel("test", "", nil, nil)}
	if err := p.Apply(context.Background(), a, spec, false); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("save failed")
	err := p.Commit(false, func() error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(files[1]); string(got) != string(original) {
		t.Fatalf("failed rollback: %s", got)
	}
	if _, err := os.Stat(files[0]); !os.IsNotExist(err) {
		t.Fatal("new file left behind")
	}
	if err := os.WriteFile(files[1], []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(false, nil); err == nil {
		t.Fatal("concurrent changes not detected")
	}
}

func TestDoctorInvalidConfiguration(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AGW_BASE_URL", "")
	file := (adapter.Codex{}).TargetFiles(dir)[0]
	for _, raw := range []string{`invalid = {`, `model_provider="unknown"`, `model_provider="test"
model="x"
[model_providers.test]
base_url="https://example.org/v1/v1"
experimental_bearer_token="key"`} {
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		r, err := Diagnose(context.Background(), dir, "codex", Checks{})
		if err != nil || r.Problems == 0 {
			t.Fatalf("missed invalid config: %v %v", r, err)
		}
	}
}
