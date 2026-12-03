package agent

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	flitv1 "github.com/iggy/flit/server/gen/flit/v1"
	"github.com/iggy/flit/server/internal/config"
	"github.com/iggy/flit/server/internal/llm"
	"github.com/iggy/flit/server/internal/llm/llmtest"
	"google.golang.org/protobuf/proto"
)

// waitClosed waits for ch to close; it fails the test after 10s.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// subagentOf is the agent tool call whose subagent sent req (its task is
// in the first user message).
func subagentOf(req llm.Request) string {
	for _, m := range req.Messages {
		if m.Role == "user" {
			return strings.Fields(m.Content)[0]
		}
	}
	return ""
}

// Two agent calls in one reply run at the same time: both subagents'
// model calls are open together. The second ends first, the model still
// gets the results in call order, and replay equals what was seen live.
func TestSubagentsRunConcurrently(t *testing.T) {
	h := newHarness(t)
	started1, started2 := make(chan struct{}), make(chan struct{})
	release1, release2 := make(chan struct{}), make(chan struct{})
	h.llm.Push(
		llmtest.Response{Chunks: llmtest.ToolCalls(
			[3]string{"ag1", "agent", `{"kind":"explore","task":"ag1 look at one"}`},
			[3]string{"ag2", "agent", `{"kind":"explore","task":"ag2 look at two"}`},
		)},
		// Whichever subagent asks first gets the first of these.
		llmtest.Response{Chunks: llmtest.Text("first report"), Started: started1, Release: release1},
		llmtest.Response{Chunks: llmtest.Text("second report"), Started: started2, Release: release2},
		llmtest.Response{Chunks: llmtest.Text("all done")},
	)
	sess := h.create()
	live := h.watch(sess.ID, 0)
	if _, err := h.m.Send(context.Background(), sess.ID, "study both"); err != nil {
		t.Fatal(err)
	}
	// Both subagents' calls are in flight before either may finish: run one
	// after the other, the second would never start.
	waitClosed(t, started1, "the first subagent's model call")
	waitClosed(t, started2, "the second subagent's model call (subagents ran one after another?)")
	if n := h.llm.Open(); n != 2 {
		t.Fatalf("%d model calls open, want 2", n)
	}
	reqs := h.llm.Requests()
	first, second := subagentOf(reqs[1]), subagentOf(reqs[2])
	if !slices.Equal([]string{first, second}, []string{"ag1", "ag2"}) && !slices.Equal([]string{first, second}, []string{"ag2", "ag1"}) {
		t.Fatalf("subagent requests from %q and %q", first, second)
	}
	report := map[string]string{first: "first report", second: "second report"}
	// Let ag2 end first, so its result is logged before ag1's.
	releaseAg1, releaseAg2 := release1, release2
	if first == "ag2" {
		releaseAg1, releaseAg2 = release2, release1
	}
	close(releaseAg2)
	live.waitFor("ag2 done", func(ev *flitv1.Event) bool { return ev.GetToolCallDone().GetToolCallId() == "ag2" })
	close(releaseAg1)
	if end := live.waitTurnEnd().GetTaskStateChanged(); end.State != flitv1.TaskState_TASK_STATE_DONE {
		t.Fatalf("end %v\n%s", end, dump(live.snapshot()))
	}
	liveEvs := live.stop()

	var doneOrder []string
	for _, ev := range liveEvs {
		if d := ev.GetToolCallDone(); d != nil {
			doneOrder = append(doneOrder, d.ToolCallId)
			if d.Result != report[d.ToolCallId] {
				t.Fatalf("%s result %q, want %q", d.ToolCallId, d.Result, report[d.ToolCallId])
			}
		}
	}
	if !slices.Equal(doneOrder, []string{"ag2", "ag1"}) {
		t.Fatalf("tool results logged in order %v", doneOrder)
	}

	// The model gets the results in call order.
	reqs = h.llm.Requests()
	if len(reqs) != 4 {
		t.Fatalf("%d model calls", len(reqs))
	}
	msgs := reqs[3].Messages
	n := len(msgs)
	if n < 3 || msgs[n-3].Role != "assistant" || len(msgs[n-3].ToolCalls) != 2 ||
		msgs[n-2].ToolCallID != "ag1" || msgs[n-2].Content != report["ag1"] ||
		msgs[n-1].ToolCallID != "ag2" || msgs[n-1].Content != report["ag2"] {
		t.Fatalf("parent context: %+v", msgs)
	}

	// Replay equals live, from the start and from the middle.
	for _, from := range []int64{0, int64(len(liveEvs) / 2)} {
		w := h.watch(sess.ID, from)
		w.waitFor("last event", func(ev *flitv1.Event) bool { return ev.Seq == int64(len(liveEvs)) })
		replayed := w.stop()
		want := liveEvs[max(from, 1)-1:]
		if len(replayed) != len(want) {
			t.Fatalf("from %d: %d events, want %d", from, len(replayed), len(want))
		}
		for i := range want {
			if !proto.Equal(replayed[i], want[i]) {
				t.Fatalf("from %d: event %d differs:\n got %v\nwant %v", from, i, replayed[i], want[i])
			}
		}
	}
}

