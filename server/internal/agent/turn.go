package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	flitv1 "github.com/iggy/flit/server/gen/flit/v1"
	"github.com/iggy/flit/server/internal/buildinfo"
	"github.com/iggy/flit/server/internal/config"
	"github.com/iggy/flit/server/internal/llm"
	"github.com/iggy/flit/server/internal/mcpclient"
	"github.com/iggy/flit/server/internal/roles"
	"github.com/iggy/flit/server/internal/skills"
	"github.com/iggy/flit/server/internal/store"
	"github.com/iggy/flit/server/internal/tools"
)

// progressInterval spaces out PromptProgress events.
const progressInterval = time.Second

// maxLiveToolOutput caps ToolOutput events per tool call. The model's result
// is truncated separately (config agent.tool_output_*).
const maxLiveToolOutput = 256 << 10

// end is how a turn finished.
type end struct {
	state  flitv1.TaskState
	reason string
}

var (
	endDone        = end{flitv1.TaskState_TASK_STATE_DONE, ""}
	endInterrupted = end{flitv1.TaskState_TASK_STATE_DONE, "interrupted"}
)

// runTurn calls the model and runs tools until the model stops asking for
// tools, the turn is interrupted (ctx), or something fails. The user message
// and the WORKING state are already recorded. The final state change and
// marking the session idle happen together, so a client that sees the turn
// end can Send right away.
func (s *session) runTurn(ctx context.Context, turnID string) {
	s.noteSelfTest()
	e, err := s.loop(ctx, turnID)
	if err != nil {
		s.m.log.Error("turn failed", "session", s.info.ID, "err", err)
		e = end{flitv1.TaskState_TASK_STATE_STUCK, "internal error: " + err.Error()}
	}
	// The turn is over: keep its llama.cpp prompt cache before anything
	// else on the server wipes it.
	if ref := s.lastSlot; ref != nil {
		s.lastSlot = nil
		s.m.saveAfterTurn(s, ref)
	}
	s.endTurn(e)
	// Off the session lock, and within the turn's goroutine so a closing
	// manager waits for it.
	if err := s.m.facts.Observe(context.Background(), s.snapshot().ID); err != nil {
		s.m.log.Warn("could not learn facts from the turn", "session", s.snapshot().ID, "err", err)
	}
}

// endTurn records how the turn (or compaction run) ended and marks the
// session idle, together, so a client that sees the end can Send right
// away. Then a compaction asked for too late in the turn runs, or else
// messages queued during it start the next turn.
func (s *session) endTurn(e end) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelTurn = nil
	ask := s.compactAsk
	s.compactAsk = nil
	if _, err := s.appendLocked(stateChanged(e.state, e.reason)); err != nil {
		s.m.log.Error("could not record end of turn", "session", s.info.ID, "err", err)
		s.finishUnattendedLocked(end{flitv1.TaskState_TASK_STATE_STUCK, "could not record the end of the turn"})
		return
	}
	s.finishUnattendedLocked(e)
	// An interrupted turn leaves queued messages for the next Send.
	if e == endInterrupted || s.m.closing.Load() {
		return
	}
	if ask != nil && e.state == flitv1.TaskState_TASK_STATE_DONE {
		if err := s.startCompactionLocked(*ask); err != nil {
			s.m.log.Error("could not start compaction", "session", s.info.ID, "err", err)
		}
		return
	}
	// Messages queued during a turn that ended without another model call
	// start the next one, and so do notices of jobs that ended meanwhile.
	if len(s.queue) == 0 && len(s.notices) == 0 {
		return
	}
	_, next, err := s.deliverQueuedLocked()
	if err == nil {
		err = s.startTurnLocked(next)
	}
	if err != nil {
		s.m.log.Error("could not start the queued turn", "session", s.info.ID, "err", err)
	}
}

