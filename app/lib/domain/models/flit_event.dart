/// Events from a flit session's event log (flit.v1 `Event`), as the app
/// sees them. Every event carries its per-session sequence number; the log
/// has no gaps, so a client resumes by attaching from `lastSeq + 1`.
library;

import 'package:flit/domain/models/background_job.dart';
import 'package:flit/domain/models/flit_session.dart';
import 'package:flit/domain/models/subagent.dart';

/// One entry in a session's event log.
sealed class FlitEvent {
  const FlitEvent({required this.seq, this.time, this.branchId = ''});

  /// Per-session sequence number, starting at 1.
  final int seq;
  final DateTime? time;

  /// The conversation branch it was recorded on; empty is the root branch.
  /// Session-wide events (see [flitSessionWide]) apply on every branch.
  final String branchId;
}

/// Who wrote a message.
enum FlitRole { user, assistant, unknown }

/// A message opened; its text follows as [FlitTextDelta]s.
final class FlitMessageStarted extends FlitEvent {
  const FlitMessageStarted({
    required super.seq,
    required this.messageId,
    required this.role,
    this.provider = '',
    this.model = '',
    super.time,
    super.branchId,
  });

  final String messageId;
  final FlitRole role;

  /// For assistant messages, the model writing it.
  final String provider;
  final String model;
}

final class FlitTextDelta extends FlitEvent {
  const FlitTextDelta({
    required super.seq,
    required this.messageId,
    required this.text,
    super.time,
    super.branchId,
  });

  final String messageId;
  final String text;
}

final class FlitReasoningDelta extends FlitEvent {
  const FlitReasoningDelta({
    required super.seq,
    required this.messageId,
    required this.text,
    super.time,
    super.branchId,
  });

  final String messageId;
  final String text;
}

/// A message closed; [text] is its full text.
final class FlitMessageDone extends FlitEvent {
  const FlitMessageDone({
    required super.seq,
    required this.messageId,
    required this.text,
    required this.reasoning,
    required this.finishReason,
    super.time,
    super.branchId,
  });

  final String messageId;
  final String text;
  final String reasoning;

  /// "stop", "tool_calls", "length", "interrupted", "error", …
  final String finishReason;
}

final class FlitToolCallStarted extends FlitEvent {
  const FlitToolCallStarted({
    required super.seq,
    required this.messageId,
    required this.toolCallId,
    required this.name,
    required this.arguments,
    super.time,
    super.branchId,
  });

  final String messageId;
  final String toolCallId;
  final String name;

  /// The arguments as the JSON text the model produced.
  final String arguments;
}

/// Live output from a running tool.
final class FlitToolOutput extends FlitEvent {
  const FlitToolOutput({
    required super.seq,
    required this.toolCallId,
    required this.text,
    super.time,
    super.branchId,
  });

  final String toolCallId;
  final String text;
}

final class FlitToolCallDone extends FlitEvent {
  const FlitToolCallDone({
    required super.seq,
    required this.toolCallId,
    required this.result,
    required this.isError,
    required this.truncated,
    super.time,
    super.branchId,
  });

  final String toolCallId;

  /// What the model saw, after truncation.
  final String result;
  final bool isError;
  final bool truncated;
}

/// The agent waits for someone to allow or deny something.
final class FlitPromptRequested extends FlitEvent {
  const FlitPromptRequested({
    required super.seq,
    required this.promptId,
    required this.toolCallId,
    required this.title,
    required this.detail,
    this.sessionPatterns = const <String>[],
    this.safetyReason = '',
    super.time,
    super.branchId,
  });

  final String promptId;
  final String toolCallId;
  final String title;
  final String detail;

  /// What "allow for this session" would allow, e.g. `go test *`; empty
  /// when it isn't offered.
  final List<String> sessionPatterns;

  /// Why the server's safety check wants the user to decide; empty when it
  /// didn't run.
  final String safetyReason;
}

/// A prompt was answered (by [client]) or resolved by the server.
final class FlitPromptResolved extends FlitEvent {
  const FlitPromptResolved({
    required super.seq,
    required this.promptId,
    required this.allowed,
    required this.client,
    required this.reason,
    this.forSession = false,
    super.time,
    super.branchId,
  });

  final String promptId;
  final bool allowed;

  /// Allowed for the rest of the session, not just this once.
  final bool forSession;

  /// The answering client's name; empty when the server resolved it.
  final String client;
  final String reason;
}

final class FlitTaskStateChanged extends FlitEvent {
  const FlitTaskStateChanged({
    required super.seq,
    required this.state,
    required this.reason,
    super.time,
    super.branchId,
  });