// Other tool calls keep running one at a time, in order, around a group
// of agent calls.
func TestToolCallsAroundSubagentsStayInOrder(t *testing.T) {
	h := newHarness(t)
	h.llm.Push(
		llmtest.Response{Chunks: llmtest.ToolCalls(
			[3]string{"r1", "list", `{}`},
			[3]string{"ag1", "agent", `{"kind":"explore","task":"ag1 x"}`},
			[3]string{"ag2", "agent", `{"kind":"explore","task":"ag2 y"}`},
			[3]string{"r2", "list", `{}`},
		)},
		llmtest.Response{Chunks: llmtest.Text("report")},
		llmtest.Response{Chunks: llmtest.Text("report")},
		llmtest.Response{Chunks: llmtest.Text("done")},
	)
	sess := h.create()
	w := h.watch(sess.ID, 0)
	if _, err := h.m.Send(context.Background(), sess.ID, "go"); err != nil {
		t.Fatal(err)
	}
	w.waitTurnEnd()
	var order []string
	for _, ev := range w.snapshot() {
		if d := ev.GetToolCallDone(); d != nil {
			order = append(order, d.ToolCallId)
		}
	}
	if len(order) != 4 || order[0] != "r1" || order[3] != "r2" {
		t.Fatalf("tool results in order %v", order)
	}
	msgs := h.llm.Requests()[3].Messages
	var ids []string
	for _, m := range msgs {
		if m.Role == "tool" {
			ids = append(ids, m.ToolCallID)
		}
	}
	if !slices.Equal(ids, []string{"r1", "ag1", "ag2", "r2"}) {
		t.Fatalf("tool messages %v", ids)
	}
}

// An interrupt stops every subagent that is running.
func TestInterruptStopsConcurrentSubagents(t *testing.T) {
	h := newHarness(t)
	started1, started2 := make(chan struct{}), make(chan struct{})
	h.llm.Push(
		llmtest.Response{Chunks: llmtest.ToolCalls(
			[3]string{"ag1", "agent", `{"kind":"explore","task":"ag1 a"}`},
			[3]string{"ag2", "agent", `{"kind":"explore","task":"ag2 b"}`},
		)},
		llmtest.Response{Chunks: llmtest.Text("thinking"), Hang: true, Started: started1},
		llmtest.Response{Chunks: llmtest.Text("thinking"), Hang: true, Started: started2},
	)
	sess := h.create()
	w := h.watch(sess.ID, 0)
	if _, err := h.m.Send(context.Background(), sess.ID, "go"); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, started1, "first subagent")
	waitClosed(t, started2, "second subagent")
	if ok, err := h.m.Interrupt(context.Background(), sess.ID); err != nil || !ok {
		t.Fatalf("Interrupt = %v, %v", ok, err)
	}
	end := w.waitTurnEnd().GetTaskStateChanged()
	if end.State != flitv1.TaskState_TASK_STATE_DONE || end.Reason != "interrupted" {
		t.Fatalf("end = %v\n%s", end, dump(w.snapshot()))
	}
	evs := w.snapshot()
	cancelled := map[string]bool{}
	for _, ev := range evs {
		if d := ev.GetSubagentDone(); d != nil && d.Outcome == flitv1.SubagentOutcome_SUBAGENT_OUTCOME_CANCELLED {
			cancelled[d.ToolCallId] = true
		}
	}
	if !cancelled["ag1"] || !cancelled["ag2"] {
		t.Fatalf("cancelled %v\n%s", cancelled, dump(evs))
	}
	if n := h.llm.Open(); n != 0 {
		t.Fatalf("%d model calls still open", n)
	}
}