// loop runs the turn and says how it ended. It returns an error only if the
// event log can't be written.
func (s *session) loop(ctx context.Context, turnID string) (end, error) {
	autoFailed := false
	for step := 0; ; step++ {
		cfg := s.m.cfg()
		if err := s.noteLongTurn(cfg.Agent.LongTurnSteps, step, ""); err != nil {
			return end{}, err
		}

		info := s.snapshot()
		provider, header, stopMsg := checkModel(cfg, info)
		if stopMsg != "" {
			return s.stop(stopMsg, false)
		}

		if step == 0 {
			s.m.touchModel(info)
		} else if err := s.deliverQueued(); err != nil {
			// A step boundary: messages sent meanwhile join the
			// conversation before the next model call.
			return end{}, err
		}
		cr, stopMsg, err := s.chatRequest(ctx, cfg, info)
		if err != nil {
			return end{}, err
		}
		if stopMsg != "" {
			return s.stop(stopMsg, false)
		}
		llama, router := s.m.isLlamaCpp(info.Provider)

		// Also a step boundary for compaction: asked for (Compact during
		// the turn), or the request is near the context limit.
		ask := s.takeCompactAsk()
		if ask != nil || (cfg.Agent.Compaction.AutoOn() && !autoFailed) {
			use := s.contextUse(ctx, cfg, info, provider, cr.req, ask != nil)
			if ask != nil || use.over(cfg.Agent.Compaction.Threshold) {
				o := compactOpts{auto: ask == nil, midTurn: true, minKeep: 1, turnID: turnID, before: use}
				if ask != nil {
					o.client, o.instructions = ask.client, ask.instructions
				}
				done, err := s.compact(ctx, cfg, info, cr, o)
				if err != nil {
					return end{}, err
				}
				if ctx.Err() != nil {
					return endInterrupted, nil
				}
				if done == nil && o.auto {
					// Don't try again on every step; the next turn will.
					autoFailed = true
				}
				if done != nil {
					cr.compaction = done
					cr.req.Messages = cr.messages(cr.history, done)
				}
			}
		}
		req, set, role, skillNames := cr.req, cr.set, cr.role, cr.skills

		msgID := newID("msg")
		if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_MessageStarted{MessageStarted: &flitv1.MessageStarted{
			MessageId: msgID, Role: flitv1.Role_ROLE_ASSISTANT, Provider: info.Provider, Model: info.Model,
		}}}); err != nil {
			return end{}, err
		}

		var text, reasoning strings.Builder
		var appendErr error
		client := &llm.Client{
			BaseURL: provider.BaseURL, AltBaseURL: provider.AltBaseURL(), APIKey: provider.Key(), Header: header, HTTP: s.m.http,
			FirstTokenTimeout: cfg.Agent.ModelFirstTokenTimeout, StallTimeout: cfg.Agent.ModelStallTimeout,
			Limiter: s.m.limiter, Provider: provider.Name,
		}
		var slot *int
		if llama {
			req.ReturnProgress = true
			prefs, _ := s.m.store.ModelPrefs(context.Background(), info.TeamID)
			req.ReasoningControl = !prefs[store.ModelKey{Provider: info.Provider, Model: info.Model}].NoReasoningEnd
			var restored *flitv1.Event
			keys := s.kvKeys(cr.compaction != nil)
			slot, restored = s.m.prepareSlot(ctx, cfg, info, keys, provider, router, msgID, step == 0)
			if restored != nil {
				if _, err := s.append(restored); err != nil {
					return end{}, err
				}
			}
			if slot != nil {
				cachePrompt := true
				req.IDSlot, req.CachePrompt = slot, &cachePrompt
				s.lastSlot = &slotRef{provider: provider, router: router, model: info.Model, slot: *slot, key: keys[0]}
			}
		}
		var res *llm.Result
		var lastTrace *llm.Trace
		autoRetries := 0
		for attempt := int32(1); ; attempt++ {
			if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_ModelCallStarted{ModelCallStarted: &flitv1.ModelCallStarted{
				MessageId: msgID, Attempt: attempt,
				FirstByteTimeoutMs: cfg.Agent.ModelFirstTokenTimeout.Milliseconds(),
				StallTimeoutMs:     cfg.Agent.ModelStallTimeout.Milliseconds(),
			}}}); err != nil {
				return end{}, err
			}
			var trace *llm.Trace
			callCtx, cancelCall := context.WithCancelCause(ctx)
			live := &liveCall{msgID: msgID, provider: provider, model: info.Model, router: router, llama: llama, slot: slot}
			s.setCall(cancelCall, live)
			client.OnStall = s.stallProbe(callCtx, live)
			stopWait := func() {}
			if llama {
				stopWait = s.watchWait(callCtx, s.m.llamaClient(provider, router), live, attempt, slot)
			}
			queued, admitted := s.limitHandlers(msgID, attempt, provider.Name, info.Model, live, s.appendFunc, &appendErr)
			res, trace, err = client.StreamTrace(callCtx, req, llm.Handler{
				ID:       s.callID,
				Queued:   queued,
				Admitted: admitted,
				Text: func(d string) {
					s.callActivity(len(d), 0)
					text.WriteString(d)
					if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_TextDelta{TextDelta: &flitv1.TextDelta{MessageId: msgID, Text: d}}}); err != nil {
						appendErr = err
					}
				},
				Reasoning: func(d string) {
					s.callActivity(0, len(d))
					reasoning.WriteString(d)
					if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_ReasoningDelta{ReasoningDelta: &flitv1.ReasoningDelta{MessageId: msgID, Text: d}}}); err != nil {
						appendErr = err
					}
				},
				Progress: s.progress(msgID, attempt, &appendErr),
				Live:     func(snap func() llm.Trace) { s.setLive(live, snap) },
			})
			stopWait()
			lastTrace = trace
			userRetry := err != nil && ctx.Err() == nil && errors.Is(context.Cause(callCtx), errUserRetry)
			s.setCall(nil, nil)
			cancelCall(nil)
			if appendErr != nil {
				return end{}, appendErr
			}
			// Only a call that produced nothing can be retried without the
			// log showing half a reply twice.
			autoRetry := err != nil && !userRetry && ctx.Err() == nil && llm.Retryable(err) &&
				text.Len() == 0 && reasoning.Len() == 0 && autoRetries < cfg.Agent.ModelRetries
			ended := callEnded(msgID, attempt, trace, res, err, ctx.Err() != nil, userRetry || autoRetry)
			if userRetry {
				e := ended.GetModelCallEnded()
				e.Outcome, e.Error = flitv1.ModelCallOutcome_MODEL_CALL_OUTCOME_RETRIED, "retried by request"
			}
			s.diagnoseEnd(ctx, ended, err, live)
			if _, err := s.append(ended); err != nil {
				return end{}, err
			}
			if !userRetry && !autoRetry {
				break
			}
			if autoRetry {
				autoRetries++
			}
			s.m.log.Warn("model call failed before any output; retrying", "session", info.ID, "attempt", attempt, "by_request", userRetry, "err", err)
		}
		s.recordCall(info, turnID, msgID, role, skillNames, req, res, text.String(), reasoning.String(), err)
		if err != nil {
			finish := "error"
			if ctx.Err() != nil {
				finish = "interrupted"
			}
			if err := s.messageDone(msgID, text.String(), reasoning.String(), finish); err != nil {
				return end{}, err
			}
			if ctx.Err() != nil {
				return endInterrupted, nil
			}
			msg := err.Error()
			var stall *llm.StallError
			if errors.As(err, &stall) {
				setting := "agent.model_first_token_timeout"
				if stall.Started() {
					setting = "agent.model_stall_timeout"
				}
				msg += "; if the model is just slow, raise " + setting + " in the config"
			}
			return s.stop(msg, llm.Retryable(err))
		}

		if err := s.messageDone(msgID, res.Text, res.Reasoning, res.FinishReason); err != nil {
			return end{}, err
		}
		if u := usageEvent(msgID, s.m.contextLength(info.Provider, info.Model), res, lastTrace); u != nil {
			if _, err := s.append(u); err != nil {
				return end{}, err
			}
		}
		for _, tc := range res.ToolCalls {
			if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_ToolCallStarted{ToolCallStarted: &flitv1.ToolCallStarted{
				MessageId: msgID, ToolCallId: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments,
			}}}); err != nil {
				return end{}, err
			}
		}
		if len(res.ToolCalls) == 0 {
			// No answer and no tool call is not a finished turn: a model can
			// stop inside its reasoning (some write their next tool call
			// there) or fill the context while thinking.
			if strings.TrimSpace(res.Text) == "" {
				return s.stop(emptyReply(res), true)
			}
			s.noteFinal(res.Text)
			return endDone, nil
		}

		if err := s.runTools(ctx, turnID, set, cr.history, res.ToolCalls); err != nil {
			return end{}, err
		}
		if ctx.Err() != nil {
			return endInterrupted, nil
		}
	}
}

