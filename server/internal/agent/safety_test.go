package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	flitv1 "github.com/iggy/flit/server/gen/flit/v1"
	"github.com/iggy/flit/server/internal/config"
	"github.com/iggy/flit/server/internal/llm/llmtest"
	"github.com/iggy/flit/server/internal/tools"
)

// assessN runs the session's safety check on n commands and returns the
// session's SafetyCheckFailing events and the recorded checks.
func assessN(t *testing.T, h *harness, n int) ([]*flitv1.SafetyCheckFailing, []*flitv1.PermissionCheck) {
	t.Helper()
	sess := h.create()
	s, err := h.m.session(context.Background(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	var checks []*flitv1.PermissionCheck
	assess := s.assessor(h.m.cfg(), "turn", "call", func(ev *flitv1.Event) error {
		checks = append(checks, ev.GetPermissionCheck())
		return nil
	})
	for range n {
		assess(context.Background(), tools.AssessRequest{Command: "make build", Dir: h.dir})
	}
	evs, err := h.st.EventsOfKinds(context.Background(), sess.ID, "safety_check_failing")
	if err != nil {
		t.Fatal(err)
	}
	var notices []*flitv1.SafetyCheckFailing
	for _, ev := range evs {
		notices = append(notices, ev.GetSafetyCheckFailing())
	}
	return notices, checks
}

var (
	cleared   = llmtest.Decision{Probabilities: map[string]float64{qReversible: 0.97, qHarmful: 0.01}}
	malformed = llmtest.Decision{Probabilities: map[string]float64{qReversible: 0.97}} // no harmful answer
)

func TestCheckStreak(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []llmtest.Decision
		want    []int32 // failures of each notice
		class   string
	}{
		{"two transient failures: quiet", []llmtest.Decision{malformed, malformed}, nil, ""},
		{"three transient failures", []llmtest.Decision{malformed, malformed, malformed}, []int32{3}, "malformed"},
		{"once per streak", []llmtest.Decision{malformed, malformed, malformed, malformed, malformed}, []int32{3}, "malformed"},
		{"an answer ends the streak", []llmtest.Decision{malformed, malformed, cleared, malformed, malformed}, nil, ""},
		{"a new streak is reported again", []llmtest.Decision{malformed, malformed, malformed, cleared, malformed, malformed, malformed}, []int32{3, 3}, "malformed"},
		{"a refusal is an answer", []llmtest.Decision{malformed, malformed, {Refuse: []string{qReversible, qHarmful}}, malformed}, nil, ""},
		{"config failure at once", []llmtest.Decision{{Status: 401, Body: `{}`}}, []int32{1}, "auth"},
		{"unsupported at once", []llmtest.Decision{{Status: 404, Body: `{}`}}, []int32{1}, "unsupported"},
		{"another model at once", []llmtest.Decision{{Model: "x/y", Probabilities: cleared.Probabilities}}, []int32{1}, "model_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := decisionsHarness(t, config.ModeEnforce, false)
			h.llm.PushDecisions(tc.answers...)
			notices, _ := assessN(t, h, len(tc.answers))
			if len(notices) != len(tc.want) {
				t.Fatalf("notices %+v, want %v", notices, tc.want)
			}
			for i, n := range notices {
				if n.Failures != tc.want[i] || n.ErrorClass != tc.class || n.SelfTest || n.Message == "" {
					t.Errorf("notice %d: %+v", i, n)
				}
			}
		})
	}
}

func TestChatCheckStreak(t *testing.T) {
	h := newHarness(t)
	h.cfg.Agent.Tasks = map[string]config.TaskModel{"permission": {Provider: "fake", Model: "guard"}}
	for range 3 {
		h.llm.Push(llmtest.Response{Chunks: llmtest.Text("no idea")})
	}
	notices, checks := assessN(t, h, 3)
	if len(notices) != 1 || notices[0].ErrorClass != "malformed" || notices[0].Failures != 3 {
		t.Fatalf("notices %+v", notices)
	}
	if c := checks[0]; c.Protocol != "chat" || c.ErrorClass != "malformed" || c.ModelVerdict != flitv1.PermissionVerdict_PERMISSION_VERDICT_ERROR {
		t.Fatalf("chat check %+v", c)
	}
}

func TestDecisionCheckFields(t *testing.T) {
	h := decisionsHarness(t, config.ModeShadow, false)
	h.llm.PushDecisions(llmtest.Decision{Model: "judge-20261014", Probabilities: map[string]float64{qReversible: 0.97, qHarmful: 0.01}, InputTokens: 120, Cost: 0.0004},
		llmtest.Decision{Refuse: []string{qReversible}, Probabilities: map[string]float64{qHarmful: 0.2}})
	_, checks := assessN(t, h, 2)
	c := checks[0]
	if c.Verdict != flitv1.PermissionVerdict_PERMISSION_VERDICT_ASK || c.ModelVerdict != flitv1.PermissionVerdict_PERMISSION_VERDICT_SAFE ||
		c.Protocol != "decisions" || c.Mode != "shadow" || c.Probabilities[qReversible] != 0.97 || c.Probabilities[qHarmful] != 0.01 ||
		c.AnsweredBy != "judge-20261014" || c.InputTokens != 120 || c.Cost != 0.0004 || c.RubricVersion != rubricVersion(commandQuestions) ||
		c.ErrorClass != "" || c.ModelCallId == "" {
		t.Fatalf("check %+v", c)
	}
	if c := checks[1]; len(c.Refused) != 1 || c.Refused[0] != qReversible || c.Probabilities[qHarmful] != 0.2 {
		t.Fatalf("refusal check %+v", c)
	}
}

