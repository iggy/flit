import 'dart:async';

import 'package:flit/application/flit/flit_providers.dart';
import 'package:flit/domain/models/flit_event.dart';
import 'package:flit/domain/models/flit_health.dart';
import 'package:flit/domain/models/flit_session.dart';
import 'package:flit/domain/repositories/flit_repository.dart';
import 'package:flit/presentation/flit/flit_chat_screen.dart';
import 'package:flit/presentation/flit/flit_health_warnings.dart';
import 'package:flit/presentation/flit/flit_sessions_screen.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

const _message =
    'The shell safety check failed its self-test (timeout): no answer. '
    "You're asked about every command it would rate.";

final class _Repo extends Fake implements FlitRepository {
  _Repo({this.warnings = const <FlitHealthWarning>[]});

  List<FlitHealthWarning> warnings;
  final StreamController<FlitEvent> events =
      StreamController<FlitEvent>.broadcast();

  @override
  Future<List<FlitHealthWarning>> healthWarnings() async => warnings;

  @override
  Future<List<FlitProject>> listProjects() async => const <FlitProject>[
    FlitProject(id: 'scratch', name: 'Scratch'),
  ];

  @override
  Future<List<FlitSession>> listSessions({String? projectId}) async =>
      const <FlitSession>[];

  @override
  Future<FlitSession> getSession(String id) async => const FlitSession(
    id: 's1',
    title: 'Session',
    workingDir: '/src/app',
    provider: 'local',
    model: 'qwen',
    state: FlitTaskState.idle,
    lastSeq: 0,
  );

  @override
  Stream<FlitEvent> attach(String sessionId, {required int fromSeq}) =>
      events.stream;
}

Future<void> _pump(WidgetTester tester, _Repo repo, Widget home) async {
  addTearDown(repo.events.close);
  await tester.pumpWidget(
    ProviderScope(
      overrides: [flitRepositoryProvider.overrideWithValue(repo)],
      child: MaterialApp(home: home),
    ),
  );
  // The first read, then the rebuild it causes.
  await tester.pump();
  await tester.pump();
}

final _warning = FlitHealthWarning(
  id: 'safety_check_self_test',
  message: _message,
  since: DateTime.utc(2026, 12, 19, 8),
);

void main() {
  testWidgets('renders nothing when the server reports nothing', (
    tester,
  ) async {
    await _pump(
      tester,
      _Repo(),
      const Scaffold(body: Column(children: <Widget>[FlitHealthWarnings()])),
    );
    expect(tester.getSize(find.byType(FlitHealthWarnings)), Size.zero);
    expect(find.byIcon(Icons.warning_amber_rounded), findsNothing);
    expect(find.byTooltip('Dismiss'), findsNothing);
  });

  testWidgets('a warning shows its message in error colours', (tester) async {
    await _pump(
      tester,
      _Repo(warnings: <FlitHealthWarning>[_warning]),
      const Scaffold(body: Column(children: <Widget>[FlitHealthWarnings()])),
    );
    expect(find.text(_message), findsOneWidget);
    expect(find.byIcon(Icons.warning_amber_rounded), findsOneWidget);
    final scheme = Theme.of(
      tester.element(find.byType(FlitHealthWarnings)),
    ).colorScheme;
    // The strip's own surface is the outermost Material.
    final strip = tester.widget<Material>(
      find
          .descendant(
            of: find.byType(FlitHealthWarnings),
            matching: find.byType(Material),
          )
          .first,
    );
    expect(strip.color, scheme.errorContainer);
    expect(
      tester.widget<Text>(find.text(_message)).style?.color,
      scheme.onErrorContainer,
    );
  });

  testWidgets('dismissing hides it, and the next read does not bring it back', (
    tester,
  ) async {
    await _pump(
      tester,
      _Repo(warnings: <FlitHealthWarning>[_warning]),
      const Scaffold(body: Column(children: <Widget>[FlitHealthWarnings()])),
    );
    await tester.tap(find.byTooltip('Dismiss'));
    await tester.pump();
    expect(find.text(_message), findsNothing);
    expect(tester.getSize(find.byType(FlitHealthWarnings)), Size.zero);

    await tester.pump(const Duration(seconds: 60));
    await tester.pump();
    expect(find.text(_message), findsNothing);
  });

  testWidgets('the same problem starting again shows again', (tester) async {
    final repo = _Repo(warnings: <FlitHealthWarning>[_warning]);
    await _pump(
      tester,
      repo,
      const Scaffold(body: Column(children: <Widget>[FlitHealthWarnings()])),
    );
    await tester.tap(find.byTooltip('Dismiss'));
    await tester.pump();
    expect(find.text(_message), findsNothing);

    repo.warnings = <FlitHealthWarning>[
      FlitHealthWarning(
        id: _warning.id,
        message: _message,
        since: DateTime.utc(2026, 12, 19, 11),
      ),
    ];
    await tester.pump(const Duration(seconds: 60));
    await tester.pump();
    expect(find.text(_message), findsOneWidget);
  });

  testWidgets('two warnings dismiss separately', (tester) async {
    await _pump(
      tester,
      _Repo(
        warnings: <FlitHealthWarning>[
          const FlitHealthWarning(id: 'one', message: 'First problem.'),
          const FlitHealthWarning(id: 'two', message: 'Second problem.'),
        ],
      ),
      const Scaffold(body: Column(children: <Widget>[FlitHealthWarnings()])),
    );
    expect(find.text('First problem.'), findsOneWidget);
    expect(find.text('Second problem.'), findsOneWidget);
    await tester.tap(find.byTooltip('Dismiss').first);
    await tester.pump();
    expect(find.text('First problem.'), findsNothing);
    expect(find.text('Second problem.'), findsOneWidget);
  });

  testWidgets('the sessions screen shows it above the list', (tester) async {
    tester.view.physicalSize = const Size(400, 800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    await _pump(
      tester,
      _Repo(warnings: <FlitHealthWarning>[_warning]),
      const FlitSessionsScreen(),
    );
    await tester.pumpAndSettle();
    expect(find.text(_message), findsOneWidget);
    expect(
      find.text('No sessions yet. Start one with New session.'),
      findsOneWidget,
    );
    expect(
      tester.getTopLeft(find.text(_message)).dy,
      lessThan(
        tester
            .getTopLeft(
              find.text('No sessions yet. Start one with New session.'),
            )
            .dy,
      ),
    );
    expect(tester.takeException(), isNull);
  });

  testWidgets('the chat screen shows it at the top', (tester) async {
    await _pump(
      tester,
      _Repo(warnings: <FlitHealthWarning>[_warning]),
      const FlitChatScreen(sessionId: 's1'),
    );
    expect(find.text(_message), findsOneWidget);
    expect(find.text('Send a message to start.'), findsOneWidget);
    expect(
      tester.getTopLeft(find.text(_message)).dy,
      lessThan(tester.getTopLeft(find.text('Send a message to start.')).dy),
    );
    expect(tester.takeException(), isNull);
  });
}
