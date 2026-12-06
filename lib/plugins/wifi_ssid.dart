import 'package:fl_clash/common/common.dart';
import 'package:fl_clash/models/models.dart' show WifiSsidPermission;
import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

export 'package:fl_clash/models/models.dart' show WifiSsidPermission;

abstract interface class WifiSsidHost {
  Future<String?> getSsid();

  Future<WifiSsidPermission> checkPermission();

  Future<WifiSsidPermission> requestPermission();
}

class AndroidWifiSsidHost implements WifiSsidHost {
  final MethodChannel _channel;

  const AndroidWifiSsidHost([
    this._channel = const MethodChannel('$packageName/wifi_ssid'),
  ]);

  @override
  Future<String?> getSsid() => _channel.invokeMethod<String>('getSsid');

  @override
  Future<WifiSsidPermission> checkPermission() async {
    return _decode(await _channel.invokeMethod<int>('checkPermission'));
  }

  @override
  Future<WifiSsidPermission> requestPermission() async {
    return _decode(await _channel.invokeMethod<int>('requestPermission'));
  }

  WifiSsidPermission _decode(int? value) {
    return switch (value) {
      0 => WifiSsidPermission.granted,
      2 => WifiSsidPermission.permanentlyDenied,
      null || 1 => WifiSsidPermission.denied,
      _ => throw PlatformException(
        code: 'INVALID_PERMISSION_STATE',
        message: 'WifiSsidPlugin returned an invalid permission state.',
        details: value,
      ),
    };
  }
}

class WifiSsidManager {
  WifiSsidManager._();

  static final instance = WifiSsidManager._();

  WifiSsidHost _host = const AndroidWifiSsidHost();

  @visibleForTesting
  void resetForTesting(WifiSsidHost host) {
    _host = host;
  }

  /// Null when the device is not on Wi-Fi or the SSID is withheld.
  Future<String?> getSsid() => _host.getSsid();

  Future<WifiSsidPermission> checkPermission() => _host.checkPermission();

  Future<WifiSsidPermission> requestPermission() {
    return _host.requestPermission();
  }
}

final wifiSsidManager = WifiSsidManager.instance;
