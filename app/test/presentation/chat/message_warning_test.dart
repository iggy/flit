import 'package:flit/domain/models/chat_message.dart';
import 'package:flit/presentation/chat/message_bubble.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets('a warning note has its own color', (tester) async {
    Future<Color?> colorOf({required bool warning}) async {
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: MessageBubble(
              message: ChatMessage(
                role: MessageRole.system,
                text: 'note',
                warning: warning,
              ),
            ),
          ),
        ),
      );
      final box = tester.widget<Container>(
        find.descendant(
          of: find.byType(MessageBubble),
          matching: find.byType(Container),
        ),
      );
      return (box.decoration! as BoxDecoration).color;
    }

    final scheme = ThemeData().colorScheme;
    expect(await colorOf(warning: false), scheme.surface);
    expect(await colorOf(warning: true), scheme.tertiaryContainer);
  });
}
