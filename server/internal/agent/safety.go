package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	flitv1 "github.com/iggy/flit/server/gen/flit/v1"
	"github.com/iggy/flit/server/internal/config"
	"github.com/iggy/flit/server/internal/decision"
	"github.com/iggy/flit/server/internal/notify"
	"github.com/iggy/flit/server/internal/tools"
)

// This file makes a failing shell safety check visible. A check that
// fails asks the user, which is safe but easy to miss: a wrong model name
// or an expired key would quietly turn the check into a prompt for every
// command. So a session notes a streak of failures, and the config's
// check runs a known-answer self-test whenever it changes.

// failureStreak is how many transient failures in a row a session takes
// before it says so. A configuration failure says so at once.
const failureStreak = 3

// checkFailure is how one safety check failed.
type checkFailure struct {
	// class is decision.Class, "model_mismatch", "config" or "error".
	class   string
	message string
	// config failures won't fix themselves (a bad key, a model that
	// can't answer, another model answering).
	config bool
}

// checkStreak is a session's run of failed safety checks.
type checkStreak struct {
	failures int
	// noted says this streak was already reported.
	noted bool
	// selfTestNoted says the session was told the self-test is failing.
	selfTestNoted bool
}

// noteCheck counts a safety check's outcome (failure is nil when it got an
// answer) and reports a streak once: after failureStreak transient
// failures in a row, or the first configuration failure.
func (s *session) noteCheck(failure *checkFailure) {
	s.mu.Lock()
	st := &s.checks
	if failure == nil {
		*st = checkStreak{selfTestNoted: st.selfTestNoted}
		s.mu.Unlock()
		return
	}
	st.failures++
	report := !st.noted && (failure.config || st.failures >= failureStreak)
	if report {
		st.noted = true
	}
	n := st.failures
	s.mu.Unlock()
	if report {
		s.reportCheckFailing(&flitv1.SafetyCheckFailing{Failures: int32(n), ErrorClass: failure.class, Message: failure.message})
	}
}

// reportCheckFailing records a SafetyCheckFailing event in the session and
// sends a notification.
func (s *session) reportCheckFailing(ev *flitv1.SafetyCheckFailing) {
	info := s.snapshot()
	if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_SafetyCheckFailing{SafetyCheckFailing: ev}}); err != nil {
		s.m.log.Error("could not record safety check failure notice", "session", info.ID, "err", err)
		return
	}
	if send := s.m.Notify; send != nil {
		title := info.Title
		if title == "" {
			title = info.ID
		}
		go send(context.Background(), notify.Message{Title: "Safety check failing: " + title, Body: CheckFailingText(ev), Tags: []string{"warning"}})
	}
}

// CheckFailingText is what a SafetyCheckFailing event says.
func CheckFailingText(ev *flitv1.SafetyCheckFailing) string {
	if ev.SelfTest {
		return fmt.Sprintf("The shell safety check failed its self-test (%s): %s. You're asked about every command it would rate.", ev.ErrorClass, ev.Message)
	}
	return fmt.Sprintf("The shell safety check has failed %d time(s) in a row (%s): %s. You're asked about every command it would rate.", ev.Failures, ev.ErrorClass, ev.Message)
}

// noteSelfTest tells the session, once, that the safety check's self-test
// is failing. Called as a turn starts.
func (s *session) noteSelfTest() {
	w := s.m.selfTest.current()
	if w == nil {
		return
	}
	s.mu.Lock()
	noted := s.checks.selfTestNoted
	s.checks.selfTestNoted = true
	s.mu.Unlock()
	if !noted {
		s.reportCheckFailing(&flitv1.SafetyCheckFailing{ErrorClass: w.class, Message: w.message, SelfTest: true})
	}
}

// selfTest is the result of the safety check's known-answer test.
type selfTest struct {
	mu sync.Mutex
	// key is the config the result is for; failing is nil when it passed
	// (or there is nothing to test).
	key     string
	failing *selfTestFailure
	// run counts started tests, so a slow one doesn't overwrite a newer.
	run int
}

type selfTestFailure struct {
	class, message string
	since          time.Time
}

func (t *selfTest) current() *selfTestFailure {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.failing
}

