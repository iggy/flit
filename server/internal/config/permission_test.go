package config

import (
	"reflect"
	"strings"
	"testing"
)

// permCfg wraps a tasks body (indented under agent.tasks) in a config with
// one provider.
func permCfg(tasks string) string {
	return "providers: [{name: local, base_url: \"http://localhost:8080/v1\"}]\nagent:\n  tasks:\n" + tasks
}

const decisionsBody = `    permission:
      provider: local
      model: jev
      protocol: decisions
      approve_at: 0.9
      block_at: 0.9
`

func TestPermissionDecisionsSettings(t *testing.T) {
	cfg, err := Parse([]byte(permCfg(decisionsBody)))
	if err != nil {
		t.Fatal(err)
	}
	p, ok := cfg.Task("permission")
	if !ok || !p.Decisions() {
		t.Fatalf("permission task = %+v, %v", p, ok)
	}
	if p.Mode != "shadow" || p.Enforce() {
		t.Errorf("mode = %q, enforce = %v; want shadow, false", p.Mode, p.Enforce())
	}
	if a, b := p.Thresholds(); a != 0.9 || b != 0.9 {
		t.Errorf("thresholds = %v, %v", a, b)
	}
	if p.TaskIncluded() {
		t.Error("include_task defaults to false")
	}

	cfg, err = Parse([]byte(permCfg(decisionsBody + "      mode: enforce\n      include_task: true\n")))
	if err != nil {
		t.Fatal(err)
	}
	p = cfg.Agent.Tasks["permission"]
	if p.Mode != "enforce" || !p.Enforce() || !p.TaskIncluded() {
		t.Errorf("enforce config = %+v", p)
	}

	// Different thresholds, and an explicit shadow.
	cfg, err = Parse([]byte(permCfg("    permission: {provider: local, model: m, protocol: decisions, mode: shadow, approve_at: 0.95, block_at: 1}\n")))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := cfg.Agent.Tasks["permission"].Thresholds(); a != 0.95 || b != 1 {
		t.Errorf("thresholds = %v, %v", a, b)
	}
}

func TestPermissionChatTaskUnchanged(t *testing.T) {
	for name, in := range map[string]string{
		"nothing set":     "    permission: {provider: local, model: guard, effort: off}\n",
		"explicit chat":   "    permission: {provider: local, model: guard, protocol: chat, effort: low}\n",
		"no model at all": "    permission: {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := Parse([]byte(permCfg(in)))
			if err != nil {
				t.Fatal(err)
			}
			p := cfg.Agent.Tasks["permission"]
			if p.Decisions() || p.Mode != "" || p.Enforce() || p.TaskIncluded() {
				t.Errorf("chat task picked up decisions settings: %+v", p)
			}
			if a, b := p.Thresholds(); a != 0 || b != 0 {
				t.Errorf("thresholds = %v, %v; want 0, 0", a, b)
			}
		})
	}
}

