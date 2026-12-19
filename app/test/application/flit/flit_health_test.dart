import 'package:flit/application/flit/flit_health.dart';
import 'package:flit/application/flit/flit_providers.dart';
import 'package:flit/core/errors/gateway_error.dart';
import 'package:flit/domain/models/flit_health.dart';
import 'package:flit/domain/repositories/flit_repository.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

final class _Repo extends Fake implements FlitRepository {
  List<FlitHealthWarning> warnings = const <FlitHealthWarning>[];
  bool failing = false;
  int calls = 0;

  @override
  Future<List<FlitHealthWarning>> healthWarnings() async {
    calls++;
    if (failing) {
      throw const GatewayNetworkException('connection reset');
    }
    return warnings;
  }
}

/// Doesn't override healthWarnings, so calling it throws at once, like a
/// repository that can't do it.
final class _Unimplemented extends Fake implements FlitRepository {}

FlitHealthWarning _warning(String id, {DateTime? since}) => FlitHealthWarning(
  id: id,
  message: 'The shell safety check failed its self-test ($id).',
  since: since,
);

ProviderContainer _container(FlitRepository? repo) {
  return ProviderContainer(
    overrides: [flitRepositoryProvider.overrideWithValue(repo)],
  );
}

void main() {
  testWidgets('reads once at start, then every 60 seconds', (tester) async {
    final repo = _Repo()..warnings = <FlitHealthWarning>[_warning('a')];
    final container = _container(repo);
    final sub = container.listen(flitHealthWarningsProvider, (_, _) {});
    expect(container.read(flitHealthWarningsProvider), isEmpty);

    await tester.pump();
    expect(repo.calls, 1);
    expect(container.read(flitHealthWarningsProvider), <FlitHealthWarning>[
      _warning('a'),
    ]);

    await tester.pump(const Duration(seconds: 59));
    expect(repo.calls, 1);

    // The server got well, then something else went wrong.
    repo.warnings = <FlitHealthWarning>[_warning('b')];
    await tester.pump(const Duration(seconds: 1));
    expect(repo.calls, 2);
    expect(container.read(flitHealthWarningsProvider), <FlitHealthWarning>[
      _warning('b'),
    ]);

    repo.warnings = const <FlitHealthWarning>[];
    await tester.pump(const Duration(seconds: 60));
    expect(repo.calls, 3);
    expect(container.read(flitHealthWarningsProvider), isEmpty);

    sub.close();
    container.dispose();
  });

  testWidgets('a failed read is an empty list, not an error', (tester) async {
    final repo = _Repo()..warnings = <FlitHealthWarning>[_warning('a')];
    final container = _container(repo);
    final sub = container.listen(flitHealthWarningsProvider, (_, _) {});
    await tester.pump();
    expect(container.read(flitHealthWarningsProvider), hasLength(1));

    repo.failing = true;
    await tester.pump(const Duration(seconds: 60));
    expect(repo.calls, 2);
    expect(container.read(flitHealthWarningsProvider), isEmpty);

    // And it recovers by itself.
    repo
      ..failing = false
      ..warnings = <FlitHealthWarning>[_warning('a')];
    await tester.pump(const Duration(seconds: 60));
    expect(container.read(flitHealthWarningsProvider), hasLength(1));

    sub.close();
    container.dispose();
  });

  testWidgets('a repository that throws at once gives an empty list', (
    tester,
  ) async {
    final container = _container(_Unimplemented());
    final sub = container.listen(flitHealthWarningsProvider, (_, _) {});
    await tester.pump();
    expect(container.read(flitHealthWarningsProvider), isEmpty);
    sub.close();
    container.dispose();
  });

  testWidgets('no flit connection: empty, and nothing to poll', (tester) async {
    final container = _container(null);
    final sub = container.listen(flitHealthWarningsProvider, (_, _) {});
    await tester.pump(const Duration(seconds: 120));
    expect(container.read(flitHealthWarningsProvider), isEmpty);
    sub.close();
    container.dispose();
  });

  testWidgets('stops polling when nothing shows the warnings', (tester) async {
    final repo = _Repo();
    final container = _container(repo);
    final sub = container.listen(flitHealthWarningsProvider, (_, _) {});
    await tester.pump();
    expect(repo.calls, 1);

    sub.close();
    await tester.pump();
    await tester.pump(const Duration(seconds: 180));
    expect(repo.calls, 1);
    container.dispose();
  });

  group('dismissing', () {
    final since = DateTime.utc(2026, 12, 19, 8);

    testWidgets('hides that warning only', (tester) async {
      final repo = _Repo()
        ..warnings = <FlitHealthWarning>[
          _warning('a', since: since),
          _warning('b', since: since),
        ];
      final container = _container(repo);
      final sub = container.listen(
        flitVisibleHealthWarningsProvider,
        (_, _) {},
      );
      await tester.pump();
      expect(
        container.read(flitVisibleHealthWarningsProvider).map((w) => w.id),
        <String>['a', 'b'],
      );

      container
          .read(flitDismissedHealthWarningsProvider.notifier)
          .dismiss(_warning('a', since: since));
      expect(
        container.read(flitVisibleHealthWarningsProvider).map((w) => w.id),
        <String>['b'],
      );

      // Still gone after the next read.
      await tester.pump(const Duration(seconds: 60));
      expect(
        container.read(flitVisibleHealthWarningsProvider).map((w) => w.id),
        <String>['b'],
      );
      sub.close();
      container.dispose();
    });

    testWidgets('a problem that comes back is new', (tester) async {
      final repo = _Repo()
        ..warnings = <FlitHealthWarning>[_warning('a', since: since)];
      final container = _container(repo);
      final sub = container.listen(
        flitVisibleHealthWarningsProvider,
        (_, _) {},
      );
      await tester.pump();
      container
          .read(flitDismissedHealthWarningsProvider.notifier)
          .dismiss(_warning('a', since: since));
      expect(container.read(flitVisibleHealthWarningsProvider), isEmpty);

      repo.warnings = <FlitHealthWarning>[
        _warning('a', since: since.add(const Duration(hours: 3))),
      ];
      await tester.pump(const Duration(seconds: 60));
      expect(container.read(flitVisibleHealthWarningsProvider), hasLength(1));
      sub.close();
      container.dispose();
    });
  });
}