// Concurrent build subagents can each wait on a prompt; the turn stays
// waiting until both are answered.
func TestConcurrentSubagentPrompts(t *testing.T) {
	h := newHarness(t)
	h.llm.Push(
		llmtest.Response{Chunks: llmtest.ToolCalls(
			[3]string{"ag1", "agent", `{"kind":"build","task":"ag1 a"}`},
			[3]string{"ag2", "agent", `{"kind":"build","task":"ag2 b"}`},
		)},
		llmtest.Response{Chunks: llmtest.ToolCalls([3]string{"shA", "shell", `{"command":"echo one"}`})},
		llmtest.Response{Chunks: llmtest.ToolCalls([3]string{"shB", "shell", `{"command":"echo two"}`})},
		llmtest.Response{Chunks: llmtest.Text("report")},
		llmtest.Response{Chunks: llmtest.Text("report")},
		llmtest.Response{Chunks: llmtest.Text("done")},
	)
	sess := h.create()
	w := h.watch(sess.ID, 0)
	if _, err := h.m.Send(context.Background(), sess.ID, "go"); err != nil {
		t.Fatal(err)
	}
	var prompts []*flitv1.PromptRequested
	w.waitFor("two prompts", func(ev *flitv1.Event) bool {
		if p := ev.GetPromptRequested(); p != nil {
			prompts = append(prompts, p)
		}
		return len(prompts) == 2
	})
	if err := h.m.AnswerPrompt(context.Background(), sess.ID, prompts[0].PromptId, Answer{Allow: true, Client: "c"}); err != nil {
		t.Fatal(err)
	}
	resolved := w.waitFor("first resolved", func(ev *flitv1.Event) bool {
		return ev.GetPromptResolved().GetPromptId() == prompts[0].PromptId
	})
	// The other prompt is still open: the turn must not report working.
	time.Sleep(100 * time.Millisecond)
	for _, ev := range w.snapshot() {
		if ev.Seq > resolved.Seq && ev.GetTaskStateChanged().GetState() == flitv1.TaskState_TASK_STATE_WORKING {
			t.Fatalf("turn reported working with a prompt open\n%s", dump(w.snapshot()))
		}
	}
	if err := h.m.AnswerPrompt(context.Background(), sess.ID, prompts[1].PromptId, Answer{Allow: true, Client: "c"}); err != nil {
		t.Fatal(err)
	}
	if end := w.waitTurnEnd().GetTaskStateChanged(); end.State != flitv1.TaskState_TASK_STATE_DONE {
		t.Fatalf("end %v\n%s", end, dump(w.snapshot()))
	}
	var outs []string
	for _, ev := range subagentEvents(w.snapshot()) {
		if d := ev.GetToolCallDone(); d != nil {
			outs = append(outs, strings.Fields(d.Result)[0])
		}
	}
	slices.Sort(outs)
	if !slices.Equal(outs, []string{"one", "two"}) {
		t.Fatalf("subagent shell results %q", outs)
	}
}

// A subagent's call ids are only unique within it, so its safety checks
// go among its own events and its prompts name the agent call running it.
func TestSubagentPromptsAndChecksAreScoped(t *testing.T) {
	h := newHarness(t)
	h.cfg.Agent.Tasks = map[string]config.TaskModel{"permission": {Provider: "fake", Model: "guard"}}
	h.llm.Push(
		agentCall("call_0", `{"kind":"build","task":"call_0 work"}`),
		llmtest.Response{Chunks: llmtest.ToolCalls([3]string{"call_0", "shell", `{"command":"echo hi"}`})},
		llmtest.Response{Chunks: llmtest.Text(`{"verdict":"ask","reason":"unsure"}`)},
		llmtest.Response{Chunks: llmtest.Text("report")},
		llmtest.Response{Chunks: llmtest.Text("done")},
	)
	sess := h.create()
	w := h.watch(sess.ID, 0)
	if _, err := h.m.Send(context.Background(), sess.ID, "go"); err != nil {
		t.Fatal(err)
	}
	req := w.waitFor("prompt", func(ev *flitv1.Event) bool { return ev.GetPromptRequested() != nil }).GetPromptRequested()
	if req.ToolCallId != "call_0" || req.SubagentToolCallId != "call_0" {
		t.Fatalf("prompt %v", req)
	}
	if err := h.m.AnswerPrompt(context.Background(), sess.ID, req.PromptId, Answer{Allow: true}); err != nil {
		t.Fatal(err)
	}
	w.waitTurnEnd()
	evs := w.snapshot()
	if c, ok := find(evs, (*flitv1.Event).GetPermissionCheck, notNil); ok {
		t.Fatalf("subagent's safety check logged as the agent's: %v", c)
	}
	var nested *flitv1.PermissionCheck
	for _, ev := range subagentEvents(evs) {
		if c := ev.GetPermissionCheck(); c != nil {
			nested = c
		}
	}
	if nested == nil || nested.ToolCallId != "call_0" || nested.Reason != "unsure" {
		t.Fatalf("nested check %v\n%s", nested, dump(evs))
	}
}
