/// A strip at the top of the flit screens for what the server says is wrong
/// with itself, such as its shell safety check failing its self-test.
library;

import 'package:flit/application/flit/flit_health.dart';
import 'package:flit/domain/models/flit_health.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

/// The server's health warnings, one compact strip each, until dismissed
/// (for as long as the app runs). Takes no space when there are none.
class FlitHealthWarnings extends ConsumerWidget {
  const FlitHealthWarnings({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final warnings = ref.watch(flitVisibleHealthWarningsProvider);
    if (warnings.isEmpty) {
      return const SizedBox.shrink();
    }
    return Column(
      mainAxisSize: MainAxisSize.min,
      children: <Widget>[
        for (final warning in warnings)
          _WarningStrip(
            key: ValueKey<String>('flit-health-${warning.key}'),
            warning: warning,
            onDismiss: () => ref
                .read(flitDismissedHealthWarningsProvider.notifier)
                .dismiss(warning),
          ),
      ],
    );
  }
}

class _WarningStrip extends StatelessWidget {
  const _WarningStrip({
    required this.warning,
    required this.onDismiss,
    super.key,
  });

  final FlitHealthWarning warning;
  final VoidCallback onDismiss;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Semantics(
      container: true,
      liveRegion: true,
      child: Material(
        color: scheme.errorContainer,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(16, 4, 4, 4),
          child: Row(
            children: <Widget>[
              Icon(
                Icons.warning_amber_rounded,
                size: 20,
                color: scheme.onErrorContainer,
              ),
              const SizedBox(width: 12),
              Expanded(
                child: Text(
                  warning.message,
                  style: Theme.of(context).textTheme.bodySmall?.copyWith(
                    color: scheme.onErrorContainer,
                  ),
                ),
              ),
              IconButton(
                tooltip: 'Dismiss',
                visualDensity: VisualDensity.compact,
                onPressed: onDismiss,
                icon: Icon(
                  Icons.close,
                  size: 18,
                  color: scheme.onErrorContainer,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
