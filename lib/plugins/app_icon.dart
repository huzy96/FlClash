import 'dart:async';
import 'dart:io';

import 'package:fl_clash/common/common.dart';
import 'package:fl_clash/models/models.dart';
import 'package:flutter/widgets.dart';

String appIconIdOf(Metadata metadata) =>
    metadata.processPath.isNotEmpty ? metadata.processPath : metadata.process;

/// Android package icons reach the edges of their square.
const appIconBodies = (android: 1.0);

const hostAppIconBody = 1.0;

/// The empty id is the platform's generic app icon, which also stands in for
/// an app whose own icon cannot be had.
abstract class AppIconSource {
  final Map<String, ImageProvider?> _icons = {};
  final Map<String, Future<ImageProvider?>> _iconTasks = {};
  final TaskPool _iconPool = TaskPool(maxConcurrentIconLoads);
  final Map<String, ImageProvider?> _ownIcons = {};
  final Map<String, Future<ImageProvider?>> _ownIconTasks = {};

  @protected
  Future<String?> loadIconFile(String id);

  ImageProvider? getCachedPackageIcon(String id) => _icons[id];

  Future<ImageProvider?> getPackageIcon(String id) {
    if (_icons.containsKey(id)) {
      return Future.value(_icons[id]);
    }
    return _iconTasks[id] ??= _loadIcon(id);
  }

  ({ImageProvider? icon})? getCachedOwnPackageIcon(String id) {
    if (!_ownIcons.containsKey(id)) {
      return null;
    }
    return (icon: _ownIcons[id]);
  }

  /// Null for an app known to have no icon of its own.
  Future<ImageProvider?> getOwnPackageIcon(String id) {
    if (_ownIcons.containsKey(id)) {
      return Future.value(_ownIcons[id]);
    }
    return _ownIconTasks[id] ??= _loadOwnIcon(id);
  }

  Future<ImageProvider?> _loadOwnIcon(String id) async {
    ImageProvider? own;
    if (id.isNotEmpty) {
      final (icon, fallback) = await (
        getPackageIcon(id),
        getPackageIcon(''),
      ).wait;
      own = icon == fallback ? null : icon;
    }
    _ownIcons[id] = own;
    unawaited(_ownIconTasks.remove(id));
    return own;
  }

  Future<ImageProvider?> _loadIcon(String id) async {
    var icon = await _requestIcon(id);
    if (icon == null && id.isNotEmpty) {
      icon = await getPackageIcon('');
    }
    _icons[id] = icon;
    unawaited(_iconTasks.remove(id));
    return icon;
  }

  Future<ImageProvider?> _requestIcon(String id) async {
    try {
      final path = await _iconPool.run(() => loadIconFile(id));
      if (path == null || path.isEmpty) {
        return null;
      }
      return FileImage(File(path));
    } catch (error) {
      commonPrint.log('app icon $id: ${compactError(error)}');
      return null;
    }
  }

  @visibleForTesting
  void clearPackageIconCache() {
    _icons.clear();
    _iconTasks.clear();
    _ownIcons.clear();
    _ownIconTasks.clear();
  }
}
