import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

/// The editor's text backend, ported from the Rust `ropey` bridge. Indices are
/// Unicode scalar values (Dart runes), matching the previous backend exactly.
class RopeBridge {
  RopeBridge._(this._chars, this._lineStarts);

  bool _disposed = false;

  bool get isDisposed => _disposed;

  factory RopeBridge.create({required String initialText}) =>
      RopeBridge._fromText(initialText);

  static Future<RopeBridge> fromUtf8({required List<int> bytes}) async =>
      RopeBridge._fromBytes(bytes);

  static Future<RopeBridge> openFile({required String path}) async {
    final file = File(path);
    if (!file.existsSync()) {
      throw EditorOpenError(
        kind: EditorOpenErrorKind.notFound,
        message: 'No such file: $path',
      );
    }
    List<int> bytes;
    try {
      bytes = await file.readAsBytes();
    } on FileSystemException catch (error) {
      throw EditorOpenError(
        kind: EditorOpenErrorKind.unreadable,
        message: error.message,
      );
    }
    return RopeBridge._fromBytes(bytes);
  }

  static RopeBridge _fromBytes(List<int> bytes) {
    String text;
    try {
      text = utf8.decode(bytes);
    } on FormatException catch (error) {
      throw EditorOpenError(
        kind: EditorOpenErrorKind.notUtf8,
        message: error.message,
      );
    }
    return RopeBridge._fromText(text.replaceAll('\r\n', '\n'));
  }

  static RopeBridge _fromText(String text) {
    final chars = text.runes.map(String.fromCharCode).toList(growable: true);
    final starts = <int>[0];
    for (var i = 0; i < chars.length; i++) {
      if (chars[i] == '\n') {
        starts.add(i + 1);
      }
    }
    return RopeBridge._(chars, starts);
  }

  final List<String> _chars;
  final List<int> _lineStarts;

  RopeBridge snapshot() => RopeBridge._(List.of(_chars), List.of(_lineStarts));

  Future<Uint8List> utf8Bytes() async => utf8.encode(getText());

  void dispose() {
    if (_disposed) return;
    _disposed = true;
    _chars.clear();
    _lineStarts.clear();
  }

  BigInt lenChars() => BigInt.from(_chars.length);

  BigInt lenLines() => BigInt.from(_lineStarts.length);

  String getText() => _chars.join();

  String slice({required BigInt start, required BigInt end}) {
    final from = start.toInt().clamp(0, _chars.length);
    final to = end.toInt().clamp(from, _chars.length);
    return _chars.sublist(from, to).join();
  }

  void insert({required BigInt charIdx, required String text}) {
    final at = charIdx.toInt().clamp(0, _chars.length);
    final added = text.runes.map(String.fromCharCode).toList(growable: false);
    _chars.insertAll(at, added);
    _rebuildLineStarts();
  }

  void remove({required BigInt start, required BigInt end}) {
    final from = start.toInt().clamp(0, _chars.length);
    final to = end.toInt().clamp(from, _chars.length);
    _chars.removeRange(from, to);
    _rebuildLineStarts();
  }

  bool sameText({
    required RopeBridge original,
    required BigInt spliceStart,
    required BigInt spliceLen,
    required String spliceText,
  }) {
    final len = _chars.length;
    final start = spliceStart.toInt().clamp(0, len);
    final removedEnd = (start + spliceLen.toInt()).clamp(0, len);
    final inserted = spliceText.runes.map(String.fromCharCode).toList();
    final insertedEnd = start + inserted.length;
    if (len - (removedEnd - start) + (insertedEnd - start) !=
        original._chars.length) {
      return false;
    }
    for (var i = 0; i < start; i++) {
      if (_chars[i] != original._chars[i]) return false;
    }
    for (var i = 0; i < inserted.length; i++) {
      if (original._chars[start + i] != inserted[i]) return false;
    }
    for (var i = removedEnd; i < len; i++) {
      if (_chars[i] != original._chars[insertedEnd + (i - removedEnd)]) {
        return false;
      }
    }
    return true;
  }

  BigInt charToLine({required BigInt charIdx}) {
    final idx = charIdx.toInt().clamp(0, _chars.length);
    var low = 0;
    var high = _lineStarts.length - 1;
    while (low < high) {
      final mid = (low + high + 1) >> 1;
      if (_lineStarts[mid] <= idx) {
        low = mid;
      } else {
        high = mid - 1;
      }
    }
    return BigInt.from(low);
  }

  BigInt lineToChar({required BigInt lineIdx}) {
    final idx = lineIdx.toInt().clamp(0, _lineStarts.length - 1);
    return BigInt.from(_lineStarts[idx]);
  }

  String line({required BigInt lineIdx}) {
    final idx = lineIdx.toInt().clamp(0, _lineStarts.length - 1);
    final start = _lineStarts[idx];
    final end = idx + 1 < _lineStarts.length
        ? _lineStarts[idx + 1]
        : _chars.length;
    var text = _chars.sublist(start, end).join();
    if (text.endsWith('\r\n')) {
      text = text.substring(0, text.length - 2);
    } else if (text.endsWith('\n')) {
      text = text.substring(0, text.length - 1);
    }
    return text;
  }

  List<String> cachedLinesRange({
    required BigInt startLine,
    required BigInt endLine,
  }) {
    final total = _lineStarts.length;
    final start = startLine.toInt().clamp(0, total);
    final end = endLine.toInt().clamp(start, total);
    return [for (var i = start; i < end; i++) line(lineIdx: BigInt.from(i))];
  }

  List<String> lines() => _chars;

  String charAt(int index) => _chars[index];

  void _rebuildLineStarts() {
    _lineStarts
      ..clear()
      ..add(0);
    for (var i = 0; i < _chars.length; i++) {
      if (_chars[i] == '\n') {
        _lineStarts.add(i + 1);
      }
    }
  }
}

class RopeUpload {
  RopeUpload({required BigInt capacity});

  final List<int> _bytes = [];

  Future<void> push({required List<int> chunk}) async {
    _bytes.addAll(chunk);
  }

  Future<RopeBridge> finish() async => RopeBridge.fromUtf8(bytes: _bytes);

  void dispose() {
    _bytes.clear();
  }
}

class EditorOpenError implements Exception {
  EditorOpenError({required this.kind, required this.message});

  final EditorOpenErrorKind kind;
  final String message;

  @override
  String toString() => 'EditorOpenError($kind): $message';
}

enum EditorOpenErrorKind { notFound, notUtf8, unreadable }