  final FlitTaskState state;
  final String reason;
}

final class FlitModelChanged extends FlitEvent {
  const FlitModelChanged({
    required super.seq,
    required this.provider,
    required this.model,
    this.effort = '',
    this.contextLength = 0,
    super.time,
    super.branchId,
  });

  final String provider;
  final String model;

  /// Reasoning effort; empty means the model's default.
  final String effort;

  /// The model's context window; 0 if unknown.
  final int contextLength;
}

/// Token use and speed of one model call.
final class FlitUsage extends FlitEvent {
  const FlitUsage({
    required super.seq,
    required this.messageId,
    required this.inputTokens,
    required this.outputTokens,
    this.contextLength = 0,
    this.timeToFirstTokenMs = 0,
    this.promptTokensPerSecond = 0,
    this.generationTokensPerSecond = 0,
    this.timingSource = '',
    this.cachedTokens = 0,
    super.time,
    super.branchId,
  });

  final String messageId;
  final int inputTokens;
  final int outputTokens;

  /// Prompt tokens the server reused from its cache (llama.cpp); part of
  /// [inputTokens].
  final int cachedTokens;

  /// The model's context window; 0 if unknown. Input plus output tokens is
  /// how much of it the call used.
  final int contextLength;
  final int timeToFirstTokenMs;
  final double promptTokensPerSecond;
  final double generationTokensPerSecond;

  /// "llama.cpp" (the server's own timings) or "measured" (timed by flit).
  final String timingSource;
}

enum FlitTodoStatus { pending, inProgress, completed }

/// One entry in the agent's task list.
final class FlitTodo {
  const FlitTodo({required this.content, required this.status});

  final String content;
  final FlitTodoStatus status;

  @override
  bool operator ==(Object other) =>
      other is FlitTodo && other.content == content && other.status == status;

  @override
  int get hashCode => Object.hash(content, status);

  @override
  String toString() => 'FlitTodo(${status.name}: $content)';
}

/// The agent's task list after it changed.
final class FlitTodoUpdated extends FlitEvent {
  const FlitTodoUpdated({
    required super.seq,
    required this.items,
    super.time,
    super.branchId,
  });

  final List<FlitTodo> items;
}

final class FlitTurnError extends FlitEvent {
  const FlitTurnError({
    required super.seq,
    required this.message,
    required this.canContinue,
    super.time,
    super.branchId,
  });

  final String message;

  /// True when sending again may work (e.g. a network blip).
  final bool canContinue;
}

/// An event kind this app version doesn't know. Still advances the seq.
final class FlitUnknownEvent extends FlitEvent {
  const FlitUnknownEvent({required super.seq, super.time, super.branchId});
}

/// Someone rated a turn or a model.
final class FlitFeedback extends FlitEvent {
  const FlitFeedback({
    required super.seq,
    required this.target,
    required this.good,
    this.messageId = '',
    this.provider = '',
    this.model = '',
    this.client = '',
    this.note = '',
    super.time,
    super.branchId,
  });

  final FlitRatingTarget target;
  final bool good;
  final String messageId;
  final String provider;
  final String model;
  final String client;
  final String note;
}

/// The MCP servers enabled for the session changed.
final class FlitMcpServersChanged extends FlitEvent {
  const FlitMcpServersChanged({
    required super.seq,
    required this.enabled,
    super.time,
    super.branchId,
  });

  final List<String> enabled;
}

/// The session moved to another project.
final class FlitSessionMoved extends FlitEvent {
  const FlitSessionMoved({
    required super.seq,
    required this.projectId,
    super.time,
    super.branchId,
  });

  final String projectId;
}

/// Yolo mode was turned on or off: every shell command runs unless a deny
/// rule matches.
final class FlitYoloChanged extends FlitEvent {
  const FlitYoloChanged({
    required super.seq,
    required this.yolo,
    this.client = '',
    super.time,
    super.branchId,
  });

  final bool yolo;
  final String client;
}

/// The session's role was switched ('' = none), effective from the next
/// model call. Earlier messages stay as they were.
final class FlitRoleChanged extends FlitEvent {
  const FlitRoleChanged({
    required super.seq,
    required this.role,
    this.previousRole = '',
    this.client = '',
    super.time,
    super.branchId,
  });

  final String role;
  final String previousRole;
  final String client;
}

/// The safety check's rating of a shell command (flit.v1
/// `PermissionVerdict`).
enum FlitPermissionVerdict {
  /// Runs without asking.
  safe,

