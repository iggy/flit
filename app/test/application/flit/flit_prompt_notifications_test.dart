import 'dart:async';

import 'package:flit/application/flit/flit_chat_notifier.dart';
import 'package:flit/application/flit/flit_prompt_notifications.dart';
import 'package:flit/application/flit/flit_providers.dart';
import 'package:flit/application/notifications/notification_providers.dart';
import 'package:flit/core/platform/notifications.dart';
import 'package:flit/domain/models/flit_event.dart';
import 'package:flit/domain/models/flit_session.dart';
import 'package:flit/domain/repositories/flit_repository.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

FlitSession _session(
  String id,
  FlitTaskState state, {
  String title = '',
  String status = '',
}) => FlitSession(
  id: id,
  title: title,
  workingDir: '/w',
  provider: 'p',
  model: 'm',
  state: state,
  lastSeq: 0,
  status: status,
);

final class _Repo extends Fake implements FlitRepository {
  List<FlitSession> sessions = <FlitSession>[];
  final List<StreamController<FlitEvent>> streams =
      <StreamController<FlitEvent>>[];

  void emit(FlitEvent e) {
    for (final s in streams) {
      s.add(e);
    }
  }

  @override
  Future<List<FlitSession>> listSessions({String? projectId}) async => sessions;

  @override
  Future<FlitSession> getSession(String id) async =>
      _session(id, FlitTaskState.working, title: 'Fix the build');

  @override
  Stream<FlitEvent> attach(String sessionId, {required int fromSeq}) {
    final c = StreamController<FlitEvent>();
    streams.add(c);
    return c.stream;
  }
}

final class _Notifications implements NotificationService {
  final Map<int, (String, String)> up = <int, (String, String)>{};
  int shows = 0;

  @override
  Future<void> initialize() async {}

  @override
  Future<bool> requestPermission() async => true;

  @override
  Future<void> show({
    required int id,
    required String title,
    required String body,
  }) async {
    shows++;
    up[id] = (title, body);
  }

  @override
  Future<void> cancel(int id) async => up.remove(id);

  @override
  bool get isSupported => true;
}

class _On extends NotificationsEnabledNotifier {
  @override
  bool build() => true;
}

class _Off extends NotificationsEnabledNotifier {
  @override
  bool build() => false;
}

Future<void> settle() => Future<void>.delayed(const Duration(milliseconds: 20));

FlitPromptRequested _prompt(int seq, DateTime? time) => FlitPromptRequested(
  seq: seq,
  promptId: 'prm$seq',
  toolCallId: 'c$seq',
  title: 'Run shell command',
  detail: 'rm -rf build',
  time: time,
);

void main() {
  group('notifyPrompt', () {
    final now = DateTime.utc(2026, 12, 3, 9, 38);

    test('notifies for a new, recent prompt', () {
      expect(notifyPrompt(_prompt(5, now), 4, now), isTrue);
    });
    test('stays quiet for one already folded', () {
      expect(notifyPrompt(_prompt(4, now), 4, now), isFalse);
    });
    test('stays quiet when replaying an old log', () {
      final old = now.subtract(const Duration(hours: 1));
      expect(notifyPrompt(_prompt(5, old), 0, now), isFalse);
      expect(notifyPrompt(_prompt(5, null), 0, now), isFalse);
    });
  });

  test('titles and bodies say what is waiting', () {
    expect(flitPromptTitle(''), 'Approval needed');
    expect(flitPromptTitle('Fix it'), 'Approval needed: Fix it');
    expect(flitPromptBody(_prompt(1, null)), 'Run shell command: rm -rf build');
  });

  test('flitPromptChanges shows new waiting sessions and clears the rest', () {
    final changes = flitPromptChanges(
      <FlitSession>[
        _session('new', FlitTaskState.waiting),
        _session('open', FlitTaskState.waiting),
        _session('known', FlitTaskState.waiting),
        _session('busy', FlitTaskState.working),
      ],
      <String>{'known', 'answered'},
      (id) => id == 'open',
    );
    expect(changes.show.map((s) => s.id), <String>['new']);
    expect(changes.clear, <String>['answered']);
  });

  group('chat notifier', () {
    late _Repo repo;
    late _Notifications service;

    ProviderContainer make({bool enabled = true}) {
      final c = ProviderContainer(
        overrides: [
          flitRepositoryProvider.overrideWithValue(repo),
          flitDeviceNameProvider.overrideWithValue('test'),
          flitReconnectDelayProvider.overrideWithValue((_) => Duration.zero),
          notificationServiceProvider.overrideWithValue(service),
          notificationsEnabledProvider.overrideWith(
            enabled ? _On.new : _Off.new,
          ),
        ],
      );
      addTearDown(c.dispose);
      return c;
    }

    setUp(() {
      repo = _Repo();
      service = _Notifications();
    });

    test('a live prompt notifies, and its answer clears it', () async {
      final c = make();
      // The session's title is known before the prompt arrives.
      await c.read(flitSessionProvider('s').future);
      final sub = c.listen(flitChatProvider('s'), (_, _) {});
      addTearDown(sub.close);
      await settle();

      repo.emit(_prompt(1, DateTime.now()));
      await settle();
      expect(service.up, <int, (String, String)>{
        flitPromptNotificationId('s'): (
          'Approval needed: Fix the build',
          'Run shell command: rm -rf build',
        ),
      });

      repo.emit(
        const FlitPromptResolved(
          seq: 2,
          promptId: 'prm1',
          allowed: true,
          client: 'phone',
          reason: '',
        ),
      );
      await settle();
      expect(service.up, isEmpty);
    });

    test('an old prompt replayed on attach stays quiet', () async {
      final c = make();
      final sub = c.listen(flitChatProvider('s'), (_, _) {});
      addTearDown(sub.close);
      await settle();
      repo.emit(_prompt(1, DateTime.now().subtract(const Duration(hours: 1))));
      await settle();
      expect(service.shows, 0);
    });

    test('nothing when notifications are off', () async {
      final c = make(enabled: false);
      final sub = c.listen(flitChatProvider('s'), (_, _) {});
      addTearDown(sub.close);
      await settle();
      repo.emit(_prompt(1, DateTime.now()));
      await settle();
      expect(service.shows, 0);
    });
  });

  test('the poller notifies for waiting sessions nobody follows', () async {
    final repo = _Repo()
      ..sessions = <FlitSession>[
        _session(
          'bg',
          FlitTaskState.waiting,
          title: 'Nightly',
          status: 'needs to run make',
        ),
        _session('idle', FlitTaskState.done),
      ];
    final service = _Notifications();
    final c = ProviderContainer(
      overrides: [
        flitRepositoryProvider.overrideWithValue(repo),
        notificationServiceProvider.overrideWithValue(service),
        notificationsEnabledProvider.overrideWith(_On.new),
        flitPromptPollIntervalProvider.overrideWithValue(
          const Duration(hours: 1),
        ),
      ],
    );
    addTearDown(c.dispose);
    c.read(flitPromptNotifierProvider);
    final notifier = c.read(flitPromptNotifierProvider.notifier);
    await pumpEventQueue();
    expect(service.up, <int, (String, String)>{
      flitPromptNotificationId('bg'): (
        'Approval needed: Nightly',
        'needs to run make',
      ),
    });

    // Still waiting: not again.
    await notifier.check();
    expect(service.shows, 1);

    // Answered elsewhere: taken down.
    repo.sessions = <FlitSession>[_session('bg', FlitTaskState.working)];
    await notifier.check();
    expect(service.up, isEmpty);
    expect(c.read(flitPromptNotifierProvider), 1);
  });
}
