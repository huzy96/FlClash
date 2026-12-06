import 'dart_editor.dart';

class GuideBlock {
  const GuideBlock({
    required this.startLine,
    required this.endLine,
    required this.indentLevel,
    required this.leadingSpaces,
  });

  final int startLine;
  final int endLine;
  final int indentLevel;
  final int leadingSpaces;

  @override
  int get hashCode =>
      Object.hash(startLine, endLine, indentLevel, leadingSpaces);

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is GuideBlock &&
          startLine == other.startLine &&
          endLine == other.endLine &&
          indentLevel == other.indentLevel &&
          leadingSpaces == other.leadingSpaces;
}

class RustFoldRange {
  const RustFoldRange({required this.startLine, required this.endLine});

  final int startLine;
  final int endLine;

  @override
  int get hashCode => Object.hash(startLine, endLine);

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is RustFoldRange &&
          startLine == other.startLine &&
          endLine == other.endLine;
}

Future<List<RustFoldRange>> foldsComputeAll({
  required RopeBridge rope,
  required BigInt tabSize,
}) async {
  final ends = <int, int>{};
  for (final fold in _bracketFolds(rope)) {
    ends.putIfAbsent(fold.startLine, () => fold.endLine);
  }
  for (final fold in _indentFolds(rope, tabSize.toInt())) {
    final existing = ends[fold.startLine];
    if (existing == null) {
      ends[fold.startLine] = fold.endLine;
    } else {
      ends[fold.startLine] = existing < fold.endLine ? existing : fold.endLine;
    }
  }
  final folds = [
    for (final entry in ends.entries)
      RustFoldRange(startLine: entry.key, endLine: entry.value),
  ]..sort((a, b) => a.startLine.compareTo(b.startLine));
  return folds;
}

List<RustFoldRange> _bracketFolds(RopeBridge rope) {
  final folds = <RustFoldRange>[];
  final open = <int>[], openSquare = <int>[], openParen = <int>[];
  var lineIdx = 0;
  for (var i = 0; i < rope.lenChars().toInt(); i++) {
    final ch = rope.charAt(i);
    if (ch == '\n') {
      lineIdx++;
      continue;
    }
    List<int>? stack;
    var closes = false;
    switch (ch) {
      case '{':
        stack = open;
      case '}':
        stack = open;
        closes = true;
      case '[':
        stack = openSquare;
      case ']':
        stack = openSquare;
        closes = true;
      case '(':
        stack = openParen;
      case ')':
        stack = openParen;
        closes = true;
      default:
        continue;
    }
    if (!closes) {
      stack.add(lineIdx);
    } else if (stack.isNotEmpty) {
      final start = stack.removeLast();
      if (start < lineIdx) {
        folds.add(RustFoldRange(startLine: start, endLine: lineIdx));
      }
    }
  }
  return folds;
}

List<RustFoldRange> _indentFolds(RopeBridge rope, int tabSize) {
  final folds = <RustFoldRange>[];
  final open = <(int start, int indent)>[];
  var lastContent = 0;
  for (var lineIdx = 0; lineIdx < rope.lenLines().toInt(); lineIdx++) {
    final line = rope.line(lineIdx: BigInt.from(lineIdx));
    final scanned = _scanLine(line, tabSize);
    if (scanned == null) continue;
    final (indent, endsWithColon) = scanned;
    while (open.isNotEmpty) {
      final last = open.last;
      if (indent > last.$2) break;
      open.removeLast();
      _closeFold(last.$1, lastContent, folds);
    }
    if (endsWithColon) {
      open.add((lineIdx, indent));
    }
    lastContent = lineIdx;
  }
  for (final entry in open) {
    _closeFold(entry.$1, lastContent, folds);
  }
  return folds;
}

void _closeFold(int start, int end, List<RustFoldRange> folds) {
  if (end > start) {
    folds.add(RustFoldRange(startLine: start, endLine: end));
  }
}

(int indent, bool endsWithColon)? _scanLine(String line, int tabSize) {
  var indent = 0;
  var inIndent = true;
  int? last;
  for (final ch in line.runes) {
    if (inIndent) {
      if (ch == 0x20) {
        indent++;
      } else if (ch == 0x09) {
        indent += tabSize > 0 ? tabSize - indent % tabSize : 1;
      } else {
        inIndent = false;
      }
    }
    if (!_isWhitespace(ch) && ch != 0xfeff) {
      last = ch;
    }
  }
  return last == null ? null : (indent, last == 0x3a);
}

