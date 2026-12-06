import 'dart:convert';
import 'dart:io';

import 'package:fl_clash/common/exception.dart';
import 'package:fl_clash/enum/enum.dart';
import 'package:fl_clash/models/clash_config.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter_js/flutter_js.dart';

typedef ScriptEvaluator =
    Future<String> Function({required String script, required String config});

@visibleForTesting
ScriptEvaluator scriptEvaluator = evaluateScript;

/// A profile transform is a short pure function. These caps mirror the ones
/// the previous runtime enforced so a looping script cannot hold a profile
/// apply forever.
const _scriptTimeout = Duration(seconds: 10);
const _scriptMemoryLimit = 256 * 1024 * 1024;

@visibleForTesting
JavascriptRuntime createScriptRuntime() {
  if (Platform.isAndroid) {
    return QuickJsRuntime2(
      timeout: _scriptTimeout.inMilliseconds,
      memoryLimit: _scriptMemoryLimit,
    );
  }
  // macOS tests and any host build use JavaScriptCore through the same API.
  return getJavascriptRuntime(xhr: false);
}

/// Evaluates [script] and runs its `main(config)` over the JSON [config],
/// returning the JSON the script produced. An `undefined`/`null` result keeps
/// the input unchanged.
Future<String> evaluateScript({
  required String script,
  required String config,
}) async {
  final runtime = createScriptRuntime();
  try {
    final declared = runtime.evaluate(script);
    if (declared.isError) {
      throw StateError(_describe(declared));
    }

    final hasEntry = runtime.evaluate("typeof main === 'function'");
    if (hasEntry.isError || hasEntry.stringResult != 'true') {
      throw StateError('script does not define main()');
    }

    final configLiteral = jsonEncode(config);
    final parsed = runtime.evaluate('JSON.parse($configLiteral)');
    if (parsed.isError) {
      throw StateError('profile is not valid JSON');
    }

    // Store the value in a global so a later evaluation can read it without
    // round-tripping a native JS handle through Dart.
    final called = runtime.evaluate(
      '__flclashResult = main(JSON.parse($configLiteral))',
    );
    if (called.isError) {
      throw StateError(_describe(called));
    }
    if (called.isPromise || called.stringResult == '[object Promise]') {
      throw StateError('main() returned a Promise, which is unsupported');
    }

    final kept = runtime.evaluate(
      '__flclashResult === undefined || __flclashResult === null',
    );
    if (kept.stringResult == 'true') {
      return config;
    }

    final stringified = runtime.evaluate('JSON.stringify(__flclashResult)');
    if (stringified.isError) {
      throw StateError(_describe(stringified));
    }
    return stringified.stringResult;
  } finally {
    runtime.dispose();
  }
}

String _describe(JsEvalResult result) {
  final raw = result.rawResult;
  if (raw is Map) {
    final message = raw['message']?.toString() ?? result.stringResult;
    final stack = raw['stack']?.toString().trim();
    if (stack != null && stack.isNotEmpty) {
      return '$message\n$stack';
    }
    return message;
  }
  return result.stringResult;
}

Future<Map<String, dynamic>> handleEvaluate(
  String scriptContent,
  Map<String, dynamic> config,
) async {
  if (config['proxy-providers'] == null) {
    config['proxy-providers'] = {};
  }
  final String result;
  try {
    result = await scriptEvaluator(
      script: scriptContent,
      config: json.encode(config),
    );
  } catch (e) {
    throw MessageException(e.toString());
  }
  return _decodeConfig(result);
}

/// What a target can name once [scriptContent] has run over [config].
Future<ClashConfig> evaluateOutbounds(
  String scriptContent,
  Map<String, dynamic> config,
) async {
  final input = await compute(_encodeConfig, config);
  final String result;
  try {
    result = await scriptEvaluator(script: scriptContent, config: input);
  } catch (e) {
    throw MessageException(e.toString());
  }
  return compute(_outboundsOf, result);
}

String _encodeConfig(Map<String, dynamic> config) => json.encode({
  ...config,
  'proxy-providers': config['proxy-providers'] ?? {},
});

ClashConfig _outboundsOf(String result) {
  final config = _decodeConfig(result);
  List<Map<String, Object?>> outbounds(Object? items) => [
    if (items is List)
      for (final item in items)
        if (item is Map) {'name': item['name'], 'type': item['type']},
  ];
  final rules = config['rules'];
  return ClashConfig.fromJson({
    'proxies': outbounds(config['proxies']),
    'proxy-groups': outbounds(config['proxy-groups']),
    'rules': [
      if (rules is List)
        for (final rule in rules)
          if (rule is String &&
              rule.split(',').first.trim().toUpperCase() ==
                  RuleAction.MATCH.value)
            rule,
    ],
  });
}

Map<String, dynamic> _decodeConfig(String result) {
  final decoded = json.decode(result);
  if (decoded is! Map<String, dynamic>) {
    throw const MessageException(
      'script did not return a configuration object',
    );
  }
  return decoded;
}
