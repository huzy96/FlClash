import 'package:fl_clash/models/models.dart';
import 'package:fl_clash/plugins/app_icon.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('an app is known by its executable, else by its package', () {
    expect(
      appIconIdOf(
        const Metadata(
          process: 'Google Chrome Helper',
          processPath: '/Applications/Google Chrome.app/Contents/MacOS/x',
        ),
      ),
      '/Applications/Google Chrome.app/Contents/MacOS/x',
    );
    expect(appIconIdOf(const Metadata(process: 'com.a')), 'com.a');
    expect(appIconIdOf(const Metadata()), isEmpty);
  });
}
