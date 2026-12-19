package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kgbow/agw/internal/adapter"
	"github.com/kgbow/agw/internal/gateway"
)

func sandbox(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, v := range []string{"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "CODEX_HOME", "AGW_API_KEY", "AGW_BASE_URL", "AGW_PROVIDER_ID"} {
		t.Setenv(v, "")
	}
	t.Setenv("HOME", home)
	return home
}

func mustRun(t *testing.T, line string) {
	t.Helper()
	if err := run(strings.Fields(line)); err != nil {
		t.Fatalf("%s: %v", line, err)
	}
}
func failRun(t *testing.T, line string) {
	t.Helper()
	if err := run(strings.Fields(line)); err == nil {
		t.Fatalf("expected %q to fail", line)
	}
}
func state(t *testing.T, home, id string) adapter.State {
	t.Helper()
	a, err := adapter.Find(id)
	if err != nil {
		t.Fatal(err)
	}
	s, err := adapter.ReadState(home, a)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func demoGateway(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if key == "" {
			key = r.Header.Get("x-api-key")
		}
		if key == "bad" {
			http.Error(w, "denied", 403)
			return
		}
		if r.URL.Path == "/v1/models" {
			if key == "limited" {
				fmt.Fprint(w, `{"data":[{"id":"one"}]}`)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"one"},{"id":"two"},{"id":"alias","supported_endpoints":["/v1/responses"],"context_length":131072},{"id":"claude-chat","supported_endpoints":["/v1/chat/completions"]}]}`)
			return
		}
		if key == "html" {
			fmt.Fprint(w, "<html>Login</html>")
			return
		}
		if r.URL.Path != "/v1/responses" {
			http.Error(w, "wrong protocol", 400)
			return
		}
		fmt.Fprint(w, `{"id":"resp_ok","output":[]}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestSwitchAndUse(t *testing.T) {
	home := sandbox(t)
	u := demoGateway(t)
	mustRun(t, "login --name 公司 --url "+u+" --key company")
	mustRun(t, "login --name 家里 --url "+u+" --key home")
	mustRun(t, "use 公司")
	cfg, _ := gateway.LoadConfig(home)
	if cfg.Default != "公司" || len(cfg.Gateways) != 2 {
		t.Fatal("names collided")
	}
	for _, a := range adapter.All() {
		args := "apply -a " + a.ID() + " -m one"
		if a.SupportsMultiModel() {
			args += " --models all"
		}
		mustRun(t, args)
		mustRun(t, "switch "+a.ID()+" two --dry-run")
		if state(t, home, a.ID()).Model != "one" {
			t.Fatal("dry-run wrote config")
		}
		mustRun(t, "switch "+a.ID()+" two")
		if state(t, home, a.ID()).Model != "two" {
			t.Fatal("not switched")
		}
		mustRun(t, "switch "+a.ID()+" --previous")
		if state(t, home, a.ID()).Model != "one" {
			t.Fatal("previous failed")
		}
	}
	mustRun(t, "use 家里")
	if state(t, home, "pi").Key != "company" {
		t.Fatal("changing default changed agent")
	}
	mustRun(t, "switch codex two")
	mustRun(t, "login --name restricted --url "+u+" --key limited")
	failRun(t, "use restricted -a all")
	if state(t, home, "claude").Key != "company" {
		t.Fatal("partial switch")
	}
	mustRun(t, "use 家里 -a all")
	for _, a := range adapter.All() {
		if state(t, home, a.ID()).Key != "home" {
			t.Fatal("wrong key on " + a.ID())
		}
	}
	mustRun(t, "use 公司 -a pi -m alias")
	s := state(t, home, "pi")
	if s.Protocol != gateway.ProtoOpenAIResponses || !slices.Contains(s.Models, "two") {
		t.Fatal("lost model or protocol")
	}
	mustRun(t, "doctor --online")
	mustRun(t, "remove -a all -p unknown")
	mustRun(t, "remove -a all -g 公司")
	if state(t, home, "claude").Key != "home" {
		t.Fatal("unexpected Claude deletion")
	}
}

func TestProbeBeforeWrite(t *testing.T) {
	home := sandbox(t)
	u := demoGateway(t)
	mustRun(t, "login --url "+u+" --key good")
	t.Setenv("AGW_TEST_KEY", "")
	for _, k := range []string{"", "html", "bad"} {
		t.Setenv("AGW_TEST_KEY", k)
		failRun(t, "apply -a codex -m alias --env-key AGW_TEST_KEY --check")
		if state(t, home, "codex").Model != "" {
			t.Fatal("failed probe changed config")
		}
	}
	t.Setenv("AGW_TEST_KEY", "works")
	mustRun(t, "apply -a codex -m alias --env-key AGW_TEST_KEY --check")
	mustRun(t, "doctor --check -a codex")
	t.Setenv("AGW_TEST_KEY", "")
	failRun(t, "doctor -a codex")
	failRun(t, "test -a codex -m alias")
	failRun(t, "models --url "+u+"/other")
	mustRun(t, "test -a pi -m alias")
	mustRun(t, "apply -a pi -m alias --check")
	mustRun(t, "apply -a pi -m claude-chat")
	s := state(t, home, "pi")
	if len(s.Models) != 2 || s.Protocol != gateway.ProtoOpenAIChat {
		t.Fatalf("unexpected models %v", s.Models)
	}
	failRun(t, "apply -a claude -m claude-chat --check")
}

func TestPreserveCustomAndRecover(t *testing.T) {
	home := sandbox(t)
	mustRun(t, "login --url "+demoGateway(t)+" --key secret")
	oc := filepath.Join(home, ".config", "opencode", "opencode.jsonc")
	if err := os.MkdirAll(filepath.Dir(oc), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oc, []byte("{\n // keep comment\n \"provider\":{\"newapi\":{\"options\":{\"timeout\":4250}}},\n}"), 0644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "apply -a oc -m one --models all")
	mustRun(t, "switch oc two")
	mustRun(t, "apply -a oc -m alias")
	raw, _ := os.ReadFile(oc)
	if !strings.Contains(string(raw), "keep comment") || !strings.Contains(string(raw), "4250") || len(state(t, home, "oc").Models) != 4 {
		t.Fatalf("missing settings %s", raw)
	}
	if st, _ := os.Stat(oc); st.Mode().Perm() != 0600 {
		t.Fatal("world readable credentials")
	}
	if err := os.Chmod(oc, 0644); err != nil {
		t.Fatal(err)
	}
	failRun(t, "doctor -a oc")
	mustRun(t, "doctor -a oc --fix")
	mustRun(t, "remove -a oc -p newapi --dry-run")
	if !state(t, home, "oc").Defined {
		t.Fatal("dry run removed provider")
	}
	mustRun(t, "remove -a oc -p newapi")
	mustRun(t, "restore -a oc")
	if state(t, home, "oc").Model != "alias" {
		t.Fatal("restore failed")
	}
	pi := (adapter.Pi{}).TargetFiles(home)
	if err := os.MkdirAll(filepath.Dir(pi[1]), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pi[1], []byte("{invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	failRun(t, "apply -a pi -m one")
	if _, err := os.Stat(pi[0]); !os.IsNotExist(err) {
		t.Fatal("partial Pi write")
	}
	failRun(t, "logout newapi --purge")
	if !state(t, home, "oc").Defined {
		t.Fatal("partial purge")
	}
	if cfg, _ := gateway.LoadConfig(home); cfg.Default != "newapi" {
		t.Fatal("profile lost")
	}
}

func TestSwitchPreservesCredentialsAndCustomSettings(t *testing.T) {
	home := sandbox(t)
	url := demoGateway(t)
	mustRun(t, "login --name a --url "+url+" --key alpha")
	mustRun(t, "login --name b --url "+url+" --key beta")
	t.Setenv("KEY_A", "alpha")
	t.Setenv("KEY_B", "beta")
	mustRun(t, "apply -a codex -m one --gateway a --env-key KEY_A")
	failRun(t, "use b -a codex")
	mustRun(t, "use b -a codex --env-key KEY_B")
	mustRun(t, "use a -a codex")
	if s := state(t, home, "codex"); s.EnvKey != "KEY_A" {
		t.Error("lost env_key")
	}
	for _, name := range []string{"pi", "oc"} {
		mustRun(t, "apply -a "+name+" -m one --protocol openai-responses")
		mustRun(t, "switch "+name+" two")
		mustRun(t, "switch "+name+" one")
		if s := state(t, home, name); s.Protocol != gateway.ProtoOpenAIResponses {
			t.Fatalf("overwrote existing model in %s", name)
		}
	}
	mustRun(t, "apply -a cc -m one --gateway a")
	mustRun(t, "logout b --purge")
	if state(t, home, "cc").Key != "alpha" {
		t.Fatal("deleted wrong gateway on same URL")
	}
}