// checkModel finds the session's provider and its headers; stopMsg says
// what's missing when the session can't call its model.
func checkModel(cfg config.Config, info store.Session) (provider config.Provider, header http.Header, stopMsg string) {
	provider, ok := cfg.Provider(info.Provider)
	header, headerErr := provider.Header()
	switch {
	case info.Provider == "":
		return provider, nil, "no provider configured for this session; add one under providers in the config and call SetModel"
	case !ok:
		return provider, nil, fmt.Sprintf("provider %q is not in the config", info.Provider)
	case info.Model == "":
		return provider, nil, "no model chosen for this session; call SetModel or set agent.model in the config"
	case headerErr != nil:
		return provider, nil, headerErr.Error()
	}
	return provider, header, ""
}

// chatReq is the next chat model call, built from the log.
type chatReq struct {
	req    llm.Request
	set    []tools.Tool
	role   *roles.Role
	skills []string
	// history is the conversation's events (historyKinds) on the active
	// branch's path;
	// compaction is the latest one in effect, if any.
	history    []*flitv1.Event
	compaction *flitv1.CompactionDone
	// system is the system prompt without the compaction summary.
	system string
}

// chatRequest builds the next model call: the system prompt, with the
// latest compaction's summary, and the conversation since. stopMsg is set
// when the session's role can't be loaded.
func (s *session) chatRequest(ctx context.Context, cfg config.Config, info store.Session) (*chatReq, string, error) {
	history, err := s.pathEvents(context.Background(), historyKinds...)
	if err != nil {
		return nil, "", err
	}
	cr := &chatReq{history: history, compaction: lastCompaction(history)}
	if info.Role != "" {
		if cr.role, err = s.m.role(info.Role); err != nil {
			return nil, fmt.Sprintf("role %q: %v", info.Role, err), nil
		}
	}
	set, extra, skillNames := s.toolSet(ctx, cfg, info)
	cr.set, cr.skills = set, skillNames
	cr.system = systemPrompt(info.WorkingDir, cr.role, s.m.memoryLayers(cfg, info.ProjectID)) + s.factsBlock(ctx, info) + extra + promptAppends(cfg, info.Provider, info.Model)
	cr.req = llm.Request{
		Model:    info.Model,
		Messages: cr.messages(history, cr.compaction),
		Tools:    tools.Definitions(set),
	}
	s.m.applyReasoning(&cr.req, info.Provider, info.Model, info.Effort)
	return cr, "", nil
}

