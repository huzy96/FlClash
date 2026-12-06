import 'dart:convert';

import 'package:crypto/crypto.dart';
import 'package:fl_clash/common/common.dart';
import 'package:fl_clash/enum/enum.dart';
import 'package:fl_clash/models/models.dart';
import 'package:fl_clash/plugins/app.dart';
import 'package:flutter/services.dart' show PlatformException;

/// The name of the leaf the Core signs for a trust store to verify.
const mitmCheckHost = 'mitm-check.flclash.invalid';

const mitmCertificateFileName = 'FlClash CA.crt';

/// Named by the CA, so that a renewed one saved beside it is told apart.
String mitmSavedFileName(MitmCertificate ca) => '${ca.subject}.crt';

class MitmTrustCheck {
  const MitmTrustCheck(
    this.trust, {
    this.missingStores = const [],
    this.untrustedStores = const [],
    this.certutilInstall,
    this.systemStore = false,
    this.rootAvailable = false,
  });

  final MitmTrust trust;

  /// Android: every app trusts it, not only those that trust user CAs.
  final bool systemStore;

  final bool rootAvailable;

  final List<String> missingStores;

  final List<String> untrustedStores;

  final String? certutilInstall;
}

/// A platform's trust store, asked as the user the app runs as: a Core run as
/// root would read another account's trust settings.
abstract interface class MitmTrustStore {
  Future<MitmTrustCheck> check(
    MitmCertificate ca,
    Future<String> Function() issueLeaf,
  );

  Future<MitmInstallOutcome> install(MitmCertificate ca);

  /// Takes [ca] out of the store; the CA itself stays with the Core.
  Future<MitmRemoveOutcome> remove(MitmCertificate ca);
}

MitmTrustStore? mitmTrustStoreForPlatform() {
  if (system.isAndroid && app != null) {
    return AndroidMitmTrustStore(app!);
  }
  return null;
}

List<int> mitmCertificateDer(MitmCertificate ca) {
  final body = const LineSplitter()
      .convert(ca.pem)
      .where((line) => line.isNotEmpty && !line.startsWith('-----'))
      .join();
  return base64.decode(body.trim());
}

String _hexOf(List<int> bytes) =>
    bytes.map((b) => b.toRadixString(16).padLeft(2, '0')).join().toUpperCase();

String mitmSha1Hex(MitmCertificate ca) =>
    _hexOf(sha1.convert(mitmCertificateDer(ca)).bytes);

String mitmSha256Hex(MitmCertificate ca) =>
    ca.fingerprint.replaceAll(':', '').toUpperCase();

class AndroidMitmTrustStore implements MitmTrustStore {
  AndroidMitmTrustStore(this.platform);

  final App platform;

  @override
  Future<MitmTrustCheck> check(
    MitmCertificate ca,
    Future<String> Function() issueLeaf,
  ) async {
    final found = await platform.locateCaCertificate(mitmCertificateDer(ca));
    return MitmTrustCheck(
      found.user || found.system ? MitmTrust.ready : MitmTrust.notInstalled,
      systemStore: found.system,
      rootAvailable: found.root,
    );
  }

  /// Tries the system store with su first; a denied su falls back to the
  /// user store.
  @override
  Future<MitmInstallOutcome> install(MitmCertificate ca) async {
    final der = mitmCertificateDer(ca);
    if ((await platform.locateCaCertificate(der)).root) {
      final MitmInstallOutcome? outcome;
      try {
        outcome = await platform.installCaCertificateWithRoot(der);
      } on PlatformException catch (error) {
        commonPrint.log(
          'Installing the MITM certificate with root failed: ${error.message}',
          logLevel: LogLevel.warning,
        );
        throw MessageException(currentAppLocalizations.mitmSystemStoreFailed);
      }
      if (outcome != null) {
        return outcome;
      }
    }
    final outcome = await platform.installCaCertificate(
      der,
      name: ca.subject,
      fileName: mitmSavedFileName(ca),
    );
    if (outcome == null) {
      throw MessageException(currentAppLocalizations.mitmSystemStoreFailed);
    }
    return outcome;
  }

  /// An app cannot remove a user certificate.
  @override
  Future<MitmRemoveOutcome> remove(MitmCertificate ca) async {
    final der = mitmCertificateDer(ca);
    final found = await platform.locateCaCertificate(der);
    if (found.system &&
        (!found.root || !await platform.removeCaCertificateWithRoot(der))) {
      return MitmRemoveOutcome.needsRoot;
    }
    return found.user ? MitmRemoveOutcome.userStore : MitmRemoveOutcome.removed;
  }
}
