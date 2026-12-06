/// Connectivity state delivered by the Android platform channel.
class NetworkState {
  const NetworkState({required this.wifi, required this.vpn});

  final bool wifi;
  final bool vpn;

  @override
  int get hashCode => Object.hash(wifi, vpn);

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is NetworkState && wifi == other.wifi && vpn == other.vpn;
}

enum WifiSsidPermission { granted, denied, permanentlyDenied }
