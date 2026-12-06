import 'dart:io';

import 'package:setup_hooks/src/build_cache.dart';
import 'package:setup_hooks/src/fingerprint.dart';
import 'package:test/test.dart';

void main() {
  late Directory temporaryDirectory;
  late BuildCache cache;
  late BuildNotice notice;
  late File coreOutput;
  late File secondaryOutput;
  late int coreBuilds;
  late int secondaryBuilds;

  setUp(() {
    temporaryDirectory = Directory.systemTemp.createTempSync(
      'setup_windows_cache_test_',
    );
    cache = BuildCache(rootDir: temporaryDirectory.path);
    notice = BuildNotice();
    coreOutput = File('${temporaryDirectory.path}/core.exe');
    secondaryOutput = File('${temporaryDirectory.path}/secondary.exe');
    coreBuilds = 0;
    secondaryBuilds = 0;
  });

  tearDown(() {
    temporaryDirectory.deleteSync(recursive: true);
  });

  Future<BuildExecution> buildCore(String fingerprint) => cache.run(
    key: 'windows-amd64-core',
    fingerprint: () async => Fingerprint(fingerprint),
    primaryOutput: coreOutput.path,
    notice: notice,
    build: () async {
      coreBuilds++;
      coreOutput.writeAsStringSync('core-$fingerprint');
      return [coreOutput.path];
    },
  );

  Future<BuildExecution> buildSecondary({
    required String coreSha256,
    required String sourceFingerprint,
  }) => cache.run(
    key: 'windows-amd64-secondary-release',
    fingerprint: () async => Fingerprint('$sourceFingerprint:$coreSha256'),
    primaryOutput: secondaryOutput.path,
    notice: notice,
    build: () async {
      secondaryBuilds++;
      secondaryOutput.writeAsStringSync(
        'secondary-$sourceFingerprint-$coreSha256',
      );
      return [secondaryOutput.path];
    },
  );

  test('core and release secondary both skip when unchanged', () async {
    await buildCore('core-a');
    await buildSecondary(coreSha256: 'sha-a', sourceFingerprint: 'source-a');

    expect((await buildCore('core-a')).rebuilt, isFalse);
    expect(
      (await buildSecondary(
        coreSha256: 'sha-a',
        sourceFingerprint: 'source-a',
      )).rebuilt,
      isFalse,
    );
    expect(coreBuilds, 1);
    expect(secondaryBuilds, 1);
  });

  test('secondary source change does not rebuild core', () async {
    await buildCore('core-a');
    await buildSecondary(coreSha256: 'sha-a', sourceFingerprint: 'source-a');

    expect((await buildCore('core-a')).rebuilt, isFalse);
    expect(
      (await buildSecondary(
        coreSha256: 'sha-a',
        sourceFingerprint: 'source-b',
      )).rebuilt,
      isTrue,
    );
    expect(coreBuilds, 1);
    expect(secondaryBuilds, 2);
  });

  test('Core SHA change invalidates the hardened secondary', () async {
    await buildSecondary(coreSha256: 'sha-a', sourceFingerprint: 'source-a');

    expect(
      (await buildSecondary(
        coreSha256: 'sha-b',
        sourceFingerprint: 'source-a',
      )).rebuilt,
      isTrue,
    );
    expect(secondaryBuilds, 2);
  });
}