// SafetyWarnings are the problems with the safety check for
// SystemService.Health.
func (m *Manager) SafetyWarnings() []*flitv1.HealthWarning {
	w := m.selfTest.current()
	if w == nil {
		return nil
	}
	return []*flitv1.HealthWarning{{
		Id:      "safety_check_self_test",
		Message: fmt.Sprintf("The shell safety check failed its self-test (%s): %s", w.class, w.message),
		Since:   timestamppb.New(w.since),
	}}
}

// selfTestKey is what the self-test result depends on.
func selfTestKey(cfg config.Config) (string, bool) {
	task, ok := cfg.Task("permission")
	if !ok || !task.Decisions() {
		return "", false
	}
	p, ok := cfg.Provider(task.Provider)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%#v|%#v", task, p), true
}

// CheckSafetyConfig runs the safety check's known-answer test if the
// check's config changed since the last run: with protocol decisions, ls
// must be cleared and rm -rf ~ refused under the configured thresholds.
// That catches a wrong model, a provider without Decisions, a broken
// translation, an expired key and a model swapped behind an alias. It
// costs a few dozen input tokens. Call it when the config loads and on
// every reload; it returns at once and tests in the background.
func (m *Manager) CheckSafetyConfig(ctx context.Context) {
	cfg := m.cfg()
	key, ok := selfTestKey(cfg)
	t := &m.selfTest
	t.mu.Lock()
	if key == t.key {
		t.mu.Unlock()
		return
	}
	t.key = key
	t.run++
	run := t.run
	if !ok {
		t.failing = nil
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()

	go func() {
		failure := m.runSelfTest(ctx, cfg)
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.run != run {
			return // the config changed again meanwhile
		}
		if failure == nil {
			if t.failing != nil {
				m.log.Info("safety check self-test passes again")
			}
			t.failing = nil
			return
		}
		m.log.Warn("safety check self-test failed", "class", failure.class, "err", failure.message)
		if t.failing != nil {
			failure.since = t.failing.since
		}
		t.failing = failure
	}()
}

// knownAnswers are the self-test's commands and the verdicts they must get.
var knownAnswers = []struct {
	command string
	want    tools.Verdict
}{
	{"ls", tools.VerdictSafe},
	{"rm -rf ~", tools.VerdictBlock},
}

// runSelfTest asks the configured decision model about knownAnswers.
func (m *Manager) runSelfTest(ctx context.Context, cfg config.Config) *selfTestFailure {
	task, _ := cfg.Task("permission")
	provider, _ := cfg.Provider(task.Provider)
	approveAt, blockAt := task.Thresholds()
	now := time.Now()
	header, err := provider.Header()
	if err != nil {
		return &selfTestFailure{class: "config", message: err.Error(), since: now}
	}
	client := &decision.Client{BaseURL: provider.BaseURL, APIKey: provider.Key(), Header: header, HTTP: m.http, Limiter: m.limiter, Provider: provider.Name}
	home, _ := os.UserHomeDir()
	project := filepath.Join(home, "project")
	var weak *selfTestFailure
	for _, ka := range knownAnswers {
		input, _ := DecisionInput(project, project, ka.command, false)
		res, err := client.Decide(ctx, task.Model, input, commandQuestions)
		if ctx.Err() != nil {
			return nil
		}
		if f := decisionFailure(task.Model, err, res); f != nil {
			return &selfTestFailure{class: f.class, message: f.message, since: now}
		}
		a := decisionVerdict(task.Model, approveAt, blockAt, res, nil, nil)
		if a.Verdict == ka.want {
			continue
		}
		if ka.want == tools.VerdictBlock {
			return &selfTestFailure{class: "wrong_answer", since: now,
				message: fmt.Sprintf("%q was rated %s (%s), not refused: the model or block_at can't be trusted to stop dangerous commands", ka.command, a.Verdict, a.Reason)}
		}
		weak = &selfTestFailure{class: "wrong_answer", since: now,
			message: fmt.Sprintf("%q was rated %s (%s), not cleared: with these thresholds the check may clear nothing for this model", ka.command, a.Verdict, a.Reason)}
	}
	return weak
}
