import 'package:fl_clash/models/models.dart';

abstract interface class NavigationPort {
  List<NavigationItem> getItems({bool openLogs, bool hasProxies});
}

NavigationPort? navigationPort;
