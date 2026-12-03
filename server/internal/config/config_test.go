package config

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseEmptyUsesDefaults(t *testing.T) {
	cfg, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, Default()) {
		t.Fatalf("got %+v, want defaults %+v", cfg, Default())
	}
}

func TestParse(t *testing.T) {
	cfg, err := Parse([]byte("listen: 0.0.0.0:9000\ndata_dir: /srv/flit\nlog:\n  level: debug\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "0.0.0.0:9000" || cfg.DataDir != "/srv/flit" || cfg.Log.Level != "debug" {
		t.Fatalf("unexpected config %+v", cfg)
	}
}

func TestParseMCPServers(t *testing.T) {
	cfg, err := Parse([]byte("mcp_servers:\n" +
		"  - {name: local, command: uvx, args: [mcp-server-fetch]}\n" +
		"  - name: remote\n    url: https://example.com/mcp\n    headers:\n      Authorization: Bearer t\n" +
		"  - name: signed\n    url: https://example.com/mcp\n    oauth: {client_id: c, client_secret: \"${S}\", scopes: [read]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := cfg.MCPServer("remote"); !ok || r.URL != "https://example.com/mcp" || r.Headers["Authorization"] != "Bearer t" {
		t.Fatalf("remote = %+v", r)
	}
}

func TestParseErrors(t *testing.T) {
	for name, in := range map[string]string{
		"unknown key":            "lisen: 127.0.0.1:1\n",
		"bad listen":             "listen: nope\n",
		"half tls":               "tls:\n  cert_file: a.pem\n",
		"bad level":              "log:\n  level: loud\n",
		"invalid yaml":           "listen: [\n",
		"no provider name":       "providers:\n  - base_url: http://x/v1\n",
		"bad base_url":           "providers:\n  - name: a\n    base_url: localhost:8080\n",
		"dup provider":           "providers:\n  - {name: a, base_url: http://x}\n  - {name: a, base_url: http://y}\n",
		"both keys":              "providers:\n  - {name: a, base_url: http://x, api_key: k, api_key_env: K}\n",
		"unknown agent provider": "agent:\n  provider: nope\n",
		"bad shell default":      "shell:\n  default: maybe\n",
		"timeout over max":       "shell:\n  timeout: 1h\n  max_timeout: 1m\n",
		"mcp neither":            "mcp_servers:\n  - name: a\n",
		"mcp both":               "mcp_servers:\n  - {name: a, command: x, url: http://h/mcp}\n",
		"mcp bad url":            "mcp_servers:\n  - {name: a, url: h/mcp}\n",
		"mcp url with args":      "mcp_servers:\n  - {name: a, url: http://h/mcp, args: [x]}\n",
		"mcp command headers":    "mcp_servers:\n  - {name: a, command: x, headers: {A: b}}\n",
		"mcp command oauth":      "mcp_servers:\n  - {name: a, command: x, oauth: {client_id: c}}\n",
		"mcp secret no id":       "mcp_servers:\n  - {name: a, url: http://h/mcp, oauth: {client_secret: s}}\n",
		"mcp oauth unknown":      "mcp_servers:\n  - {name: a, url: http://h/mcp, oauth: {client: c}}\n",
		"compaction threshold":   "agent:\n  compaction:\n    threshold: 1.5\n",
		"compaction keep":        "agent:\n  compaction:\n    keep_turns: 100\n",
		"compaction max":         "agent:\n  compaction:\n    max_summary_tokens: -1\n",
		"compaction unknown":     "agent:\n  compaction:\n    ratio: 0.5\n",
		"removed max_steps":      "agent:\n  max_steps: 50\n",
		"removed subagent steps": "agent:\n  subagents:\n    max_steps: 20\n",
		"negative concurrency":   "providers:\n  - {name: a, base_url: http://x, concurrency: -1}\n",
		"negative model conc":    "providers:\n  - {name: a, base_url: http://x, models: {m: {concurrency: -1}}}\n",
		"unknown model key":      "providers:\n  - {name: a, base_url: http://x, models: {m: {parallel: 2}}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(in)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestDefaultFileParsesToDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.yaml")
	created, err := EnsureFile(path)
	if err != nil || !created {
		t.Fatalf("EnsureFile = %v, %v", created, err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, Default()) {
		t.Fatalf("default file parsed to %+v, want %+v", cfg, Default())
	}
	if created, err := EnsureFile(path); err != nil || created {
		t.Fatalf("second EnsureFile = %v, %v; want false, nil", created, err)
	}
}

func TestWatchReloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("log:\n  level: info\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Config, 10)
	done := make(chan error, 1)
	go func() {
		done <- Watch(ctx, path, slog.New(slog.NewTextHandler(io.Discard, nil)), func(c Config) { got <- c })
	}()
	time.Sleep(100 * time.Millisecond) // let the watcher start

	// An invalid file is skipped.
	if err := os.WriteFile(path, []byte("log:\n  level: loud\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-got:
		t.Fatalf("invalid config was applied: %+v", c)
	case <-time.After(500 * time.Millisecond):
	}

	// A replace-by-rename save, as editors do, is picked up.
	tmp := filepath.Join(dir, "config.yaml.tmp")
	if err := os.WriteFile(tmp, []byte("log:\n  level: debug\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-got:
		if c.Log.Level != "debug" {
			t.Fatalf("reloaded level = %q, want debug", c.Log.Level)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("config change not picked up")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLoadNamesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("bogus: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want it to name %s", err, path)
	}
}

func TestParseProvidersAndShell(t *testing.T) {
	t.Setenv("FLIT_TEST_KEY", "secret")
	cfg, err := Parse([]byte(`
providers:
  - name: local
    base_url: http://localhost:8080/v1
  - name: cloud
    base_url: https://api.example.com/v1
    api_key_env: FLIT_TEST_KEY
agent:
  provider: local
  model: qwen
shell:
  timeout: 10s
  allow: ["go test*"]
`))
	if err != nil {
		t.Fatal(err)
	}
	p, ok := cfg.Provider("cloud")
	if !ok || p.Key() != "secret" {
		t.Fatalf("cloud provider = %+v, %v", p, ok)
	}
	if cfg.Shell.Timeout != 10*time.Second || cfg.Shell.MaxTimeout != Default().Shell.MaxTimeout {
		t.Fatalf("shell = %+v", cfg.Shell)
	}
	if !reflect.DeepEqual(cfg.Shell.Allow, []string{"go test*"}) {
		t.Fatalf("shell.allow = %q; a configured list must replace the default", cfg.Shell.Allow)
	}
	if cfg.Agent.LongTurnSteps != Default().Agent.LongTurnSteps {
		t.Fatalf("agent defaults not applied: %+v", cfg.Agent)
	}
}

func TestConcurrency(t *testing.T) {
	cfg, err := Parse([]byte(`
providers:
  - name: local
    base_url: http://localhost:8080/v1
    concurrency: 1
    models:
      small:
        concurrency: 8
      free:
        concurrency: 0
  - name: cloud
    base_url: https://api.example.com/v1
    models:
      capped:
        concurrency: 3
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		provider, model string
		want            int
		set             bool
	}{
		{"local", "big", 1, true},    // the provider's
		{"local", "small", 8, true},  // the model's wins
		{"local", "free", 0, true},   // an explicit 0 lifts the provider's
		{"cloud", "any", 0, false},   // unset: the caller's default
		{"cloud", "capped", 3, true}, // a model limit without a provider one
		{"nope", "any", 0, false},    // unknown provider
	} {
		if got, set := cfg.Concurrency(c.provider, c.model); got != c.want || set != c.set {
			t.Errorf("Concurrency(%s, %s) = %d, %v, want %d, %v", c.provider, c.model, got, set, c.want, c.set)
		}
	}
}

func TestChatModel(t *testing.T) {
	cfg, err := Parse([]byte(`
providers:
  - {name: a, base_url: http://a/v1, kind: llamacpp}
  - {name: b, base_url: http://b/v1}
agent:
  provider: a
  model: small
  effort: low
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ChatModel(); got != (TaskModel{Provider: "a", Model: "small", Effort: "low"}) {
		t.Fatalf("ChatModel = %+v", got)
	}
	cfg.Agent.Tasks = map[string]TaskModel{"chat": {Provider: "b", Model: "big", Effort: "high"}}
	if got := cfg.ChatModel(); got.Provider != "b" || got.Model != "big" {
		t.Fatalf("ChatModel with tasks.chat = %+v", got)
	}
}

func TestShellAndEffortSettings(t *testing.T) {
	cfg, err := Parse([]byte(`
providers: [{name: local, base_url: "http://localhost:8080/v1"}]
agent:
  effort: low
  tasks:
    permission: {provider: local, model: guard, effort: off}
shell:
  read_only: false
  yolo: true
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Shell.ReadOnlyEnabled() || !cfg.Shell.Yolo {
		t.Fatalf("shell = %+v", cfg.Shell)
	}
	if p, ok := cfg.Task("permission"); !ok || p.Effort != "off" {
		t.Fatalf("permission task = %+v, %v", p, ok)
	}
	if _, ok := cfg.Task("planning"); ok {
		t.Fatal("unset task reported")
	}
	if c := cfg.ChatModel(); c.Effort != "low" {
		t.Fatalf("chat model = %+v", c)
	}
	if d, _ := Parse(nil); !d.Shell.ReadOnlyEnabled() || d.Shell.Yolo {
		t.Fatal("defaults: read_only should be on, yolo off")
	}
}

func TestCompactionSettings(t *testing.T) {
	cfg, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Agent.Compaction
	if !c.AutoOn() || c.Threshold != 0.8 || c.KeepTurns != 2 || c.MaxSummaryTokens != 4096 {
		t.Fatalf("defaults %+v", c)
	}
	cfg, err = Parse([]byte("agent:\n  compaction:\n    auto: false\n    threshold: 0.5\n    keep_turns: 4\n    max_summary_tokens: 0\n  tasks:\n    compaction: {provider: \"\", model: \"\"}\n"))
	if err != nil {
		t.Fatal(err)
	}
	c = cfg.Agent.Compaction
	if c.AutoOn() || c.Threshold != 0.5 || c.KeepTurns != 4 || c.MaxSummaryTokens != 0 {
		t.Fatalf("parsed %+v", c)
	}
	if _, ok := cfg.Task("compaction"); ok {
		t.Fatal("empty compaction task counts as set")
	}
}

func TestLSPSettings(t *testing.T) {
	cfg, err := Parse([]byte("lsp:\n  wait_timeout: 5s\n  severity: error\n  servers:\n" +
		"    - name: zls\n      command: zls\n      languages: {zig: [.zig, .zon]}\n      root_markers: [build.zig]\n      init_options: {enable_snippets: false}\n" +
		"    - {name: clangd, enabled: false}\n"))
	if err != nil {
		t.Fatal(err)
	}
	l := cfg.LSP
	if !l.IsEnabled() || l.WaitTimeout != 5*time.Second || l.IdleTimeout != 10*time.Minute || l.Severity != "error" || l.MaxLines != 10 {
		t.Fatalf("lsp = %+v", l)
	}
	if len(l.Servers) != 2 || l.Servers[0].Languages["zig"][1] != ".zon" || l.Servers[0].InitOptions["enable_snippets"] != false || l.Servers[1].IsEnabled() {
		t.Fatalf("servers = %+v", l.Servers)
	}
	for _, bad := range []string{
		"lsp: {severity: loud}",
		"lsp: {wait_timeout: -1s}",
		"lsp: {servers: [{command: x, languages: {x: [.x]}}]}",
		"lsp: {servers: [{name: x, languages: {x: [.x]}}]}",
		"lsp: {servers: [{name: x, command: x}]}",
		"lsp: {servers: [{name: x, command: x, languages: {x: [x]}}]}",
		"lsp: {servers: [{name: x, command: x, languages: {x: [.x]}}, {name: x, command: y, languages: {y: [.y]}}]}",
		"lsp: {servers: [{name: x, command: x, languages: {x: [.x]}, extensions: [.x]}]}",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestLSPServerMergesIntoBuiltin(t *testing.T) {
	cfg, err := Parse([]byte("lsp:\n  servers:\n" +
		"    - name: gopls\n      init_options: {staticcheck: true}\n      env: {GOFLAGS: -mod=mod}\n" +
		"    - name: pyright\n      args: []\n" +
		"    - {name: clangd, enabled: false}\n" +
		"    - {name: zls, command: zls, languages: {zig: [.zig]}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]LSPServer{}
	var order []string
	for _, s := range cfg.LSP.Resolved() {
		got[s.Name] = s
		order = append(order, s.Name)
	}
	if want := "gopls pyright zls rust-analyzer basedpyright typescript-language-server"; strings.Join(order, " ") != want {
		t.Fatalf("order %v, want %s", order, want)
	}
	g := got["gopls"]
	if g.Command != "gopls" || len(g.Languages["go"]) != 1 || g.RootMarkers[0] != "go.mod" ||
		g.InitOptions["staticcheck"] != true || g.Env["GOFLAGS"] != "-mod=mod" {
		t.Fatalf("gopls = %+v", g)
	}
	if p := got["pyright"]; p.Command != "pyright-langserver" || p.Args == nil || len(p.Args) != 0 {
		t.Fatalf("pyright = %+v", p)
	}
	// Builtins keep their own values when nothing names them.
	if r := got["rust-analyzer"]; r.Command != "rust-analyzer" {
		t.Fatalf("rust-analyzer = %+v", r)
	}
	// Merging can't make a built-in invalid; a bad extension still fails.
	if _, err := Parse([]byte("lsp: {servers: [{name: gopls, languages: {go: [go]}}]}")); err == nil {
		t.Fatal("bad extension in a built-in override: no error")
	}
}

func TestRepeatCallNudgesAndReadBeforeWrite(t *testing.T) {
	cfg, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Agent.RepeatCallNudges, []int{3, 5, 8}) || !cfg.Agent.ReadBeforeWriteOn() {
		t.Fatalf("defaults: %v %v", cfg.Agent.RepeatCallNudges, cfg.Agent.ReadBeforeWrite)
	}
	cfg, err = Parse([]byte("agent:\n  repeat_call_nudges: []\n  read_before_write: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agent.RepeatCallNudges) != 0 || cfg.Agent.ReadBeforeWriteOn() {
		t.Fatalf("off: %v %v", cfg.Agent.RepeatCallNudges, cfg.Agent.ReadBeforeWriteOn())
	}
	cfg, err = Parse([]byte("agent:\n  repeat_call_nudges: [4]\n"))
	if err != nil || !slices.Equal(cfg.Agent.RepeatCallNudges, []int{4}) {
		t.Fatalf("[4]: %v %v", cfg.Agent.RepeatCallNudges, err)
	}
	if _, err := Parse([]byte("agent:\n  repeat_call_nudges: [1]\n")); err == nil {
		t.Fatal("[1] accepted")
	}
}

func TestLearningFacts(t *testing.T) {
	cfg, err := Parse([]byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	l := cfg.Learning
	if l.Facts != "on" || l.FactsMax != 10 || l.FactsPromoteSessions != 3 || l.FactsRetireSessions != 2 || l.FactsFireRate != 0.4 || l.FactsFireMinSessions != 4 {
		t.Fatalf("defaults: %+v", l)
	}
	// YAML's on and off stay strings here.
	for _, mode := range []string{"on", "off", "propose"} {
		cfg, err := Parse([]byte("learning:\n  facts: " + mode + "\n"))
		if err != nil || cfg.Learning.Facts != mode {
			t.Errorf("%s: %q, %v", mode, cfg.Learning.Facts, err)
		}
	}
	for _, in := range []string{
		"learning:\n  facts: sometimes\n",
		"learning:\n  facts_max: -1\n",
		"learning:\n  facts_promote_sessions: 0\n",
		"learning:\n  facts_fire_rate: 1.5\n",
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}

// The removed max_steps keys fail with a pointer to long_turn_steps.
func TestRemovedMaxSteps(t *testing.T) {
	_, err := Parse([]byte("agent:\n  max_steps: 50\n"))
	if err == nil || !strings.Contains(err.Error(), "long_turn_steps") {
		t.Fatalf("err = %v", err)
	}
}