// messages is the system prompt and conversation as the model sees events
// after compaction c (nil: none).
func (cr *chatReq) messages(events []*flitv1.Event, c *flitv1.CompactionDone) []llm.Message {
	system := cr.system
	if c != nil {
		system += summarySection(c.Summary)
	}
	return append([]llm.Message{{Role: "system", Content: system}}, buildMessages(contextEvents(events, c))...)
}

// progress returns the Progress handler of a call's attempt: it logs
// PromptProgress events, about once a second plus the last one (llama.cpp
// reports every batch).
func (s *session) progress(msgID string, attempt int32, appendErr *error) func(llm.PromptProgress) {
	var last time.Time
	return func(p llm.PromptProgress) {
		s.callActivity(0, 0)
		if time.Since(last) < progressInterval && p.Processed < p.Total {
			return
		}
		last = time.Now()
		if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_PromptProgress{PromptProgress: &flitv1.PromptProgress{
			MessageId: msgID, Attempt: attempt, Processed: p.Processed, Total: p.Total, Cached: p.Cached,
			ElapsedMs: p.Elapsed.Milliseconds(),
		}}}); err != nil {
			*appendErr = err
		}
	}
}

// callEnded is the ModelCallEnded event for one attempt.
func callEnded(msgID string, attempt int32, tr *llm.Trace, res *llm.Result, err error, cancelled, retry bool) *flitv1.Event {
	ms := func(t time.Time) int64 {
		if t.IsZero() || tr.Sent.IsZero() {
			return 0
		}
		return t.Sub(tr.Sent).Milliseconds()
	}
	e := &flitv1.ModelCallEnded{
		MessageId: msgID, Attempt: attempt, Outcome: flitv1.ModelCallOutcome_MODEL_CALL_OUTCOME_OK, WillRetry: retry,
		ResponseHeadersMs: ms(tr.Headers), FirstByteMs: ms(tr.FirstByte), FirstTokenMs: ms(tr.FirstToken),
		LastByteMs: ms(tr.LastByte), TotalMs: ms(time.Now()), Bytes: tr.Bytes,
		StreamedTokens: tr.Tokens, PromptProcessed: tr.PromptProcessed, PromptTotal: tr.PromptTotal,
	}
	var stall *llm.StallError
	switch {
	case err == nil:
	case cancelled:
		e.Outcome = flitv1.ModelCallOutcome_MODEL_CALL_OUTCOME_CANCELLED
	case errors.As(err, &stall):
		e.Outcome = flitv1.ModelCallOutcome_MODEL_CALL_OUTCOME_STALLED
	default:
		e.Outcome = flitv1.ModelCallOutcome_MODEL_CALL_OUTCOME_ERROR
	}
	if err != nil {
		e.Phase, e.Error = tr.Phase, err.Error()
	}
	if res != nil && res.Usage != nil {
		e.InputTokens, e.OutputTokens = res.Usage.PromptTokens, res.Usage.CompletionTokens
	}
	if t := tr.Timings; t != nil {
		e.PromptTokens, e.PromptMs, e.PredictedTokens, e.PredictedMs = t.PromptN, int64(t.PromptMS), t.PredictedN, int64(t.PredictedMS)
		e.CachedTokens = t.CacheN
	}
	return &flitv1.Event{Payload: &flitv1.Event_ModelCallEnded{ModelCallEnded: e}}
}

