import 'package:fl_clash/common/app_localizations.dart';
import 'package:fl_clash/features/connection/tracker_texts.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final appLocalizations = currentAppLocalizations;

  test('a probe connection is labeled by its source', () {
    expect(
      trackerProcessText(appLocalizations, 'mihomo:ip-check'),
      'Outbound IP check',
    );
    expect(
      trackerProcessText(appLocalizations, 'mihomo:service-check'),
      'Service check',
    );
    expect(trackerProcessText(appLocalizations, 'mihomo:script'), 'Script');
  });

  test('any other process keeps its name', () {
    expect(trackerProcessText(appLocalizations, 'mihomo'), 'mihomo');
    expect(
      trackerProcessText(appLocalizations, 'com.example.app'),
      'com.example.app',
    );
    expect(trackerProcessText(appLocalizations, '  '), '');
  });
}