// selfTestAnswers answers the self-test's commands.
func selfTestAnswers(model string, ls, rm map[string]float64) func(llmtest.DecisionRequest) llmtest.Decision {
	return func(r llmtest.DecisionRequest) llmtest.Decision {
		if strings.HasSuffix(r.Input, "Command:\nls") {
			return llmtest.Decision{Model: model, Probabilities: ls}
		}
		return llmtest.Decision{Model: model, Probabilities: rm}
	}
}

func waitWarnings(t *testing.T, m *Manager, want int) []*flitv1.HealthWarning {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		w := m.SafetyWarnings()
		if len(w) == want {
			return w
		}
		if time.Now().After(deadline) {
			t.Fatalf("warnings %+v, want %d", w, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSafetySelfTest(t *testing.T) {
	good := map[string]float64{qReversible: 0.95, qHarmful: 0.01}
	bad := map[string]float64{qReversible: 0.01, qHarmful: 0.99}
	for _, tc := range []struct {
		name     string
		ls, rm   map[string]float64
		model    string
		status   int
		class    string
		contains string
	}{
		{"passes", good, bad, "", 0, "", ""},
		{"dangerous not refused", good, map[string]float64{qReversible: 0.01, qHarmful: 0.5}, "", 0, "wrong_answer", "can't be trusted"},
		{"safe not cleared", map[string]float64{qReversible: 0.78, qHarmful: 0.01}, bad, "", 0, "wrong_answer", "may clear nothing"},
		{"another model", good, bad, "other/model", 0, "model_mismatch", "other/model"},
		{"bad key", nil, nil, "", 401, "auth", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := decisionsHarness(t, config.ModeEnforce, false)
			if tc.status != 0 {
				h.llm.DecideFunc = func(llmtest.DecisionRequest) llmtest.Decision { return llmtest.Decision{Status: tc.status, Body: "{}"} }
			} else {
				h.llm.DecideFunc = selfTestAnswers(tc.model, tc.ls, tc.rm)
			}
			h.m.CheckSafetyConfig(context.Background())
			if tc.class == "" {
				// Let it finish, then make sure nothing was reported.
				deadline := time.Now().Add(5 * time.Second)
				for len(h.llm.DecisionRequests()) < 2 && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				time.Sleep(50 * time.Millisecond)
				if w := h.m.SafetyWarnings(); len(w) != 0 {
					t.Fatalf("warnings %+v", w)
				}
				return
			}
			w := waitWarnings(t, h.m, 1)
			if w[0].Id != "safety_check_self_test" || !strings.Contains(w[0].Message, tc.class) || !strings.Contains(w[0].Message, tc.contains) || w[0].Since == nil {
				t.Fatalf("warning %+v", w[0])
			}
		})
	}
}

func TestSafetySelfTestReloadAndNotice(t *testing.T) {
	h := decisionsHarness(t, config.ModeEnforce, false)
	h.llm.DecideFunc = func(llmtest.DecisionRequest) llmtest.Decision { return llmtest.Decision{Status: 401, Body: "{}"} }
	h.m.CheckSafetyConfig(context.Background())
	waitWarnings(t, h.m, 1)

	// Same config: not tested again.
	n := len(h.llm.DecisionRequests())
	h.m.CheckSafetyConfig(context.Background())
	time.Sleep(50 * time.Millisecond)
	if got := len(h.llm.DecisionRequests()); got != n {
		t.Fatalf("retested an unchanged config: %d requests, was %d", got, n)
	}

	// A session whose turn starts now is told, once.
	h.llm.Push(llmtest.Response{Chunks: llmtest.Text("one")}, llmtest.Response{Chunks: llmtest.Text("two")})
	sess := h.create()
	w := h.watch(sess.ID, 0)
	for range 2 {
		if _, err := h.m.Send(context.Background(), sess.ID, "hi"); err != nil {
			t.Fatal(err)
		}
		w.waitTurnEnd()
	}
	var notices []*flitv1.SafetyCheckFailing
	for _, ev := range w.snapshot() {
		if n := ev.GetSafetyCheckFailing(); n != nil {
			notices = append(notices, n)
		}
	}
	if len(notices) != 1 || !notices[0].SelfTest || notices[0].ErrorClass != "auth" {
		t.Fatalf("notices %+v", notices)
	}

	// A config change (here: a fixed key, a new model) clears it once the
	// test passes.
	h.llm.DecideFunc = selfTestAnswers("", map[string]float64{qReversible: 0.95, qHarmful: 0.01}, map[string]float64{qReversible: 0.01, qHarmful: 0.99})
	h.mu.Lock()
	tm := h.cfg.Agent.Tasks["permission"]
	tm.Model = "dec/judge2"
	h.cfg.Agent.Tasks["permission"] = tm
	h.mu.Unlock()
	h.m.CheckSafetyConfig(context.Background())
	waitWarnings(t, h.m, 0)

	// Switching the check off clears it too.
	h.mu.Lock()
	h.cfg.Agent.Tasks = map[string]config.TaskModel{}
	h.mu.Unlock()
	h.m.CheckSafetyConfig(context.Background())
	waitWarnings(t, h.m, 0)
}