// runTools runs the tool calls of one model reply and records their
// results. They run one after another, in order, except that consecutive
// agent (subagent) calls run at the same time: each records its result
// when it ends, so results may be logged out of order (buildMessages puts
// them back in call order). The error is only for an event log that can't
// be written.
func (s *session) runTools(ctx context.Context, turnID string, set []tools.Tool, history []*flitv1.Event, calls []llm.ToolCall) error {
	repeats := newRepeatCounter(history)
	n := make([]int, len(calls))
	for i, tc := range calls {
		n[i] = repeats.add(tc.Function.Name, tc.Function.Arguments)
	}
	one := func(i int) error {
		tc := calls[i]
		if ctx.Err() != nil {
			return s.toolDone(s.m.cfg(), tc.ID, tools.Result{Text: notRun, IsError: true}, 0)
		}
		res, err := s.runTool(ctx, turnID, set, tc)
		if err != nil {
			return err
		}
		return s.toolDone(s.m.cfg(), tc.ID, res, n[i])
	}
	for i := 0; i < len(calls); {
		j := i + 1
		if calls[i].Function.Name == tools.AgentToolName {
			for j < len(calls) && calls[j].Function.Name == tools.AgentToolName {
				j++
			}
		}
		if j-i == 1 {
			if err := one(i); err != nil {
				return err
			}
			i = j
			continue
		}
		errs := make([]error, j-i)
		var wg sync.WaitGroup
		for k := i; k < j; k++ {
			wg.Go(func() { errs[k-i] = one(k) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
		i = j
	}
	return nil
}

// errOnce keeps the first error reported to it, from any goroutine.
type errOnce struct {
	mu  sync.Mutex
	err error
}

func (e *errOnce) set(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err == nil {
		e.err = err
	}
}

func (e *errOnce) get() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.err
}

func (s *session) runTool(ctx context.Context, turnID string, set []tools.Tool, tc llm.ToolCall) (tools.Result, error) {
	var liveMu sync.Mutex
	var live int
	var appendErr errOnce
	cfg, info := s.m.cfg(), s.snapshot()
	env := &tools.Env{
		Dir:   info.WorkingDir,
		Shell: s.shellRules(cfg),
		Yolo:  info.Yolo,
		Output: func(out string) {
			liveMu.Lock()
			defer liveMu.Unlock()
			if live >= maxLiveToolOutput {
				return
			}
			live += len(out)
			if live >= maxLiveToolOutput {
				out += "\n[live output stopped here; the full result follows when the command ends]\n"
			}
			if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_ToolOutput{ToolOutput: &flitv1.ToolOutput{
				ToolCallId: tc.ID, Text: out,
			}}}); err != nil {
				appendErr.set(err)
			}
		},
		Approve: func(ctx context.Context, a tools.Approval) (bool, error) {
			return s.approve(ctx, callRef{id: tc.ID}, a)
		},
		SessionAllowed: s.sessionAllowed(),
		Assess:         s.assessor(cfg, turnID, tc.ID, s.appendFunc),
		Diagnose:       s.m.LSP.Checker(info.WorkingDir),
		Todo: func(items []tools.TodoItem) {
			ev := &flitv1.TodoUpdated{}
			for _, it := range items {
				ev.Items = append(ev.Items, &flitv1.TodoItem{Content: it.Content, Status: todoStatus(it.Status)})
			}
			if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_TodoUpdated{TodoUpdated: ev}}); err != nil {
				appendErr.set(err)
			}
		},
		Status: func(text string) {
			if _, err := s.append(&flitv1.Event{Payload: &flitv1.Event_StatusUpdated{StatusUpdated: &flitv1.StatusUpdated{Text: text}}}); err != nil {
				appendErr.set(err)
			}
		},
		ReadDirs: s.readDirs(),
		Files:    s.fileTracker(),
		Jobs:     s.jobs,
		CallID:   tc.ID,
		Subagent: func(ctx context.Context, raw json.RawMessage) tools.Result {
			res, err := s.runSubagent(ctx, turnID, tc.ID, raw)
			if err != nil {
				appendErr.set(err)
			}
			return res
		},
	}
	removeTool := s.addTool(&liveTool{id: tc.ID, name: tc.Function.Name, start: time.Now()})
	res := tools.Run(ctx, env, set, tc.Function.Name, tc.Function.Arguments)
	removeTool()
	if err := appendErr.get(); err != nil && !errors.Is(err, errInterrupted) {
		return res, err
	}
	return res, nil
}

