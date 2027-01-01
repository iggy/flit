/// How fast one model call was, as a small caption under its output. Shared
/// by chat replies and a subagent's own replies.
library;

import 'package:flit/domain/models/usage.dart';
import 'package:flit/presentation/common/format_tokens.dart';
import 'package:flutter/material.dart';

/// Key of the per-message speed caption (prefill / generation tok/s).
const Key messageSpeedKey = Key('message_speed');

/// "45.5 tok/s · prompt 1300 tok/s · first token 0.9s · 40k/48k cached":
/// how fast the model call behind one message was.
class SpeedCaption extends StatelessWidget {
  const SpeedCaption({required this.speed, super.key});

  final CallSpeed speed;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Padding(
      padding: const EdgeInsets.only(left: 8, top: 2, bottom: 4),
      child: Tooltip(
        message:
            'Generation speed, prompt processing speed, time to the first '
            'token and prompt tokens reused from the cache for this reply'
            '${speed.source.isEmpty ? '' : ' (${speed.source})'}',
        child: Text(
          speedCaptionText(speed),
          style: theme.textTheme.labelSmall?.copyWith(
            color: theme.colorScheme.outline,
          ),
        ),
      ),
    );
  }
}

/// The speed caption's text; parts the call didn't report are left out.
String speedCaptionText(CallSpeed speed) {
  final parts = <String>[
    if (speed.generationTokensPerSecond > 0)
      '${_rate(speed.generationTokensPerSecond)} tok/s',
    if (speed.promptTokensPerSecond > 0)
      'prompt ${_rate(speed.promptTokensPerSecond)} tok/s',
    if (speed.timeToFirstTokenMs > 0)
      'first token ${_duration(speed.timeToFirstTokenMs)}',
    if (speed.cachedTokens > 0)
      '${formatTokens(speed.cachedTokens)}/${formatTokens(speed.inputTokens)} '
          'cached',
  ];
  return parts.join(' · ');
}

String _rate(double perSecond) => perSecond >= 100
    ? perSecond.toStringAsFixed(0)
    : perSecond.toStringAsFixed(1);

String _duration(int ms) =>
    ms < 1000 ? '${ms}ms' : '${(ms / 1000).toStringAsFixed(1)}s';