func TestPermissionValidation(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"unknown protocol": {
			"    permission: {provider: local, model: m, protocol: grpc}\n",
			`agent.tasks.permission.protocol "grpc": want chat or decisions`,
		},
		"unknown mode": {
			"    permission: {provider: local, model: m, protocol: decisions, mode: yolo, approve_at: 0.9, block_at: 0.9}\n",
			`agent.tasks.permission.mode "yolo": want shadow or enforce`,
		},
		"approve_at missing": {
			"    permission: {provider: local, model: m, protocol: decisions, block_at: 0.9}\n",
			"agent.tasks.permission.approve_at is required",
		},
		"block_at missing": {
			"    permission: {provider: local, model: m, protocol: decisions, approve_at: 0.9}\n",
			"agent.tasks.permission.block_at is required",
		},
		"both missing": {
			"    permission: {provider: local, model: m, protocol: decisions}\n",
			"agent.tasks.permission.approve_at is required",
		},
		"approve_at zero": {
			"    permission: {provider: local, model: m, protocol: decisions, approve_at: 0, block_at: 0.9}\n",
			"agent.tasks.permission.approve_at 0 must be above 0 and at most 1",
		},
		"approve_at negative": {
			"    permission: {provider: local, model: m, protocol: decisions, approve_at: -0.5, block_at: 0.9}\n",
			"agent.tasks.permission.approve_at",
		},
		"approve_at over one": {
			"    permission: {provider: local, model: m, protocol: decisions, approve_at: 1.5, block_at: 0.9}\n",
			"agent.tasks.permission.approve_at 1.5 must be above 0 and at most 1",
		},
		"block_at zero": {
			"    permission: {provider: local, model: m, protocol: decisions, approve_at: 0.9, block_at: 0}\n",
			"agent.tasks.permission.block_at 0 must be above 0 and at most 1",
		},
		"block_at over one": {
			"    permission: {provider: local, model: m, protocol: decisions, approve_at: 0.9, block_at: 1.01}\n",
			"agent.tasks.permission.block_at 1.01 must be above 0 and at most 1",
		},
		"approve_at nan": {
			"    permission: {provider: local, model: m, protocol: decisions, approve_at: .nan, block_at: 0.9}\n",
			"agent.tasks.permission.approve_at",
		},
		"effort with decisions": {
			"    permission: {provider: local, model: m, protocol: decisions, effort: off, approve_at: 0.9, block_at: 0.9}\n",
			"agent.tasks.permission.effort",
		},
		"approve_at with chat": {
			"    permission: {provider: local, model: m, approve_at: 0.9}\n",
			"agent.tasks.permission.approve_at needs protocol: decisions",
		},
		"block_at with explicit chat": {
			"    permission: {provider: local, model: m, protocol: chat, block_at: 0.9}\n",
			"agent.tasks.permission.block_at needs protocol: decisions",
		},
		"mode with chat": {
			"    permission: {provider: local, model: m, mode: enforce}\n",
			"agent.tasks.permission.mode needs protocol: decisions",
		},
		"include_task with chat": {
			"    permission: {provider: local, model: m, include_task: true}\n",
			"agent.tasks.permission.include_task needs protocol: decisions",
		},
		"include_task false with chat": {
			"    permission: {provider: local, model: m, include_task: false}\n",
			"agent.tasks.permission.include_task needs protocol: decisions",
		},
		"protocol on chat task": {
			"    chat: {provider: local, model: m, protocol: decisions, approve_at: 0.9, block_at: 0.9}\n",
			"agent.tasks.chat.protocol: only the permission task",
		},
		"mode on cron task": {
			"    cron: {provider: local, model: m, mode: shadow}\n",
			"agent.tasks.cron.mode: only the permission task",
		},
		"approve_at on compaction task": {
			"    compaction: {provider: local, model: m, approve_at: 0.9}\n",
			"agent.tasks.compaction.approve_at: only the permission task",
		},
		"block_at on explore task": {
			"    explore: {provider: local, model: m, block_at: 0.9}\n",
			"agent.tasks.explore.block_at: only the permission task",
		},
		"include_task on build task": {
			"    build: {provider: local, model: m, include_task: true}\n",
			"agent.tasks.build.include_task: only the permission task",
		},
		"unknown key under permission": {
			"    permission: {provider: local, model: m, protocol: decisions, approve_at: 0.9, block_at: 0.9, threshold: 0.9}\n",
			"field threshold not found",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(permCfg(tc.in)))
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestPermissionThresholdBounds(t *testing.T) {
	for name, in := range map[string]string{
		"one is fine":       "{provider: local, model: m, protocol: decisions, approve_at: 1, block_at: 1}",
		"tiny is fine":      "{provider: local, model: m, protocol: decisions, approve_at: 0.001, block_at: 0.001}",
		"enforce is fine":   "{provider: local, model: m, protocol: decisions, mode: enforce, approve_at: 0.9, block_at: 0.8}",
		"explicit shadow":   "{provider: local, model: m, protocol: decisions, mode: shadow, approve_at: 0.9, block_at: 0.9}",
		"include_task true": "{provider: local, model: m, protocol: decisions, include_task: true, approve_at: 0.9, block_at: 0.9}",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(permCfg("    permission: " + in + "\n"))); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestShellDefaultDeny(t *testing.T) {
	d, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Shell.DefaultDenyEnabled() {
		t.Error("default_deny should default to on")
	}
	if d.Shell.DefaultDenyExcept == nil || len(d.Shell.DefaultDenyExcept) != 0 || d.Shell.AlwaysAsk == nil || len(d.Shell.AlwaysAsk) != 0 {
		t.Errorf("defaults: except = %#v, always_ask = %#v; want empty, non-nil", d.Shell.DefaultDenyExcept, d.Shell.AlwaysAsk)
	}
	if !(Shell{}).DefaultDenyEnabled() {
		t.Error("an unset Shell.DefaultDeny means on")
	}

	cfg, err := Parse([]byte("shell:\n  default_deny: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Shell.DefaultDenyEnabled() {
		t.Error("default_deny: false was ignored")
	}

	cfg, err = Parse([]byte("shell:\n  default_deny: true\n  default_deny_except: [find-root, publish]\n  always_ask: [\"docker compose down*\", \"kubectl delete*\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Shell.DefaultDenyEnabled() ||
		!reflect.DeepEqual(cfg.Shell.DefaultDenyExcept, []string{"find-root", "publish"}) ||
		!reflect.DeepEqual(cfg.Shell.AlwaysAsk, []string{"docker compose down*", "kubectl delete*"}) {
		t.Errorf("shell = %+v", cfg.Shell)
	}

	// Excepting entries while the whole list is off is harmless.
	if _, err := Parse([]byte("shell:\n  default_deny: false\n  default_deny_except: [sudo]\n")); err != nil {
		t.Errorf("default_deny: false with default_deny_except: %v", err)
	}
}

func TestShellDefaultDenyExceptIDs(t *testing.T) {
	for _, id := range DefaultDenyIDs {
		if _, err := Parse([]byte("shell:\n  default_deny_except: [" + id + "]\n")); err != nil {
			t.Errorf("known id %q rejected: %v", id, err)
		}
	}
	for _, in := range []string{"[find-roots]", "[sudo, nope]", "[FIND-ROOT]", `[""]`} {
		_, err := Parse([]byte("shell:\n  default_deny_except: " + in + "\n"))
		if err == nil || !strings.Contains(err.Error(), "shell.default_deny_except: unknown id") ||
			!strings.Contains(err.Error(), strings.Join(DefaultDenyIDs, ", ")) {
			t.Errorf("default_deny_except %s: err = %v", in, err)
		}
	}
	if _, err := Parse([]byte("shell:\n  always_ask: [\"  \"]\n")); err == nil {
		t.Error("an empty always_ask pattern was accepted")
	}
	if _, err := Parse([]byte("shell:\n  always_ask_not: []\n")); err == nil {
		t.Error("unknown shell key accepted")
	}
}

// The first-run file mentions the new settings but must not copy the
// built-in lists into anyone's config: later releases extend them.
func TestDefaultFileDoesNotCopyBuiltinLists(t *testing.T) {
	f := DefaultFile()
	for _, id := range DefaultDenyIDs {
		for _, line := range strings.Split(f, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if strings.Contains(line, id) {
				t.Errorf("default file lists built-in id %q outside a comment: %q", id, line)
			}
		}
	}
	cfg, err := Parse([]byte(f))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Shell.DefaultDenyExcept) != 0 || len(cfg.Shell.AlwaysAsk) != 0 || !cfg.Shell.DefaultDenyEnabled() {
		t.Errorf("default file shell = %+v", cfg.Shell)
	}
	if len(cfg.Agent.Tasks) != 0 {
		t.Errorf("default file sets tasks: %+v", cfg.Agent.Tasks)
	}
}