  /// The user is asked.
  ask,

  /// Refused.
  block,

  /// The check failed; the user is asked.
  error,
}

/// The server's safety check rated a shell command before it ran.
final class FlitPermissionCheck extends FlitEvent {
  const FlitPermissionCheck({
    required super.seq,
    required this.toolCallId,
    required this.command,
    required this.verdict,
    this.reason = '',
    this.provider = '',
    this.model = '',
    this.protocol = '',
    this.mode = '',
    this.modelVerdict,
    this.probabilities = const <String, double>{},
    this.refused = const <String>[],
    this.errorClass = '',
    this.answeredBy = '',
    this.inputTokens = 0,
    this.cost = 0,
    super.time,
    super.branchId,
  });

  final String toolCallId;
  final String command;

  /// What happened: [FlitPermissionVerdict.safe] ran it, `ask` asked the
  /// user, and so on. In shadow [mode] it is always `ask`; see
  /// [modelVerdict].
  final FlitPermissionVerdict verdict;
  final String reason;
  final String provider;
  final String model;

  /// How the check talked to its model: `chat` (a prompted chat model) or
  /// `decisions` (a decision model). Empty on checks recorded before the
  /// field existed (chat).
  final String protocol;

  /// For decisions: `shadow` (the user is asked whatever the check
  /// concluded) or `enforce`. Empty otherwise.
  final String mode;

  /// What the check itself concluded, which differs from [verdict] in
  /// shadow mode. Null when the server didn't say (older logs).
  final FlitPermissionVerdict? modelVerdict;

  /// For decisions: each question's probability by name (`reversible`,
  /// `harmful`, `serves_task`). Refused questions are missing; see
  /// [refused]. Empty for the chat protocol.
  final Map<String, double> probabilities;

  /// The questions the model refused to answer.
  final List<String> refused;

  /// Why the check failed (`timeout`, `rate_limited`, `http`, ...), or
  /// `model_mismatch` when another model answered. Empty when it got a
  /// usable answer.
  final String errorClass;

  /// The model that answered, as the endpoint named it.
  final String answeredBy;

  /// Input tokens and cost (as the endpoint reported it, 0 if not) over the
  /// check's requests.
  final int inputTokens;
  final double cost;
}

/// The shell safety check isn't working, so the person is asked about every
/// command it would have rated. Sent once per streak of failures, and at the
/// start of a session's first turn while the check's self-test is failing.
final class FlitSafetyCheckFailing extends FlitEvent {
  const FlitSafetyCheckFailing({
    required super.seq,
    this.failures = 0,
    this.errorClass = '',
    this.message = '',
    this.selfTest = false,
    super.time,
    super.branchId,
  });

  /// Failures in a row so far; 0 for a self-test notice.
  final int failures;

  /// The last failure's class (`timeout`, `auth`, ...; `wrong_answer` for the
  /// self-test) and message.
  final String errorClass;
  final String message;

  /// This is the self-test (run when the config loads) failing, not a
  /// streak.
  final bool selfTest;
}

/// A user message sent while a turn was running; it waits for the turn's
/// next step.
final class FlitMessageQueued extends FlitEvent {
  const FlitMessageQueued({
    required super.seq,
    required this.queueId,
    required this.text,
    this.client = '',
    super.time,
    super.branchId,
  });

  final String queueId;
  final String text;
  final String client;
}

/// A queued message was edited, or withdrawn ([cancelled]).
final class FlitQueuedMessageUpdated extends FlitEvent {
  const FlitQueuedMessageUpdated({
    required super.seq,
    required this.queueId,
    this.text = '',
    this.cancelled = false,
    super.time,
    super.branchId,
  });

  final String queueId;
  final String text;
  final bool cancelled;
}

/// A queued message was delivered as user message [messageId].
final class FlitQueuedMessageDelivered extends FlitEvent {
  const FlitQueuedMessageDelivered({
    required super.seq,
    required this.queueId,
    required this.messageId,
    super.time,
    super.branchId,
  });

  final String queueId;
  final String messageId;
}

/// Why a call hasn't started (flit.v1 `ModelWaitReason`): llama.cpp's
/// reasons, or flit's own per-model concurrency limit.
enum FlitWaitReason { slotsBusy, sleeping, loading, concurrencyLimit, unknown }

/// The model server says why the call for [messageId] is waiting.
final class FlitModelCallWaiting extends FlitEvent {
  const FlitModelCallWaiting({
    required super.seq,
    required this.messageId,
    required this.reason,
    this.totalSlots = 0,
    super.time,
    super.branchId,
  });

