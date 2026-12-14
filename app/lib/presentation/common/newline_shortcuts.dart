/// Enter with a modifier held starts a new line in a chat composer, where
/// plain Enter sends. Handled here rather than left to the platform: with a
/// "send" input action the engine submits on Enter whatever is held.
library;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

/// Wrap a multiline text field in this. A focus node handler on the field
/// itself runs first, so it must ignore Enter when [newlineModifierHeld].
class NewlineShortcuts extends StatelessWidget {
  const NewlineShortcuts({required this.child, super.key});

  final Widget child;

  @override
  Widget build(BuildContext context) {
    return Focus(
      canRequestFocus: false,
      skipTraversal: true,
      onKeyEvent: _onKeyEvent,
      child: child,
    );
  }

  static KeyEventResult _onKeyEvent(FocusNode node, KeyEvent event) {
    if (event is KeyUpEvent ||
        (event.logicalKey != LogicalKeyboardKey.enter &&
            event.logicalKey != LogicalKeyboardKey.numpadEnter) ||
        !newlineModifierHeld()) {
      return KeyEventResult.ignored;
    }
    final fieldContext = FocusManager.instance.primaryFocus?.context;
    final field = fieldContext?.findAncestorStateOfType<EditableTextState>();
    if (fieldContext == null || field == null) {
      return KeyEventResult.ignored;
    }
    final value = field.textEditingValue;
    final selection = value.selection.isValid
        ? value.selection
        : TextSelection.collapsed(offset: value.text.length);
    // The same path as typing, so undo works and the caret stays in view.
    Actions.maybeInvoke(
      fieldContext,
      ReplaceTextIntent(value, '\n', selection, SelectionChangedCause.keyboard),
    );
    return KeyEventResult.handled;
  }
}

/// Whether a key that turns Enter into a new line is down: Shift, Ctrl, Alt
/// (Option), or Cmd.
bool newlineModifierHeld() {
  final keyboard = HardwareKeyboard.instance;
  return keyboard.isShiftPressed ||
      keyboard.isControlPressed ||
      keyboard.isAltPressed ||
      keyboard.isMetaPressed;
}