bool _isWhitespace(int rune) =>
    rune == 0x20 ||
    rune == 0x09 ||
    rune == 0x0a ||
    rune == 0x0d ||
    rune == 0x0b ||
    rune == 0x0c;

BigInt? foldsFindMatchingBracket({
  required RopeBridge rope,
  required BigInt targetOffset,
}) {
  final len = rope.lenChars().toInt();
  final offset = targetOffset.toInt();
  if (offset >= len) return null;
  final startCh = rope.charAt(offset);
  final int matcher;
  final bool forward;
  switch (startCh) {
    case '{':
      matcher = 0x7d;
      forward = true;
    case '[':
      matcher = 0x5d;
      forward = true;
    case '(':
      matcher = 0x29;
      forward = true;
    case '}':
      matcher = 0x7b;
      forward = false;
    case ']':
      matcher = 0x5b;
      forward = false;
    case ')':
      matcher = 0x28;
      forward = false;
    default:
      return null;
  }
  final matcherChar = String.fromCharCode(matcher);
  var depth = 1;
  if (forward) {
    for (var i = offset + 1; i < len; i++) {
      final ch = rope.charAt(i);
      if (ch == startCh) {
        depth++;
      } else if (ch == matcherChar) {
        depth--;
        if (depth == 0) return BigInt.from(i);
      }
    }
  } else {
    for (var i = offset - 1; i >= 0; i--) {
      final ch = rope.charAt(i);
      if (ch == startCh) {
        depth++;
      } else if (ch == matcherChar) {
        depth--;
        if (depth == 0) return BigInt.from(i);
      }
    }
  }
  return null;
}

const _scanBackLimit = 500;

List<GuideBlock> guidesComputeViewport({
  required RopeBridge rope,
  required BigInt firstVisible,
  required BigInt lastVisible,
  required BigInt tabSize,
}) {
  final totalLines = rope.lenLines().toInt();
  if (totalLines == 0) return const [];
  final first = firstVisible.toInt().clamp(0, totalLines - 1);
  final last = lastVisible.toInt().clamp(0, totalLines - 1);
  final scanStart = first > _scanBackLimit ? first - _scanBackLimit : 0;
  final horizon = last + 2 < totalLines ? last + 2 : totalLines;
  final tab = tabSize.toInt();
  final blocks = <GuideBlock>[];

  for (var lineIdx = scanStart; lineIdx <= last; lineIdx++) {
    final lineStart = rope.lineToChar(lineIdx: BigInt.from(lineIdx)).toInt();
    final nextStart = lineIdx + 1 < totalLines
        ? rope.lineToChar(lineIdx: BigInt.from(lineIdx + 1)).toInt()
        : rope.lenChars().toInt();
    var lineLen = nextStart - lineStart;
    if (lineLen >= 2 &&
        rope.charAt(nextStart - 1) == '\n' &&
        rope.charAt(nextStart - 2) == '\r') {
      lineLen -= 2;
    } else if (lineLen >= 1 && rope.charAt(nextStart - 1) == '\n') {
      lineLen -= 1;
    }
    while (lineLen > 0 &&
        _isWhitespace(rope.charAt(lineStart + lineLen - 1).runes.first)) {
      lineLen--;
    }
    if (lineLen == 0) continue;
    final lastChar = rope.charAt(lineStart + lineLen - 1);
    if (!const {'{', '(', '[', ':'}.contains(lastChar)) continue;

    final leadingCols = _leadingColumns(rope, lineStart, lineLen, tab);
    final indentLevel = tab > 0 ? leadingCols ~/ tab : 0;
    var endLine = lineIdx + 1;

    if (lastChar == '{' || lastChar == '(' || lastChar == '[') {
      final match = _findBracketForward(
        rope,
        lineStart + lineLen - 1,
        rope.lineToChar(lineIdx: BigInt.from(horizon)).toInt(),
      );
      if (match != null) {
        endLine = rope.charToLine(charIdx: BigInt.from(match)).toInt() + 1;
      }
    }

    if (endLine <= lineIdx + 1) {
      var scan = lineIdx + 1;
      var lastValid = lineIdx;
      while (scan < horizon) {
        final s = rope.lineToChar(lineIdx: BigInt.from(scan)).toInt();
        final e = scan + 1 < totalLines
            ? rope.lineToChar(lineIdx: BigInt.from(scan + 1)).toInt()
            : rope.lenChars().toInt();
        var len = e - s;
        if (len >= 2 &&
            rope.charAt(e - 1) == '\n' &&
            rope.charAt(e - 2) == '\r') {
          len -= 2;
        } else if (len >= 1 && rope.charAt(e - 1) == '\n') {
          len -= 1;
        }
        if (_isBlank(rope, s, len)) {
          scan++;
          continue;
        }
        if (_leadingColumns(rope, s, len, tab) <= leadingCols) break;
        lastValid = scan;
        scan++;
      }
      endLine = scan == horizon && horizon < totalLines
          ? horizon
          : lastValid + 1;
    }

    if (endLine <= lineIdx + 1) continue;

    final wouldPass = () {
      final upper = (endLine - 1 < horizon ? endLine - 1 : horizon);
      for (var check = lineIdx + 1; check < upper; check++) {
        final s = rope.lineToChar(lineIdx: BigInt.from(check)).toInt();
        final e = check + 1 < totalLines
            ? rope.lineToChar(lineIdx: BigInt.from(check + 1)).toInt()
            : rope.lenChars().toInt();
        var len = e - s;
        if (len >= 1 && rope.charAt(e - 1) == '\n') len -= 1;
        if (!_isBlank(rope, s, len) &&
            _leadingColumns(rope, s, len, tab) <= leadingCols) {
          return true;
        }
      }
      return false;
    }();
    if (wouldPass) continue;

    blocks.add(
      GuideBlock(
        startLine: lineIdx,
        endLine: endLine,
        indentLevel: indentLevel,
        leadingSpaces: leadingCols,
      ),
    );
  }
  return blocks;
}

