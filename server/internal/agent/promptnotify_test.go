package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	flitv1 "github.com/iggy/flit/server/gen/flit/v1"
	"github.com/iggy/flit/server/internal/llm/llmtest"
	"github.com/iggy/flit/server/internal/store"
)

// A prompt left unanswered for notify.prompt_after is posted once; the
// turn still waits for the answer.
func TestPromptWaitingNotifies(t *testing.T) {
	h := newHarness(t)
	after := 20 * time.Millisecond
	h.cfg.Notify.PromptAfter = &after
	var n notes
	h.m.Notify = n.send
	h.llm.Push(shellCall("echo hi"), llmtest.Response{Chunks: llmtest.Text("done")})
	sess := h.create()
	w := h.watch(sess.ID, 0)
	if _, err := h.m.Send(context.Background(), sess.ID, "run it"); err != nil {
		t.Fatal(err)
	}
	req := w.waitFor("prompt", func(ev *flitv1.Event) bool { return ev.GetPromptRequested() != nil }).GetPromptRequested()
	got := n.wait(t, 1)
	if !strings.HasPrefix(got[0].Title, "Waiting for approval: ") || !strings.Contains(got[0].Body, "echo hi") || !got[0].High {
		t.Fatalf("notification %+v", got[0])
	}
	if err := h.m.AnswerPrompt(context.Background(), sess.ID, req.PromptId, Answer{Allow: true, Client: "c"}); err != nil {
		t.Fatal(err)
	}
	w.waitTurnEnd()
	time.Sleep(3 * after)
	n.wait(t, 1)
}

// A prompt answered before notify.prompt_after sends nothing, and 0 turns
// the notification off.
func TestPromptAnsweredOrOffDoesNotNotify(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after time.Duration
	}{{"answered", 200 * time.Millisecond}, {"off", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			after := tc.after
			h.cfg.Notify.PromptAfter = &after
			var n notes
			h.m.Notify = n.send
			h.llm.Push(shellCall("echo hi"), llmtest.Response{Chunks: llmtest.Text("done")})
			sess := h.create()
			w := h.watch(sess.ID, 0)
			if _, err := h.m.Send(context.Background(), sess.ID, "run it"); err != nil {
				t.Fatal(err)
			}
			req := w.waitFor("prompt", func(ev *flitv1.Event) bool { return ev.GetPromptRequested() != nil }).GetPromptRequested()
			if err := h.m.AnswerPrompt(context.Background(), sess.ID, req.PromptId, Answer{Allow: true, Client: "c"}); err != nil {
				t.Fatal(err)
			}
			w.waitTurnEnd()
			time.Sleep(300 * time.Millisecond)
			n.wait(t, 0)
		})
	}
}

func TestPromptWaitingMessageCapsDetail(t *testing.T) {
	m := promptWaitingMessage(store.Session{ID: "ses_1"}, "Run shell command", strings.Repeat("x", 1000))
	if m.Title != "Waiting for approval: ses_1" || len([]rune(m.Body)) > 400 || !strings.HasSuffix(m.Body, "…") {
		t.Fatalf("message %+v", m)
	}
}
