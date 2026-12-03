/// Local notifications for flit approval prompts.
///
/// Two paths share one notification per session (same id), so they replace
/// rather than duplicate each other:
/// - a session's [FlitChatNotifier] (alive once the session was opened)
///   shows the prompt's detail as soon as the event arrives, and clears it
///   once no prompt is left;
/// - [FlitPromptNotifier] polls the session list for sessions waiting on a
///   prompt that no chat notifier follows, so prompts in sessions not open
///   in this app are not missed.
library;

import 'dart:async';

import 'package:flit/application/flit/flit_chat_notifier.dart';
import 'package:flit/application/flit/flit_providers.dart';
import 'package:flit/application/notifications/notification_format.dart';
import 'package:flit/application/notifications/notification_providers.dart';
import 'package:flit/domain/models/flit_event.dart';
import 'package:flit/domain/models/flit_session.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

/// The notification id for session [sessionId]'s waiting prompt.
int flitPromptNotificationId(String sessionId) =>
    notificationIdFor('flit-prompt:$sessionId');

/// Whether prompt [e] is worth a local notification: new to this client
/// (after [lastSeq]) and recent, so replaying an old log on attach stays
/// quiet.
bool notifyPrompt(FlitPromptRequested e, int lastSeq, DateTime now) {
  final at = e.time;
  return e.seq > lastSeq &&
      at != null &&
      now.difference(at) < const Duration(minutes: 2);
}

/// The notification body for prompt [e].
String flitPromptBody(FlitPromptRequested e) {
  final what = e.title.isEmpty ? 'Approval needed' : e.title;
  return notificationBody(e.detail.isEmpty ? what : '$what: ${e.detail}');
}

/// The notification title for a prompt in [title]'s session.
String flitPromptTitle(String title) =>
    title.isEmpty ? 'Approval needed' : 'Approval needed: $title';

/// What a look at the session list changes: sessions to notify about and
/// session ids whose notification to clear.
typedef FlitPromptChanges = ({List<FlitSession> show, List<String> clear});

/// Compares [sessions] with [notified] (session ids this poller has a
/// notification up for). A waiting session nobody notified about, and that
/// [followed] (an open chat notifier) doesn't cover, is shown; a notified
/// session that is no longer waiting is cleared.
FlitPromptChanges flitPromptChanges(
  List<FlitSession> sessions,
  Set<String> notified,
  bool Function(String sessionId) followed,
) {
  final waiting = <String>{
    for (final s in sessions)
      if (s.state == FlitTaskState.waiting) s.id,
  };
  return (
    show: <FlitSession>[
      for (final s in sessions)
        if (s.state == FlitTaskState.waiting &&
            !notified.contains(s.id) &&
            !followed(s.id))
          s,
    ],
    clear: <String>[
      for (final id in notified)
        if (!waiting.contains(id)) id,
    ],
  );
}

/// How often the app looks for sessions waiting on a prompt.
final flitPromptPollIntervalProvider = Provider<Duration>(
  (ref) => const Duration(seconds: 15),
);

/// Polls the session list while notifications are on and a flit server is
/// connected; see the library comment. State: how many notifications it
/// posted.
final flitPromptNotifierProvider = NotifierProvider<FlitPromptNotifier, int>(
  FlitPromptNotifier.new,
);

class FlitPromptNotifier extends Notifier<int> {
  Timer? _timer;
  final Set<String> _notified = <String>{};

  @override
  int build() {
    final enabled = ref.watch(notificationsEnabledProvider);
    final repository = ref.watch(flitRepositoryProvider);
    _stop();
    ref.onDispose(_stop);
    if (!enabled || repository == null) {
      return 0;
    }
    _timer = Timer.periodic(ref.watch(flitPromptPollIntervalProvider), (_) {
      unawaited(check());
    });
    unawaited(check());
    return 0;
  }

  void _stop() {
    _timer?.cancel();
    _timer = null;
    _notified.clear();
  }

  /// Looks once. Errors (server down) are ignored until the next look.
  Future<void> check() async {
    final repository = ref.read(flitRepositoryProvider);
    if (repository == null) {
      return;
    }
    final List<FlitSession> sessions;
    try {
      sessions = await repository.listSessions();
    } on Object {
      return;
    }
    if (!ref.mounted) {
      return;
    }
    final changes = flitPromptChanges(
      sessions,
      _notified,
      (id) => ref.read(flitChatProvider(id).exists),
    );
    final service = ref.read(notificationServiceProvider);
    for (final id in changes.clear) {
      _notified.remove(id);
      await service.cancel(flitPromptNotificationId(id));
    }
    for (final s in changes.show) {
      _notified.add(s.id);
      await service.show(
        id: flitPromptNotificationId(s.id),
        title: flitPromptTitle(s.title),
        body: notificationBody(
          s.status.isEmpty ? 'The agent is waiting for your answer.' : s.status,
        ),
      );
      if (ref.mounted) {
        state++;
      }
    }
  }
}
