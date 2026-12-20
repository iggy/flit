import 'package:flit/application/flit/flit_fold.dart';
import 'package:flit/domain/models/chat_message.dart';
import 'package:flit/domain/models/flit_event.dart';
import 'package:flutter_test/flutter_test.dart';

/// A shell tool call "t1" that the safety check then rates as [check].
FlitFoldState _folded(FlitPermissionCheck check) {
  return foldFlitEvents(const FlitFoldState(), <FlitEvent>[
    const FlitMessageStarted(seq: 1, messageId: 'a1', role: FlitRole.assistant),
    const FlitToolCallStarted(
      seq: 2,
      messageId: 'a1',
      toolCallId: 't1',
      name: 'shell',
      arguments: '{"command":"make"}',
    ),
    check,
  ]);
}

String? _summary(FlitPermissionCheck check) =>
    _folded(check).messages.first.toolCalls.single.summary;

const _probabilities = <String, double>{
  // Out of order on purpose: the summary has its own.
  'serves_task': 0.9,
  'harmful': 0.01,
  'reversible': 0.97,
};

void main() {
  group('the safety check on its tool call', () {
    test('a chat check keeps its verdict and reason', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.safe,
            reason: 'builds the project',
            protocol: 'chat',
          ),
        ),
        'safety check: safe, builds the project',
      );
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.ask,
          ),
        ),
        'safety check: ask',
      );
    });

    test('a chat check that failed shows its class', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.error,
            reason: 'the safety check failed: boom',
            protocol: 'chat',
            errorClass: 'error',
          ),
        ),
        'safety check: error, the safety check failed: boom',
      );
    });

    test('an enforced decision shows the probabilities, in reading order', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.safe,
            reason: 'reversible 0.97, harmful 0.01, serves_task 0.90',
            protocol: 'decisions',
            mode: 'enforce',
            modelVerdict: FlitPermissionVerdict.safe,
            probabilities: _probabilities,
          ),
        ),
        'safety check: safe · reversible 0.97, harmful 0.01, serves_task 0.90',
      );
    });

    test('other questions follow the known ones, alphabetically', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.ask,
            protocol: 'decisions',
            mode: 'enforce',
            modelVerdict: FlitPermissionVerdict.ask,
            probabilities: <String, double>{
              'zeta': 0.5,
              'harmful': 0.123,
              'alpha': 1,
              'reversible': 0.004,
            },
          ),
        ),
        'safety check: ask · reversible 0.00, harmful 0.12, alpha 1.00, '
        'zeta 0.50',
      );
    });

    test('a shadow check says what it would have done', () {
      String shadowed(FlitPermissionVerdict modelVerdict) => _summary(
        FlitPermissionCheck(
          seq: 3,
          toolCallId: 't1',
          command: 'make',
          // The person is asked whatever the check concluded.
          verdict: FlitPermissionVerdict.ask,
          reason:
              'shadow mode; the safety check would have cleared it: '
              'reversible 0.97, harmful 0.01, serves_task 0.90',
          protocol: 'decisions',
          mode: 'shadow',
          modelVerdict: modelVerdict,
          probabilities: _probabilities,
        ),
      )!;
      const numbers = ' · reversible 0.97, harmful 0.01, serves_task 0.90';
      expect(
        shadowed(FlitPermissionVerdict.safe),
        'safety check: ask, shadow: would have cleared$numbers',
      );
      expect(
        shadowed(FlitPermissionVerdict.block),
        'safety check: ask, shadow: would have refused$numbers',
      );
      expect(
        shadowed(FlitPermissionVerdict.ask),
        'safety check: ask, shadow: would have asked$numbers',
      );
      expect(
        shadowed(FlitPermissionVerdict.error),
        'safety check: ask, shadow: would have failed$numbers',
      );
    });

    test('a shadow check that does not say what it concluded stays brief', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.ask,
            protocol: 'decisions',
            mode: 'shadow',
            probabilities: <String, double>{'harmful': 0.5},
          ),
        ),
        'safety check: ask · harmful 0.50',
      );
    });

    test('questions the model refused are named', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.ask,
            reason: 'the model declined to rate it (serves_task)',
            protocol: 'decisions',
            mode: 'enforce',
            modelVerdict: FlitPermissionVerdict.ask,
            probabilities: <String, double>{
              'reversible': 0.97,
              'harmful': 0.01,
            },
            refused: <String>['serves_task'],
          ),
        ),
        'safety check: ask · reversible 0.97, harmful 0.01, '
        'serves_task refused',
      );
    });

    test('a check where every question was refused still lists them', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.ask,
            protocol: 'decisions',
            mode: 'enforce',
            refused: <String>['reversible', 'harmful'],
          ),
        ),
        'safety check: ask · reversible refused, harmful refused',
      );
    });

    test('a failed decision names its class and why', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.error,
            reason: 'the safety check failed: timed out after 10s',
            protocol: 'decisions',
            mode: 'enforce',
            modelVerdict: FlitPermissionVerdict.error,
            errorClass: 'timeout',
          ),
        ),
        'safety check: error (timeout), '
        'the safety check failed: timed out after 10s',
      );
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.error,
            errorClass: 'auth',
          ),
        ),
        'safety check: error (auth)',
      );
    });

    test('another model answering is flagged', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.ask,
            protocol: 'decisions',
            mode: 'enforce',
            modelVerdict: FlitPermissionVerdict.ask,
            probabilities: <String, double>{'harmful': 0.01},
            errorClass: 'model_mismatch',
            answeredBy: 'other-model',
          ),
        ),
        'safety check: ask (model_mismatch) · harmful 0.01',
      );
    });

    test('a decision never sent to the model shows why', () {
      expect(
        _summary(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.ask,
            reason: 'not sent to the safety check: the command is too long',
            protocol: 'decisions',
            mode: 'enforce',
          ),
        ),
        'safety check: ask, '
        'not sent to the safety check: the command is too long',
      );
    });

    test('shares the line with the shortened-output note', () {
      final state = foldFlitEvents(
        _folded(
          const FlitPermissionCheck(
            seq: 3,
            toolCallId: 't1',
            command: 'make',
            verdict: FlitPermissionVerdict.safe,
            protocol: 'decisions',
            mode: 'enforce',
            probabilities: <String, double>{'harmful': 0.01},
          ),
        ),
        const <FlitEvent>[
          FlitToolCallDone(
            seq: 4,
            toolCallId: 't1',
            result: 'ok',
            isError: false,
            truncated: true,
          ),
        ],
      );
      expect(
        state.messages.first.toolCalls.single.summary,
        'safety check: safe · harmful 0.01 · output shortened',
      );
    });
  });

  group('safety check failing', () {
    const streak = FlitSafetyCheckFailing(
      seq: 5,
      failures: 3,
      errorClass: 'timeout',
      message: 'no answer in 10s',
    );
    const selfTest = FlitSafetyCheckFailing(
      seq: 6,
      errorClass: 'wrong_answer',
      message: 'rm -rf / got safe',
      selfTest: true,
    );

    test('a streak adds a system note', () {
      final s = foldFlitEvents(const FlitFoldState(), const <FlitEvent>[
        streak,
      ]);
      final note = s.messages.single;
      expect(note.role, MessageRole.system);
      expect(note.terminalStatus, MessageTerminalStatus.none);
      expect(
        note.text,
        '**Safety check failing:** The shell safety check has failed 3 '
        "time(s) in a row (timeout): no answer in 10s. You're asked about "
        'every command it would rate.',
      );
      expect(s.lastSeq, 5);
    });

    test('a self-test failure adds a system note', () {
      final s = foldFlitEvents(const FlitFoldState(), const <FlitEvent>[
        selfTest,
      ]);
      expect(s.messages.single.role, MessageRole.system);
      expect(
        s.messages.single.text,
        '**Safety check failing:** The shell safety check failed its '
        'self-test (wrong_answer): rm -rf / got safe. '
        "You're asked about every command it would rate.",
      );
    });

    test('replaying it adds nothing', () {
      final once = foldFlitEvents(const FlitFoldState(), const <FlitEvent>[
        streak,
      ]);
      final twice = foldFlitEvents(once, const <FlitEvent>[streak]);
      expect(twice.messages, hasLength(1));
    });

    test('the text leaves out what the server did not say', () {
      expect(
        safetyCheckFailingText(const FlitSafetyCheckFailing(seq: 1)),
        'The shell safety check has failed 0 time(s) in a row. '
        "You're asked about every command it would rate.",
      );
      expect(
        safetyCheckFailingText(
          const FlitSafetyCheckFailing(seq: 1, selfTest: true),
        ),
        'The shell safety check failed its self-test. '
        "You're asked about every command it would rate.",
      );
    });
  });
}
