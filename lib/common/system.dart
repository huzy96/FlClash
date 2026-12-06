import 'dart:io';

import 'package:fl_clash/common/boot_record.dart';
import 'package:fl_clash/enum/enum.dart';
import 'package:fl_clash/plugins/app.dart';
import 'package:flutter/services.dart';

class System {
  static System? _instance;
  bool _isTV = false;

  System._internal();

  factory System() {
    _instance ??= System._internal();
    return _instance!;
  }

  bool get isAndroid => Platform.isAndroid;

  bool get isDesktop => isWindows || isMacOS || isLinux;

  bool get isWindows => Platform.isWindows;

  bool get isMacOS => Platform.isMacOS;

  bool get isLinux => Platform.isLinux;

  bool get isTV => _isTV;

  /// API level on Android, 0 elsewhere.
  Future<int> init() async {
    if (isAndroid) {
      final info = await app!.getDeviceInfo();
      _isTV = info.isTelevision;
      return info.sdkInt;
    }
    return 0;
  }

  Future<AppExitInfo?> lastExitInfo() async {
    if (!isAndroid) return null;
    return app?.getLastExitInfo();
  }

  /// Android routes TUN through VpnService, which needs no OS authorization.
  Future<AuthorizeCode> authorizeCore() async => AuthorizeCode.none;

  Future<void> back() async {
    await app?.moveTaskToBack();
  }

  Future<void> exit() async {
    if (system.isAndroid) {
      await SystemNavigator.pop();
    }
  }
}

final system = System();
