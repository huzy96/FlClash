import 'dart:io';

import 'package:fl_clash/enum/enum.dart';
import 'package:flutter/foundation.dart' show visibleForTesting;

import 'print.dart';

const _fontsXml = '/system/etc/fonts.xml';

/// Reads the named families Android declares in its system font config. An
/// unnamed family is a language fallback and cannot be picked by name.
@visibleForTesting
List<String> namedFontFamilies(String xml) {
  final names = <String>[];
  var rest = xml;
  while (true) {
    final start = rest.indexOf('<family');
    if (start < 0) break;
    rest = rest.substring(start + '<family'.length);
    if (rest.isEmpty || _isWord(rest.codeUnitAt(0))) {
      continue;
    }
    final end = rest.indexOf('>');
    final tag = end < 0 ? rest : rest.substring(0, end);
    final name = _nameAttribute(tag);
    if (name != null) {
      names.add(name);
    }
  }
  return names;
}

bool _isWord(int codeUnit) =>
    (codeUnit >= 0x30 && codeUnit <= 0x39) ||
    (codeUnit >= 0x41 && codeUnit <= 0x5a) ||
    (codeUnit >= 0x61 && codeUnit <= 0x7a) ||
    codeUnit == 0x5f;

String? _nameAttribute(String tag) {
  const marker = 'name="';
  var from = 0;
  while (true) {
    final at = tag.indexOf(marker, from);
    if (at < 0) return null;
    final value = at + marker.length;
    if (at == 0 || !_isWord(tag.codeUnitAt(at - 1))) {
      final end = tag.indexOf('"', value);
      if (end < 0) return null;
      return end > value ? tag.substring(value, end) : null;
    }
    from = value;
  }
}

@visibleForTesting
Future<List<String>> Function() systemFontFamiliesReader = () async {
  final xml = await File(_fontsXml).readAsString();
  return namedFontFamilies(xml);
};

/// The font families the engine resolves by name on this host, sorted for the
/// picker.
Future<List<String>> loadSystemFontFamilies() async {
  try {
    return await systemFontFamiliesReader();
  } catch (e) {
    commonPrint.log('loadSystemFontFamilies: $e', logLevel: LogLevel.warning);
    return const [];
  }
}
