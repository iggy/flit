/// What the flit server says is wrong with itself (SystemService.Health
/// warnings): polled while a screen shows them, and dismissable until the
/// app restarts.
library;

import 'dart:async';

import 'package:flit/application/flit/flit_providers.dart';
import 'package:flit/domain/models/flit_health.dart';
import 'package:flit/domain/repositories/flit_repository.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

/// How often the warnings are read again. Overridden in tests.
final flitHealthPollIntervalProvider = Provider<Duration>(
  (ref) => const Duration(seconds: 60),
);

/// The server's health warnings: read once when first watched, then every
/// [flitHealthPollIntervalProvider]. Empty when there is no flit connection
/// and whenever a read fails (a server that can't be reached has a more
/// pressing banner than this); never an error. Auto-disposed, so nothing is
/// polled while no screen shows them.
final flitHealthWarningsProvider =
    NotifierProvider.autoDispose<
      FlitHealthWarningsNotifier,
      List<FlitHealthWarning>
    >(FlitHealthWarningsNotifier.new);

class FlitHealthWarningsNotifier extends Notifier<List<FlitHealthWarning>> {
  @override
  List<FlitHealthWarning> build() {
    final repository = ref.watch(flitRepositoryProvider);
    if (repository == null) {
      return const <FlitHealthWarning>[];
    }
    final timer = Timer.periodic(
      ref.watch(flitHealthPollIntervalProvider),
      (_) => unawaited(_poll(repository)),
    );
    ref.onDispose(timer.cancel);
    // After build returns, so the first result lands in this state.
    Future<void>.microtask(() => _poll(repository));
    return const <FlitHealthWarning>[];
  }

  Future<void> _poll(FlitRepository repository) async {
    List<FlitHealthWarning> warnings;
    try {
      warnings = await repository.healthWarnings();
    } on Object {
      warnings = const <FlitHealthWarning>[];
    }
    // Not for a connection we have since left.
    if (!ref.mounted ||
        !identical(repository, ref.read(flitRepositoryProvider))) {
      return;
    }
    if (!sameFlitHealthWarnings(state, warnings)) {
      state = warnings;
    }
  }
}

/// The keys ([FlitHealthWarning.key]) of the warnings dismissed since the
/// app started.
final flitDismissedHealthWarningsProvider =
    NotifierProvider<FlitDismissedHealthWarningsNotifier, Set<String>>(
      FlitDismissedHealthWarningsNotifier.new,
    );

class FlitDismissedHealthWarningsNotifier extends Notifier<Set<String>> {
  @override
  Set<String> build() => const <String>{};

  void dismiss(FlitHealthWarning warning) {
    state = <String>{...state, warning.key};
  }
}

/// The warnings to show: those not dismissed.
final flitVisibleHealthWarningsProvider =
    Provider.autoDispose<List<FlitHealthWarning>>((ref) {
      final dismissed = ref.watch(flitDismissedHealthWarningsProvider);
      return <FlitHealthWarning>[
        for (final w in ref.watch(flitHealthWarningsProvider))
          if (!dismissed.contains(w.key)) w,
      ];
    });