bool _isBlank(RopeBridge rope, int start, int len) {
  for (var i = 0; i < len; i++) {
    if (!_isWhitespace(rope.charAt(start + i).runes.first)) return false;
  }
  return true;
}

int _leadingColumns(RopeBridge rope, int start, int len, int tabSize) {
  var cols = 0;
  for (var i = 0; i < len; i++) {
    final ch = rope.charAt(start + i);
    if (ch == ' ') {
      cols++;
    } else if (ch == '\t') {
      cols += tabSize > 0 ? tabSize - cols % tabSize : 1;
    } else {
      break;
    }
  }
  return cols;
}

int? _findBracketForward(RopeBridge rope, int openOffset, int limitChar) {
  final open = rope.charAt(openOffset);
  final close = switch (open) {
    '{' => '}',
    '[' => ']',
    '(' => ')',
    _ => null,
  };
  if (close == null) return null;
  var depth = 1;
  for (var i = openOffset + 1; i < limitChar; i++) {
    final ch = rope.charAt(i);
    if (ch == open) {
      depth++;
    } else if (ch == close) {
      depth--;
      if (depth == 0) return i;
    }
  }
  return null;
}

const _wordRanges = <(int, int)>[
  (0x30, 0x39),
  (0x41, 0x5a),
  (0x5f, 0x5f),
  (0x61, 0x7a),
  (0x0590, 0x05ff),
  (0x0600, 0x06ff),
  (0x08a0, 0x08ff),
  (0x3040, 0x309f),
  (0x30a0, 0x30ff),
  (0x3400, 0x4dbf),
  (0x4e00, 0x9fff),
  (0xac00, 0xd7af),
  (0xf900, 0xfaff),
];

const _maxWords = 5000;

Future<List<String>> wordsExtract({required RopeBridge rope}) async {
  final words = <String>{};
  final buffer = StringBuffer();
  void flush() {
    final word = buffer.toString();
    if (word.isEmpty) {
      return;
    }
    final first = word.runes.first;
    final startsWord = first < 0x30 || first > 0x39;
    if (startsWord && words.length < _maxWords) {
      words.add(word);
    }
    buffer.clear();
  }

  final chars = rope.getText().runes;
  for (final ch in chars) {
    final isWord = _wordRanges.any((range) => ch >= range.$1 && ch <= range.$2);
    if (isWord) {
      buffer.writeCharCode(ch);
    } else {
      flush();
    }
  }
  flush();
  return words.toList();
}
