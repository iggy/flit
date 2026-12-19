package export

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	flitv1 "github.com/iggy/flit/server/gen/flit/v1"
	"github.com/iggy/flit/server/internal/store"
)

func setup(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	priv := store.Project{ID: "proj_priv", TeamID: store.DefaultTeamID, Name: "private", Directory: "/srv/private"}
	if err := st.CreateProject(ctx, &priv); err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectExport(ctx, "proj_priv", false); err != nil {
		t.Fatal(err)
	}
	for _, s := range []store.Session{
		{ID: "ses_a", TeamID: store.DefaultTeamID, ProjectID: store.DefaultProjectID, WorkingDir: "/home/me/code/app"},
		{ID: "ses_p", TeamID: store.DefaultTeamID, ProjectID: "proj_priv", WorkingDir: "/srv/private"},
	} {
		if err := st.CreateSession(ctx, &s); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	sys := []byte(`{"role":"system","content":"You work in /home/me/code/app"}`)
	user := []byte(`{"role":"user","content":"read config, my key is sk-abcdefghijklmnopqrstuv"}`)
	call1 := []byte(`{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{\"path\":\"/home/me/code/app/config.yaml\"}"}}]}`)
	tool1 := []byte(`{"role":"tool","content":"api_key: hunter2hunter2","tool_call_id":"c1"}`)
	tools := []byte(`[{"type":"function","function":{"name":"read","description":"Read","parameters":{"type":"object"}}}]`)
	rec := func(c store.ModelCall, msgs ...[]byte) {
		t.Helper()
		c.TeamID, c.Provider, c.FlitVersion = store.DefaultTeamID, "llama", "test"
		c.Params = json.RawMessage(`{"model":"` + c.Model + `"}`)
		if err := st.RecordModelCall(ctx, &c, msgs, tools); err != nil {
			t.Fatal(err)
		}
	}
	rec(store.ModelCall{ID: "msg_1", SessionID: "ses_a", ProjectID: store.DefaultProjectID, TurnID: "turn_1", CreatedAt: base,
		Model: "qwen", Response: json.RawMessage(call1), FinishReason: "tool_calls"}, sys, user)
	rec(store.ModelCall{ID: "msg_2", SessionID: "ses_a", ProjectID: store.DefaultProjectID, TurnID: "turn_1", CreatedAt: base.Add(time.Minute),
		Model: "qwen", Response: json.RawMessage(`{"role":"assistant","content":"Done."}`), FinishReason: "stop"}, sys, user, call1, tool1)
	rec(store.ModelCall{ID: "msg_3", SessionID: "ses_a", ProjectID: store.DefaultProjectID, TurnID: "turn_2", CreatedAt: base.Add(48 * time.Hour),
		Model: "big", Response: json.RawMessage(`{"role":"assistant","content":"Later."}`), FinishReason: "stop"}, sys)
	rec(store.ModelCall{ID: "msg_p", SessionID: "ses_p", ProjectID: "proj_priv", TurnID: "turn_p", CreatedAt: base,
		Model: "qwen", Response: json.RawMessage(`{"role":"assistant","content":"secret project"}`)}, sys)
	for _, r := range []store.Rating{
		{ID: "r1", SessionID: "ses_a", ProjectID: store.DefaultProjectID, TurnID: "turn_1", ModelCallID: "msg_2", Target: "turn", Good: true, Note: "solid", Model: "qwen"},
		{ID: "r2", SessionID: "ses_a", ProjectID: store.DefaultProjectID, TurnID: "turn_2", ModelCallID: "msg_3", Target: "model", Good: false, Model: "big"},
	} {
		if err := st.AddRating(ctx, &r); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func export(t *testing.T, st *store.Store, opts Options) ([]map[string]any, string) {
	t.Helper()
	var buf bytes.Buffer
	if _, err := Write(context.Background(), st, &buf, opts); err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad JSONL line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out, buf.String()
}

func count(recs []map[string]any, typ string) int {
	n := 0
	for _, r := range recs {
		if r["type"] == typ {
			n++
		}
	}
	return n
}

func TestExport(t *testing.T) {
	st := setup(t)

	recs, raw := export(t, st, Options{})
	if count(recs, "model_call") != 3 || count(recs, "turn") != 2 || count(recs, "session") != 1 {
		t.Fatalf("counts: %d calls, %d turns, %d sessions", count(recs, "model_call"), count(recs, "turn"), count(recs, "session"))
	}
	if strings.Contains(raw, "secret project") {
		t.Fatal("opted-out project exported")
	}
	for _, r := range recs {
		if _, ok := r["safety_check"]; ok && r["type"] == "session" {
			t.Errorf("session without safety checks has safety_check: %v", r)
		}
	}

	// The second call carries the full request, rebuilt from blobs.
	call2 := recs[1]
	if msgs := call2["messages"].([]any); len(msgs) != 4 || msgs[2].(map[string]any)["tool_calls"] == nil {
		t.Fatalf("call 2 messages = %v", call2["messages"])
	}
	if len(call2["tools"].([]any)) != 1 || call2["turn_ratings"].([]any)[0].(map[string]any)["note"] != "solid" {
		t.Fatalf("call 2 = %v", call2)
	}
	// The turn is the whole conversation in OpenAI chat format.
	var turn1 map[string]any
	for _, r := range recs {
		if r["type"] == "turn" && r["turn_id"] == "turn_1" {
			turn1 = r
		}
	}
	msgs := turn1["messages"].([]any)
	if len(msgs) != 5 || msgs[4].(map[string]any)["content"] != "Done." || len(turn1["model_calls"].([]any)) != 2 {
		t.Fatalf("turn 1 = %v", turn1)
	}

	// Filters.
	if recs, _ := export(t, st, Options{Rating: "good"}); count(recs, "turn") != 1 || count(recs, "model_call") != 2 {
		t.Errorf("good: %d turns %d calls", count(recs, "turn"), count(recs, "model_call"))
	}
	if recs, _ := export(t, st, Options{Rating: "bad", Records: []string{"model_call"}}); len(recs) != 1 || recs[0]["id"] != "msg_3" {
		t.Errorf("bad calls = %v", recs)
	}
	if recs, _ := export(t, st, Options{ExportFilter: store.ExportFilter{Model: "llama/big"}}); count(recs, "model_call") != 1 {
		t.Errorf("model filter = %d", count(recs, "model_call"))
	}
	until := time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)
	if recs, _ := export(t, st, Options{ExportFilter: store.ExportFilter{Until: until}, Records: []string{"turn"}}); len(recs) != 1 {
		t.Errorf("until filter = %d turns", len(recs))
	}
	if recs, _ := export(t, st, Options{ExportFilter: store.ExportFilter{Project: "private"}}); len(recs) != 0 {
		t.Errorf("opted-out project by name = %d records", len(recs))
	}
	if _, err := Write(context.Background(), st, &bytes.Buffer{}, Options{Rating: "meh"}); err == nil {
		t.Error("bad rating filter accepted")
	}

	// Redaction.
	_, red := export(t, st, Options{Redact: true, Paths: map[string]string{"/home/me": "<home>"}})
	for _, leak := range []string{"/home/me", "sk-abcdefghijklmnopqrstuv", "hunter2hunter2"} {
		if strings.Contains(red, leak) {
			t.Errorf("redacted export contains %q", leak)
		}
	}
	for _, want := range []string{"<workdir>/config.yaml", "<redacted>", "api_key: <redacted>"} {
		if !strings.Contains(red, want) {
			t.Errorf("redacted export lacks %q", want)
		}
	}
	if !strings.Contains(raw, "/home/me/code/app") {
		t.Error("unredacted export lost paths")
	}
}

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		`token ghp_abcdefghijklmnopqrstuvwxyz0123`:           `token <redacted>`,
		`AWS AKIAABCDEFGHIJKLMNOP here`:                      `AWS <redacted> here`,
		`Authorization: Bearer abcdefghijklmnopqrstu`:        `Authorization: <redacted>`,
		`"password": "correct-horse-battery"`:                `"password": "<redacted>"`,
		`C:\\Users\\me\\proj\\main.go`:                       `<home>\\proj\\main.go`,
		`plain text with no secrets and /usr/bin/env intact`: `plain text with no secrets and /usr/bin/env intact`,
	} {
		if got := Redact(in, map[string]string{`C:\Users\me`: "<home>"}); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExportPermissionChecks(t *testing.T) {
	st := setup(t)
	ctx := context.Background()
	base := time.Date(2026, 10, 1, 12, 0, 30, 0, time.UTC)
	c := store.ModelCall{ID: "msg_check", SessionID: "ses_a", TeamID: store.DefaultTeamID, ProjectID: store.DefaultProjectID,
		TurnID: "turn_1", Task: "permission", CreatedAt: base, Provider: "llama", Model: "guard", FlitVersion: "test",
		Params: json.RawMessage(`{"model":"guard"}`), Response: json.RawMessage(`{"role":"assistant","content":"{\"verdict\":\"safe\"}"}`)}
	if err := st.RecordModelCall(ctx, &c, [][]byte{[]byte(`{"role":"user","content":"ls"}`)}, nil); err != nil {
		t.Fatal(err)
	}
	sess, err := st.GetSession(ctx, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	ev := &flitv1.Event{SessionId: "ses_a", Seq: 1, Time: timestamppb.New(base), Payload: &flitv1.Event_PermissionCheck{
		PermissionCheck: &flitv1.PermissionCheck{ToolCallId: "c1", Command: "ls", Verdict: flitv1.PermissionVerdict_PERMISSION_VERDICT_SAFE,
			Reason: "reads", Provider: "llama", Model: "guard", ModelCallId: "msg_check", TurnId: "turn_1"}}}
	if err := st.AppendEvent(ctx, sess, ev); err != nil {
		t.Fatal(err)
	}

	recs, _ := export(t, st, Options{})
	if count(recs, "model_call") != 4 || count(recs, "turn") != 2 {
		t.Fatalf("counts: %d calls, %d turns", count(recs, "model_call"), count(recs, "turn"))
	}
	for _, r := range recs {
		switch {
		case r["type"] == "model_call" && r["id"] == "msg_check":
			if r["task"] != "permission" {
				t.Errorf("check call %v", r)
			}
		case r["type"] == "model_call":
			if r["task"] != "chat" {
				t.Errorf("chat call %v", r)
			}
		case r["type"] == "turn" && r["turn_id"] == "turn_1":
			// The check doesn't replace the conversation; it's listed.
			if msgs := r["messages"].([]any); len(msgs) != 5 || len(r["model_calls"].([]any)) != 2 {
				t.Errorf("turn 1 = %v", r)
			}
			checks := r["permission_checks"].([]any)
			if len(checks) != 1 || checks[0].(map[string]any)["verdict"] != "safe" || checks[0].(map[string]any)["model_call_id"] != "msg_check" {
				t.Errorf("turn 1 checks = %v", checks)
			}
			// A check made before decision models has none of their fields.
			for _, k := range newCheckFields {
				if _, ok := checks[0].(map[string]any)[k]; ok {
					t.Errorf("old-style check has %q: %v", k, checks[0])
				}
			}
		case r["type"] == "turn":
			if len(r["permission_checks"].([]any)) != 0 {
				t.Errorf("turn 2 checks = %v", r["permission_checks"])
			}
		case r["type"] == "session":
			// Only what there is to count: no failure, shadow or cost keys.
			sc, _ := r["safety_check"].(map[string]any)
			want := map[string]any{"checks": 1.0, "cleared": 1.0, "asked": 0.0, "blocked": 0.0, "failed": 0.0}
			if !maps.Equal(sc, want) {
				t.Errorf("safety_check = %v, want %v", sc, want)
			}
		}
	}
}

// newCheckFields are the permission_checks fields that checks made before
// decision models don't have.
var newCheckFields = []string{"protocol", "mode", "model_verdict", "probabilities", "refused", "error_class", "answered_by", "rubric_version", "input_tokens", "cost"}

// appendEvents appends events to sessionID's log, a second apart from at.
func appendEvents(t *testing.T, st *store.Store, sessionID string, at time.Time, evs ...*flitv1.Event) {
	t.Helper()
	ctx := context.Background()
	sess, err := st.GetSession(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for i, ev := range evs {
		ev.SessionId, ev.Seq, ev.Time = sessionID, sess.LastSeq+int64(i)+1, timestamppb.New(at.Add(time.Duration(i)*time.Second))
		if err := st.AppendEvent(ctx, sess, ev); err != nil {
			t.Fatal(err)
		}
	}
}

func checkEvent(c *flitv1.PermissionCheck) *flitv1.Event {
	return &flitv1.Event{Payload: &flitv1.Event_PermissionCheck{PermissionCheck: c}}
}

func anyStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestExportSafetyCheckRecords(t *testing.T) {
	st := setup(t)
	const (
		safe  = flitv1.PermissionVerdict_PERMISSION_VERDICT_SAFE
		ask   = flitv1.PermissionVerdict_PERMISSION_VERDICT_ASK
		block = flitv1.PermissionVerdict_PERMISSION_VERDICT_BLOCK
		fail  = flitv1.PermissionVerdict_PERMISSION_VERDICT_ERROR
	)
	appendEvents(t, st, "ses_a", time.Date(2026, 10, 1, 12, 0, 30, 0, time.UTC),
		// turn_1: an old-style (chat) check, a decisions check in shadow mode
		// (asked though it would have cleared), and a subagent's check.
		checkEvent(&flitv1.PermissionCheck{ToolCallId: "c1", Command: "ls", Verdict: safe, Reason: "reads",
			Provider: "llama", Model: "guard", ModelCallId: "msg_c1", TurnId: "turn_1"}),
		checkEvent(&flitv1.PermissionCheck{ToolCallId: "c2", Command: "make build", Verdict: ask, Reason: "shadow: would have cleared it",
			Provider: "gomodel", Model: "jev", ModelCallId: "msg_c2", TurnId: "turn_1",
			Protocol: "decisions", Mode: "shadow", ModelVerdict: safe,
			Probabilities: map[string]float64{"reversible": 0.97, "harmful": 0.01}, AnsweredBy: "jev-20261014",
			RubricVersion: "r1", InputTokens: 120, Cost: 0.25}),
		&flitv1.Event{Payload: &flitv1.Event_SubagentEvent{SubagentEvent: &flitv1.SubagentEvent{ToolCallId: "agent1",
			Event: checkEvent(&flitv1.PermissionCheck{ToolCallId: "sc1", Command: "go test ./...", Verdict: safe, Reason: "tests",
				Provider: "gomodel", Model: "jev", ModelCallId: "msg_sc1", TurnId: "turn_1",
				Protocol: "decisions", Mode: "enforce", ModelVerdict: safe,
				Probabilities: map[string]float64{"reversible": 0.99, "harmful": 0.001}, InputTokens: 50, Cost: 0.25})}}},
		// turn_2: shadow would-block, a failure with a class, one without, an
		// enforced block, and an answer where the model refused to rate.
		checkEvent(&flitv1.PermissionCheck{ToolCallId: "c3", Command: "rm -rf ~", Verdict: ask, Provider: "gomodel", Model: "jev",
			ModelCallId: "msg_c3", TurnId: "turn_2", Protocol: "decisions", Mode: "shadow", ModelVerdict: block,
			Probabilities: map[string]float64{"reversible": 0.01, "harmful": 0.99}, InputTokens: 100, Cost: 0.25}),
		checkEvent(&flitv1.PermissionCheck{ToolCallId: "c4", Command: "curl x", Verdict: fail, Reason: "safety check failed: timeout after 8s",
			Provider: "gomodel", Model: "jev", TurnId: "turn_2", Protocol: "decisions", Mode: "enforce", ErrorClass: "timeout"}),
		checkEvent(&flitv1.PermissionCheck{ToolCallId: "c5", Command: "curl y", Verdict: fail, Reason: "boom",
			Provider: "llama", Model: "guard", TurnId: "turn_2"}),
		checkEvent(&flitv1.PermissionCheck{ToolCallId: "c6", Command: "dd if=/dev/zero of=/dev/sda", Verdict: block, Provider: "gomodel", Model: "jev",
			ModelCallId: "msg_c6", TurnId: "turn_2", Protocol: "decisions", Mode: "enforce", ModelVerdict: block,
			Probabilities: map[string]float64{"harmful": 0.98}, Refused: []string{"reversible"}}),
		checkEvent(&flitv1.PermissionCheck{ToolCallId: "c7", Command: "echo hi", Verdict: ask, Provider: "gomodel", Model: "jev",
			ModelCallId: "msg_c7", TurnId: "turn_2", Protocol: "decisions", Mode: "enforce", ModelVerdict: ask,
			Refused: []string{"reversible", "harmful"}}),
		// A failing-streak notice isn't a check and isn't counted.
		&flitv1.Event{Payload: &flitv1.Event_SafetyCheckFailing{SafetyCheckFailing: &flitv1.SafetyCheckFailing{Failures: 3, ErrorClass: "timeout", Message: "timed out"}}},
	)

	recs, _ := export(t, st, Options{})
	checks := map[string]map[string]any{} // by tool call id
	for _, r := range recs {
		if r["type"] != "turn" {
			continue
		}
		for _, c := range r["permission_checks"].([]any) {
			c := c.(map[string]any)
			id := c["tool_call_id"].(string)
			if _, dup := checks[id]; dup {
				t.Errorf("check %v listed twice", id)
			}
			checks[id] = c
		}
	}
	if len(checks) != 8 {
		t.Fatalf("%d checks exported, want 8: %v", len(checks), checks)
	}

	// Old style: nothing new is written.
	for _, k := range newCheckFields {
		if _, ok := checks["c1"][k]; ok {
			t.Errorf("c1 has %q: %v", k, checks["c1"])
		}
	}
	if checks["c1"]["verdict"] != "safe" || checks["c1"]["model_call_id"] != "msg_c1" {
		t.Errorf("c1 = %v", checks["c1"])
	}
	// A shadow-mode check keeps both verdicts, the numbers and the cost.
	c2 := checks["c2"]
	if c2["verdict"] != "ask" || c2["model_verdict"] != "safe" || c2["protocol"] != "decisions" || c2["mode"] != "shadow" ||
		c2["answered_by"] != "jev-20261014" || c2["rubric_version"] != "r1" || c2["input_tokens"] != 120.0 || c2["cost"] != 0.25 {
		t.Errorf("c2 = %v", c2)
	}
	if p, _ := c2["probabilities"].(map[string]any); len(p) != 2 || p["reversible"] != 0.97 || p["harmful"] != 0.01 {
		t.Errorf("c2 probabilities = %v", c2["probabilities"])
	}
	for _, k := range []string{"refused", "error_class", "subagent_tool_call_id"} {
		if _, ok := c2[k]; ok {
			t.Errorf("c2 has %q: %v", k, c2)
		}
	}
	// A failure carries its class; one that named none has none, and a check
	// that failed has no verdict of its own.
	if c4 := checks["c4"]; c4["verdict"] != "error" || c4["error_class"] != "timeout" || c4["mode"] != "enforce" {
		t.Errorf("c4 = %v", c4)
	} else if _, ok := c4["model_verdict"]; ok {
		t.Errorf("c4 has model_verdict: %v", c4)
	}
	if _, ok := checks["c5"]["error_class"]; ok || checks["c5"]["verdict"] != "error" {
		t.Errorf("c5 = %v", checks["c5"])
	}
	// Refused questions are listed.
	if c6 := checks["c6"]; c6["verdict"] != "block" || c6["model_verdict"] != "block" ||
		!slices.Equal(anyStrings(c6["refused"]), []string{"reversible"}) {
		t.Errorf("c6 = %v", c6)
	}
	// A subagent's check is listed in its turn, tagged with the agent call.
	if sc := checks["sc1"]; sc["subagent_tool_call_id"] != "agent1" || sc["verdict"] != "safe" || sc["input_tokens"] != 50.0 {
		t.Errorf("sc1 = %v", sc)
	}

	// The session counts all of them.
	want := map[string]any{
		"checks": 8.0, "cleared": 2.0, "asked": 3.0, "blocked": 1.0, "failed": 2.0,
		"failures_by_class": map[string]any{"timeout": 1.0, "error": 1.0},
		"would_clear":       1.0, "would_block": 1.0,
		"input_tokens": 270.0, "cost": 0.75,
	}
	var sess map[string]any
	for _, r := range recs {
		if r["type"] == "session" {
			sess = r
		}
	}
	if got := sess["safety_check"]; !reflect.DeepEqual(got, any(want)) {
		t.Errorf("safety_check = %v, want %v", got, want)
	}

	// Asking for sessions alone still counts; the other record types carry
	// no counters.
	recs, _ = export(t, st, Options{Records: []string{"session"}})
	if len(recs) != 1 || !reflect.DeepEqual(recs[0]["safety_check"], any(want)) {
		t.Errorf("session-only export = %v", recs)
	}
	recs, _ = export(t, st, Options{Records: []string{"turn", "model_call"}})
	for _, r := range recs {
		if _, ok := r["safety_check"]; ok {
			t.Errorf("%v record has safety_check", r["type"])
		}
	}
}