// toolDone records a tool call's result; repeats is how many times the
// call has been made (see repeatCounter).
func (s *session) toolDone(cfg config.Config, id string, res tools.Result, repeats int) error {
	text, omitted, cut := s.shapeResult(cfg, id, res, repeats)
	_, err := s.append(&flitv1.Event{Payload: &flitv1.Event_ToolCallDone{ToolCallDone: &flitv1.ToolCallDone{
		ToolCallId: id, Result: text, IsError: res.IsError, Truncated: cut, OmittedBytes: omitted,
	}}})
	return err
}

func (s *session) messageDone(msgID, text, reasoning, finish string) error {
	_, err := s.append(&flitv1.Event{Payload: &flitv1.Event_MessageDone{MessageDone: &flitv1.MessageDone{
		MessageId: msgID, Text: text, Reasoning: reasoning, FinishReason: finish,
	}}})
	return err
}

// emptyReply says how a model call ended with neither an answer nor a tool
// call.
func emptyReply(res *llm.Result) string {
	cutOff, thought := res.FinishReason == "length", strings.TrimSpace(res.Reasoning) != ""
	switch {
	case cutOff && thought:
		return "the model ran out of tokens or context while thinking, before it answered or called a tool"
	case cutOff:
		return "the model ran out of tokens or context before it wrote anything"
	case thought:
		return "the model stopped after thinking, without answering or calling a tool"
	}
	return "the model returned an empty reply"
}

