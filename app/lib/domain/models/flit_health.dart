/// What a flit server says is wrong with itself (flit.v1
/// `SystemService.Health` warnings).
library;

import 'package:flit/domain/models/deep_equals.dart';

/// A problem the server can run with but the person should know about, such
/// as its shell safety check failing its self-test.
final class FlitHealthWarning {
  const FlitHealthWarning({
    required this.id,
    required this.message,
    this.since,
  });

  /// Stable id, e.g. `safety_check_self_test`.
  final String id;

  /// What is wrong and what it means, in a sentence or two.
  final String message;

  /// When the problem started, if the server said.
  final DateTime? since;

  /// Identifies this occurrence of the problem: a warning that goes away and
  /// comes back has a new [since], so a dismissal doesn't hide it.
  String get key => '$id@${since?.toUtc().toIso8601String() ?? ''}';

  @override
  bool operator ==(Object other) =>
      other is FlitHealthWarning &&
      other.id == id &&
      other.message == message &&
      other.since == since;

  @override
  int get hashCode => Object.hash(id, message, since);

  @override
  String toString() => 'FlitHealthWarning($id: $message)';
}

/// Whether [a] and [b] hold the same warnings in the same order.
bool sameFlitHealthWarnings(
  List<FlitHealthWarning> a,
  List<FlitHealthWarning> b,
) => deepListEquals(a, b);
