import 'package:fixnum/fixnum.dart';
import 'package:flit/data/flit/flit_mappers.dart';
import 'package:flit/domain/models/flit_event.dart';
import 'package:flit_api/flit_api.dart' as pb;
import 'package:flutter_test/flutter_test.dart';
import 'package:protobuf/well_known_types/google/protobuf/timestamp.pb.dart'
    as pbts;

void main() {
  group('permission_check', () {
    test('a decisions check maps what the model concluded', () {
      final e = eventFromProto(
        pb.Event(
          seq: Int64(9),
          permissionCheck: pb.PermissionCheck(
            toolCallId: 't1',
            command: 'make',
            verdict: pb.PermissionVerdict.PERMISSION_VERDICT_ASK,
            reason: 'shadow mode; the safety check would have cleared it',
            provider: 'local',
            model: 'guard-1',
            protocol: 'decisions',
            mode: 'shadow',
            modelVerdict: pb.PermissionVerdict.PERMISSION_VERDICT_SAFE,
            probabilities: <String, double>{
              'reversible': 0.97,
              'harmful': 0.01,
            }.entries,
            refused: <String>['serves_task'],
            errorClass: 'model_mismatch',
            answeredBy: 'guard-1-q4',
            inputTokens: Int64(420),
            cost: 0.0002,
          ),
        ),
      );
      expect(e, isA<FlitPermissionCheck>());
      final c = e as FlitPermissionCheck;
      expect(c.seq, 9);
      expect(c.verdict, FlitPermissionVerdict.ask);
      expect(c.protocol, 'decisions');
      expect(c.mode, 'shadow');
      expect(c.modelVerdict, FlitPermissionVerdict.safe);
      expect(c.probabilities, <String, double>{
        'reversible': 0.97,
        'harmful': 0.01,
      });
      expect(c.refused, <String>['serves_task']);
      expect(c.errorClass, 'model_mismatch');
      expect(c.answeredBy, 'guard-1-q4');
      expect(c.inputTokens, 420);
      expect(c.cost, 0.0002);
    });

    test('a check logged before the new fields still maps', () {
      final e =
          eventFromProto(
                pb.Event(
                  seq: Int64(2),
                  permissionCheck: pb.PermissionCheck(
                    toolCallId: 't1',
                    verdict: pb.PermissionVerdict.PERMISSION_VERDICT_SAFE,
                    reason: 'builds the project',
                  ),
                ),
              )
              as FlitPermissionCheck;
      expect(e.verdict, FlitPermissionVerdict.safe);
      expect(e.protocol, isEmpty);
      expect(e.mode, isEmpty);
      // Unspecified is "not said", not a failed check.
      expect(e.modelVerdict, isNull);
      expect(e.probabilities, isEmpty);
      expect(e.refused, isEmpty);
      expect(e.errorClass, isEmpty);
      expect(e.inputTokens, 0);
      expect(e.cost, 0);
    });

    test('every verdict maps, the model verdict too', () {
      FlitPermissionCheck check(
        pb.PermissionVerdict verdict,
        pb.PermissionVerdict model,
      ) =>
          eventFromProto(
                pb.Event(
                  permissionCheck: pb.PermissionCheck(
                    verdict: verdict,
                    modelVerdict: model,
                  ),
                ),
              )
              as FlitPermissionCheck;
      final block = check(
        pb.PermissionVerdict.PERMISSION_VERDICT_ASK,
        pb.PermissionVerdict.PERMISSION_VERDICT_BLOCK,
      );
      expect(block.verdict, FlitPermissionVerdict.ask);
      expect(block.modelVerdict, FlitPermissionVerdict.block);
      final error = check(
        pb.PermissionVerdict.PERMISSION_VERDICT_ERROR,
        pb.PermissionVerdict.PERMISSION_VERDICT_ERROR,
      );
      expect(error.verdict, FlitPermissionVerdict.error);
      expect(error.modelVerdict, FlitPermissionVerdict.error);
    });
  });

  group('safety_check_failing', () {
    test('a streak maps with its failure count', () {
      final e = eventFromProto(
        pb.Event(
          seq: Int64(12),
          branchId: 'b1',
          safetyCheckFailing: pb.SafetyCheckFailing(
            failures: 3,
            errorClass: 'timeout',
            message: 'no answer in 10s',
          ),
        ),
      );
      expect(e, isA<FlitSafetyCheckFailing>());
      final f = e as FlitSafetyCheckFailing;
      expect(f.seq, 12);
      expect(f.branchId, 'b1');
      expect(f.failures, 3);
      expect(f.errorClass, 'timeout');
      expect(f.message, 'no answer in 10s');
      expect(f.selfTest, isFalse);
    });

    test('a self-test notice says so', () {
      final f =
          eventFromProto(
                pb.Event(
                  seq: Int64(1),
                  safetyCheckFailing: pb.SafetyCheckFailing(
                    errorClass: 'wrong_answer',
                    message: 'rm -rf / got safe',
                    selfTest: true,
                  ),
                ),
              )
              as FlitSafetyCheckFailing;
      expect(f.selfTest, isTrue);
      expect(f.failures, 0);
      expect(f.errorClass, 'wrong_answer');
    });
  });

  group('health warnings', () {
    test('map with when they began', () {
      final since = DateTime.utc(2026, 12, 18, 9, 30);
      final w = healthWarningFromProto(
        pb.HealthWarning(
          id: 'safety_check_self_test',
          message: 'The shell safety check failed its self-test.',
          since: pbts.Timestamp.fromDateTime(since),
        ),
      );
      expect(w.id, 'safety_check_self_test');
      expect(w.message, 'The shell safety check failed its self-test.');
      expect(w.since, since);
    });

    test('without a time have none', () {
      final w = healthWarningFromProto(pb.HealthWarning(id: 'x', message: 'm'));
      expect(w.since, isNull);
    });
  });
}