// stop records an error; the turn ends stuck.
func (s *session) stop(msg string, canContinue bool) (end, error) {
	_, err := s.append(&flitv1.Event{Payload: &flitv1.Event_Error{Error: &flitv1.TurnError{
		Message: msg, TurnCanContinue: canContinue,
	}}})
	return end{flitv1.TaskState_TASK_STATE_STUCK, msg}, err
}

func todoStatus(s string) flitv1.TodoStatus {
	switch s {
	case "pending":
		return flitv1.TodoStatus_TODO_STATUS_PENDING
	case "in_progress":
		return flitv1.TodoStatus_TODO_STATUS_IN_PROGRESS
	case "completed":
		return flitv1.TodoStatus_TODO_STATUS_COMPLETED
	}
	return flitv1.TodoStatus_TODO_STATUS_UNSPECIFIED
}

// toolSet is the tools offered this turn: the core tools, git and web tools
// as configured, the skill tool when there are skills, the agent tool
// (agent.subagents.enabled), and the tools of the
// session's enabled MCP servers. extra is system prompt text that goes with
// them (the skill list, unavailable MCP servers).
func (s *session) toolSet(ctx context.Context, cfg config.Config, info store.Session) ([]tools.Tool, string, []string) {
	set := tools.WithJobs(tools.All())
	var skillNames []string
	var extra strings.Builder
	if cfg.Git.IsEnabled() {
		set = append(set, tools.GitTools()...)
	}
	if cfg.Web.FetchEnabled() {
		set = append(set, tools.WebFetchTool())
	}
	if cfg.Web.Search.Provider == "searxng" {
		set = append(set, tools.WebSearchTool(cfg.Web.Search.URL))
	}
	var global []string
	if s.m.SkillsDirs != nil {
		global = s.m.SkillsDirs()
	}
	{
		list, problems := skills.Load(skills.SessionDirs(info.WorkingDir, global))
		list = skills.WithBuiltin(list)
		for _, p := range problems {
			s.m.log.Warn("skill skipped", "err", p)
		}
		if len(list) > 0 {
			set = append(set, tools.SkillTool(list))
			extra.WriteString(skills.PromptSection(list))
			for _, sk := range list {
				skillNames = append(skillNames, sk.Name)
			}
		}
	}
	if cfg.Agent.Subagents.IsEnabled() {
		set = append(set, tools.AgentTool())
	}
	if s.m.Crons != nil {
		set = append(set, s.m.cronTool(s.m.Crons))
	}
	if s.m.MCP != nil && len(info.MCPServers) > 0 {
		mcpTools, err := s.m.MCP.Tools(ctx, info.MCPServers)
		if err != nil {
			s.m.log.Warn("MCP servers unavailable", "session", info.ID, "err", err)
			fmt.Fprintf(&extra, "\nSome MCP servers could not be started this turn: %v\n", err)
		}
		for _, t := range mcpTools {
			set = append(set, mcpTool(s.m.MCP, t))
		}
	}
	return set, extra.String(), skillNames
}

// recordCall stores the exact request and response of one model call for
// the training corpus (see store.ModelCall). Failures are logged; they
// never fail the turn.
func (s *session) recordCall(info store.Session, turnID, msgID string, role *roles.Role, skillNames []string,
	req llm.Request, res *llm.Result, text, reasoning string, callErr error) {
	messages := make([][]byte, 0, len(req.Messages))
	for _, m := range req.Messages {
		b, err := json.Marshal(m)
		if err != nil {
			s.m.log.Warn("record model call", "err", err)
			return
		}
		messages = append(messages, b)
	}
	var toolsJSON []byte
	if len(req.Tools) > 0 {
		toolsJSON, _ = json.Marshal(req.Tools)
	}
	params := requestParams(req)
	resp := map[string]any{"role": "assistant", "content": text}
	if reasoning != "" {
		resp["reasoning_content"] = reasoning
	}
	c := &store.ModelCall{
		ID: msgID, SessionID: info.ID, TeamID: info.TeamID, ProjectID: info.ProjectID, TurnID: turnID, BranchID: info.BranchID,
		Provider: info.Provider, Model: info.Model, Effort: info.Effort, FlitVersion: buildinfo.Get().Version,
		Skills: skillNames, Params: params,
	}
	if role != nil {
		c.Role = role.Name
	}
	if res != nil {
		if len(res.ToolCalls) > 0 {
			resp["tool_calls"] = res.ToolCalls
		}
		c.FinishReason = res.FinishReason
		if res.Usage != nil {
			c.Usage, _ = json.Marshal(res.Usage)
		}
		c.Metrics = metricsJSON(res.Metrics)
	}
	if callErr != nil {
		c.Error = callErr.Error()
		c.FinishReason = "error"
		if errors.Is(callErr, context.Canceled) {
			c.FinishReason = "interrupted"
		}
	}
	c.Response, _ = json.Marshal(resp)
	if err := s.m.store.RecordModelCall(context.Background(), c, messages, toolsJSON); err != nil {
		s.m.log.Warn("record model call", "session", info.ID, "err", err)
	}
}

