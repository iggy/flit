import 'dart:async';

import 'package:flit/application/flit/flit_chat_notifier.dart';
import 'package:flit/application/flit/flit_fold.dart';
import 'package:flit/application/flit/flit_providers.dart';
import 'package:flit/application/notifications/notification_format.dart';
import 'package:flit/application/notifications/notification_providers.dart';
import 'package:flit/core/platform/notifications.dart';
import 'package:flit/domain/models/flit_event.dart';
import 'package:flit/domain/repositories/flit_repository.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

final class _Repo extends Fake implements FlitRepository {
  final List<StreamController<FlitEvent>> streams =
      <StreamController<FlitEvent>>[];

  void emit(FlitEvent e) {
    for (final s in streams) {
      s.add(e);
    }
  }

  @override
  Stream<FlitEvent> attach(String sessionId, {required int fromSeq}) {
    final c = StreamController<FlitEvent>();
    streams.add(c);
    return c.stream;
  }
}

final class _Notifications implements NotificationService {
  final Map<int, (String, String)> up = <int, (String, String)>{};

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

FlitSafetyCheckFailing _failing(int seq, DateTime? time) =>
    FlitSafetyCheckFailing(
      seq: seq,
      failures: 3,
      errorClass: 'timeout',
      message: 'no answer in 10s',
      time: time,
    );

void main() {
  group('notifySafetyCheckFailing', () {
    final now = DateTime.utc(2026, 12, 19, 12);

    test('notifies for a new, recent event', () {
      expect(notifySafetyCheckFailing(_failing(5, now), 4, now), isTrue);
    });
    test('stays quiet for one already folded', () {
      expect(notifySafetyCheckFailing(_failing(4, now), 4, now), isFalse);
    });
    test('stays quiet when replaying an old log', () {
      final old = now.subtract(const Duration(hours: 1));
      expect(notifySafetyCheckFailing(_failing(5, old), 0, now), isFalse);
      expect(notifySafetyCheckFailing(_failing(5, null), 0, now), isFalse);
    });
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
      final sub = c.listen(flitChatProvider('s'), (_, _) {});
      addTearDown(sub.close);
      return c;
    }

    setUp(() {
      repo = _Repo();
      service = _Notifications();
    });

    test('a live failure notifies with the same words as the chat', () async {
      make();
      await settle();
      final event = _failing(1, DateTime.now());
      repo.emit(event);
      await settle();
      expect(service.up, <int, (String, String)>{
        notificationIdFor('safety-check:s:1'): (
          'Safety check failing',
          notificationBody(safetyCheckFailingText(event)),
        ),
      });
    });

    test('a failure replayed from an old log stays quiet', () async {
      make();
      await settle();
      repo.emit(_failing(1, DateTime.now().subtract(const Duration(hours: 1))));
      await settle();
      expect(service.up, isEmpty);
    });

    test('nothing when notifications are off', () async {
      make(enabled: false);
      await settle();
      repo.emit(_failing(1, DateTime.now()));
      await settle();
      expect(service.up, isEmpty);
    });
  });
}
