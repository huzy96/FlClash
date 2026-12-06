import 'dart:convert';
import 'dart:io';

import 'package:fl_clash/common/javascript.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('returns the object main produced', () async {
    final result = await evaluateScript(
      script: "function main(config) { config.mode = 'global'; return config }",
      config: json.encode({'mode': 'rule'}),
    );
    expect(json.decode(result), {'mode': 'global'});
  });

  test('accepts a lexical arrow function entry', () async {
    final result = await evaluateScript(
      script: 'const main = (config) => config;',
      config: json.encode({'mode': 'rule'}),
    );
    expect(json.decode(result), {'mode': 'rule'});
  });

  test('keeps the profile when main returns nothing', () async {
    final config = json.encode({'mode': 'rule'});
    final result = await evaluateScript(
      script: 'function main(config) {}',
      config: config,
    );
    expect(result, config);
  });

  test('reports a missing entry point', () async {
    await expectLater(
      evaluateScript(script: 'const value = 1', config: '{}'),
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          contains('main()'),
        ),
      ),
    );
  });

  test('reports the message of a thrown error', () async {
    await expectLater(
      evaluateScript(
        script: "function main() { throw new Error('bad profile') }",
        config: '{}',
      ),
      throwsA(
        isA<StateError>().having(
          (error) => error.message,
          'message',
          contains('bad profile'),
        ),
      ),
    );
  });

  test('supports the language features profile scripts use', () async {
    const script = '''
      const regions = new Map([['HK', '🇭🇰']]);
      function main(config) {
        const names = [...new Set(config.proxies.map((p) => p.name))];
        const flag = regions.get('HK') ?? '';
        return {
          ...config,
          names: names.map((name) => `\${flag} \${name}`.trim()),
          first: config.proxies?.[0]?.name ?? null,
          entries: Object.fromEntries(names.map((name, i) => [name, i])),
          hk: /(?<![A-Za-z])HKG?(?![A-Za-z])/u.test('香港 HK'),
        };
      }
    ''';
    final result = await evaluateScript(
      script: script,
      config: json.encode({
        'proxies': [
          {'name': 'a'},
          {'name': 'b'},
          {'name': 'a'},
        ],
      }),
    );
    final decoded = json.decode(result);
    expect(decoded['names'], ['🇭🇰 a', '🇭🇰 b']);
    expect(decoded['first'], 'a');
    expect(decoded['entries'], {'a': 0, 'b': 1});
    expect(decoded['hk'], isTrue);
  });

  test('runs a full profile extension end to end', () async {
    final script = _fixture('profile_script.js');
    final config = _fixture('profile_config.json');
    final result = json.decode(
      await evaluateScript(script: script, config: config),
    );

    expect(result['proxies'], hasLength(10));
    expect(result['proxy-groups'], hasLength(17));
    expect(result['rules'], hasLength(12));
    expect(result['rules'].last, 'MATCH,手动选择');
    expect(
      result['proxies'].any((p) => p['name'] == '官网 https://example.com'),
      isFalse,
    );
  });

  test('console calls do not stop a script', () async {
    final result = await evaluateScript(
      script:
          "function main(config) { console.log('a', 1); console.error({}); return config }",
      config: json.encode({'mode': 'rule'}),
    );
    expect(json.decode(result), {'mode': 'rule'});
  });
}

String _fixture(String name) => File('test/fixtures/$name').readAsStringSync();