  final String messageId;
  final FlitWaitReason reason;
  final int totalSlots;
}

/// Someone asked the model to stop thinking and answer now.
final class FlitReasoningEndRequested extends FlitEvent {
  const FlitReasoningEndRequested({
    required super.seq,
    required this.messageId,
    this.client = '',
    super.time,
    super.branchId,
  });

  final String messageId;
  final String client;
}

/// The model kept thinking anyway: it can't be cut short.
final class FlitReasoningEndIgnored extends FlitEvent {
  const FlitReasoningEndIgnored({
    required super.seq,
    required this.messageId,
    super.time,
    super.branchId,
  });

  final String messageId;
}

/// flit started summarizing the older part of the conversation: on its own
/// near the context limit ([auto]), or because someone asked ([client]).
final class FlitCompactionStarted extends FlitEvent {
  const FlitCompactionStarted({
    required super.seq,
    required this.compactionId,
    this.auto = false,
    this.client = '',
    this.tokens = 0,
    this.contextLength = 0,
    this.provider = '',
    this.model = '',
    super.time,
    super.branchId,
  });

  final String compactionId;
  final bool auto;
  final String client;

  /// Context use when it started, and the window (0 if unknown).
  final int tokens;
  final int contextLength;

  /// The model writing the summary.
  final String provider;
  final String model;
}

/// A compaction ended. Unless [error] is set, the model now sees [summary]
/// plus the events after [coveredSeq] instead of the whole log.
final class FlitCompactionDone extends FlitEvent {
  const FlitCompactionDone({
    required super.seq,
    required this.compactionId,
    this.auto = false,
    this.summary = '',
    this.coveredSeq = 0,
    this.tokensBefore = 0,
    this.tokensAfter = 0,
    this.tokensExact = false,
    this.contextLength = 0,
    this.provider = '',
    this.model = '',
    this.keptTurns = 0,
    this.error = '',
    super.time,
    super.branchId,
  });

  final String compactionId;
  final bool auto;
  final String summary;

  /// The last event the summary covers.
  final int coveredSeq;
  final int tokensBefore;
  final int tokensAfter;

  /// Whether the token counts are exact (llama.cpp) or estimates.
  final bool tokensExact;
  final int contextLength;
  final String provider;
  final String model;
  final int keptTurns;

  /// Why it failed; empty when it worked.
  final String error;
}

/// A request to the model for message [messageId] went out (attempt 1, or
/// a retry).
final class FlitModelCallStarted extends FlitEvent {
  const FlitModelCallStarted({
    required super.seq,
    required this.messageId,
    required this.attempt,
    super.time,
    super.branchId,
  });

  final String messageId;
  final int attempt;
}

/// How far the model server has got reading the prompt (llama.cpp).
final class FlitPromptProgress extends FlitEvent {
  const FlitPromptProgress({
    required super.seq,
    required this.messageId,
    required this.processed,
    required this.total,
    this.cached = 0,
    super.time,
    super.branchId,
  });

  final String messageId;
  final int processed;
  final int total;
  final int cached;
}

/// How a model call attempt ended (flit.v1 `ModelCallOutcome`).
enum FlitCallOutcome { ok, stalled, error, cancelled, retried, unknown }

/// A model call attempt ended.
final class FlitModelCallEnded extends FlitEvent {
  const FlitModelCallEnded({
    required super.seq,
    required this.messageId,
    required this.attempt,
    required this.outcome,
    this.phase = '',
    this.willRetry = false,
    super.time,
    super.branchId,
  });

  final String messageId;
  final int attempt;
  final FlitCallOutcome outcome;

  /// Where it stopped, when it didn't end ok, e.g. "processing_prompt".
  final String phase;

  /// Whether the server sends it again.
  final bool willRetry;
}

/// How a branch was made.
enum FlitBranchKind { retry, edit, unknown }

/// A new branch of the conversation: it has its parent's events with
/// seq <= [forkSeq], then its own.
final class FlitBranchCreated extends FlitEvent {
  const FlitBranchCreated({
    required super.seq,
    required this.newBranchId,
    required this.parentBranchId,
    required this.forkSeq,
    required this.kind,
    required this.messageId,
    this.client = '',
    super.time,
    super.branchId,
  });

  final String newBranchId;
  final String parentBranchId;
  final int forkSeq;
  final FlitBranchKind kind;

  /// The user message retried or edited.
  final String messageId;
  final String client;
}

