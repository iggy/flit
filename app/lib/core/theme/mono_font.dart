/// The monospace font for commands, code, diffs and output.
///
/// Flutter doesn't resolve the generic name `monospace` the way a desktop
/// does: on Linux it can land on a CJK font, which draws `\` as `¥`. So
/// name real fonts, most wanted first. Flutter uses the first one that is
/// installed; `monospace` stays last for Android and the web, where the
/// generic name does work.
library;

/// The preferred monospace family. Use it with [monoFontFallback].
const String monoFontFamily = 'JetBrains Mono';

/// The monospace families to try after [monoFontFamily], in order.
const List<String> monoFontFallback = <String>[
  'Hack',
  'DejaVu Sans Mono',
  'Noto Sans Mono',
  'Liberation Mono',
  'Ubuntu Mono',
  'Cascadia Mono',
  'Consolas',
  'SF Mono',
  'Menlo',
  'Roboto Mono',
  'Courier New',
  'monospace',
];
