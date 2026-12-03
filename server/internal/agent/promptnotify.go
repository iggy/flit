package agent

import (
	"context"
	"time"

	"github.com/iggy/flit/server/internal/notify"
	"github.com/iggy/flit/server/internal/store"
)

// notePromptWaiting arranges for a prompt to be posted to ntfy if
// it is still unanswered after notify.prompt_after (read now, so an edited
// config applies to the next prompt). The returned stop must be called
// once the prompt is resolved; nothing is sent after that.
func (s *session) notePromptWaiting(title, detail string) (stop func()) {
	send := s.m.Notify
	delay := s.m.cfg().Notify.PromptDelay()
	if send == nil || delay <= 0 {
		return func() {}
	}
	t := time.AfterFunc(delay, func() {
		send(context.Background(), promptWaitingMessage(s.snapshot(), title, detail))
	})
	return func() { t.Stop() }
}

// maxPromptDetail caps the command line or other detail in the message.
const maxPromptDetail = 300

// promptWaitingMessage is the notification for a prompt left unanswered.
func promptWaitingMessage(info store.Session, title, detail string) notify.Message {
	name := info.Title
	if name == "" {
		name = info.ID
	}
	if title == "" {
		title = "Approval needed"
	}
	body := title + ": still waiting for your answer."
	if detail != "" {
		if r := []rune(detail); len(r) > maxPromptDetail {
			detail = string(r[:maxPromptDetail]) + "…"
		}
		body += "\n\n" + detail
	}
	return notify.Message{
		Title: "Waiting for approval: " + name,
		Body:  body,
		Tags:  []string{"raised_hand"},
		// The turn is stuck until someone answers.
		High: true,
	}
}