/// The session's active branch changed to [newBranchId].
final class FlitBranchSwitched extends FlitEvent {
  const FlitBranchSwitched({
    required super.seq,
    required this.newBranchId,
    this.client = '',
    super.time,
    super.branchId,
  });

  final String newBranchId;
  final String client;
}

/// Whether [e] is about the session rather than one branch's conversation:
/// state, settings, the queue and branches. These apply on every branch.
bool flitSessionWide(FlitEvent e) => switch (e) {
  FlitTaskStateChanged() ||
  FlitModelChanged() ||
  FlitMcpServersChanged() ||
  FlitSessionMoved() ||
  FlitYoloChanged() ||
  FlitRoleChanged() ||
  FlitMessageQueued() ||
  FlitQueuedMessageUpdated() ||
  FlitQueuedMessageDelivered() ||
  FlitBranchCreated() ||
  FlitBranchSwitched() ||
  FlitJobStarted() ||
  FlitJobOutput() ||
  FlitJobDone() => true,
  _ => false,
};

/// The agent tool call [toolCallId] started a subagent.
final class FlitSubagentStarted extends FlitEvent {
  const FlitSubagentStarted({
    required super.seq,
    required this.toolCallId,
    required this.kind,
    this.provider = '',
    this.model = '',
    this.task = '',
    this.maxSteps = 0,
    super.time,
    super.branchId,
  });

  final String toolCallId;
  final SubagentKind kind;
  final String provider;
  final String model;
  final String task;
  final int maxSteps;
}

/// One event of the subagent run by [toolCallId]: [event] is from its own
/// conversation (it has this event's seq, time and branch).
final class FlitSubagentEvent extends FlitEvent {
  const FlitSubagentEvent({
    required super.seq,
    required this.toolCallId,
    required this.event,
    super.time,
    super.branchId,
  });

  final String toolCallId;
  final FlitEvent event;
}

/// The subagent run by [toolCallId] ended; [report] is what the agent got.
final class FlitSubagentDone extends FlitEvent {
  const FlitSubagentDone({
    required super.seq,
    required this.toolCallId,
    required this.status,
    this.report = '',
    this.error = '',
    this.steps = 0,
    super.time,
    super.branchId,
  });

  final String toolCallId;
  final SubagentStatus status;
  final String report;
  final String error;
  final int steps;
}

/// Shell call [toolCallId] became background job [jobId]: started that
/// way, or moved there after running long ([detached]). Jobs outlive turns,
/// so their events apply on every branch.
final class FlitJobStarted extends FlitEvent {
  const FlitJobStarted({
    required super.seq,
    required this.jobId,
    required this.toolCallId,
    this.command = '',
    this.detached = false,
    super.time,
    super.branchId,
  });

  final String jobId;
  final String toolCallId;
  final String command;
  final bool detached;
}

/// Output of job [jobId] as it arrives.
final class FlitJobOutput extends FlitEvent {
  const FlitJobOutput({
    required super.seq,
    required this.jobId,
    required this.text,
    super.time,
    super.branchId,
  });

  final String jobId;
  final String text;
}

/// Job [jobId] ended.
final class FlitJobDone extends FlitEvent {
  const FlitJobDone({
    required super.seq,
    required this.jobId,
    required this.status,
    this.exitCode = 0,
    this.error = '',
    this.outputTail = '',
    this.duration = Duration.zero,
    this.cancelledBy = '',
    super.time,
    super.branchId,
  });

  final String jobId;
  final BackgroundJobStatus status;
  final int exitCode;
  final String error;

  /// The last few KB of its output.
  final String outputTail;
  final Duration duration;
  final String cancelledBy;
}

/// The agent was told that jobs [jobIds] ended, as user message
/// [messageId] (shown as a notice, not as the person's message). Empty
/// [messageId]: it saw the end itself, no message.
final class FlitJobNoticeDelivered extends FlitEvent {
  const FlitJobNoticeDelivered({
    required super.seq,
    required this.jobIds,
    this.messageId = '',
    super.time,
    super.branchId,
  });

  final List<String> jobIds;
  final String messageId;
}

/// The turn has made [steps] model calls (a multiple of the server's
/// agent.long_turn_steps): it may be working hard, or looping. Nothing was
/// stopped. With [subagentToolCallId] it is the subagent under that agent
/// tool call that has.
final class FlitLongTurn extends FlitEvent {
  const FlitLongTurn({
    required super.seq,
    required this.steps,
    this.subagentToolCallId = '',
    super.time,
    super.branchId,
  });

  final int steps;
  final String subagentToolCallId;

  bool get subagent => subagentToolCallId.isNotEmpty;
}