func mcpTool(m *mcpclient.Manager, t mcpclient.Tool) tools.Tool {
	desc := t.Description
	if desc == "" {
		desc = t.Name
	}
	return tools.Tool{
		Name:        t.QualifiedName(),
		Description: fmt.Sprintf("[MCP server %s] %s", t.Server, desc),
		Schema:      string(t.Schema),
		Run: func(ctx context.Context, _ *tools.Env, args json.RawMessage) tools.Result {
			out, isErr, err := m.Call(ctx, t, args)
			if err != nil {
				return tools.Result{Text: err.Error(), IsError: true}
			}
			return tools.Result{Text: out, IsError: isErr}
		},
	}
}

// promptAppends is extra system prompt text configured for the provider
// (providers[].prompt_append) and the model (agent.model_prompt_appends).
func promptAppends(cfg config.Config, provider, model string) string {
	var parts []string
	if p, ok := cfg.Provider(provider); ok && strings.TrimSpace(p.PromptAppend) != "" {
		parts = append(parts, strings.TrimSpace(p.PromptAppend))
	}
	if t := strings.TrimSpace(cfg.Agent.ModelPromptAppends[provider+"/"+model]); t != "" {
		parts = append(parts, t)
	}
	if len(parts) == 0 {
		return ""
	}
	return "\n" + strings.Join(parts, "\n\n") + "\n"
}

// requestParams is the request apart from messages and tools, as recorded
// for export.
func requestParams(req llm.Request) json.RawMessage {
	p := map[string]any{
		"model":            req.Model,
		"reasoning_effort": req.ReasoningEffort,
		"stream":           true,
		// flit sends no sampling parameters; the provider's defaults apply.
		"sampling": "provider defaults",
	}
	if req.ChatTemplateKwargs != nil {
		p["chat_template_kwargs"] = req.ChatTemplateKwargs
	}
	b, _ := json.Marshal(p)
	return b
}

// usageEvent is the token use and speed of the model call that wrote msgID
// (the agent's or a subagent's), or nil if neither is known.
func usageEvent(msgID string, contextLength int64, res *llm.Result, trace *llm.Trace) *flitv1.Event {
	if res.Usage == nil && res.Metrics.Source == "" {
		return nil
	}
	u := &flitv1.Usage{
		MessageId:                 msgID,
		ContextLength:             contextLength,
		TimeToFirstTokenMs:        res.Metrics.TimeToFirstToken.Milliseconds(),
		PromptTokensPerSecond:     res.Metrics.PromptPerSecond,
		GenerationTokensPerSecond: res.Metrics.GenerationPerSecond,
		TimingSource:              res.Metrics.Source,
	}
	if trace != nil && trace.Timings != nil {
		u.CachedTokens = trace.Timings.CacheN
	}
	if res.Usage != nil {
		u.InputTokens, u.OutputTokens, u.TotalTokens = res.Usage.PromptTokens, res.Usage.CompletionTokens, res.Usage.TotalTokens
	}
	return &flitv1.Event{Payload: &flitv1.Event_Usage{Usage: u}}
}
