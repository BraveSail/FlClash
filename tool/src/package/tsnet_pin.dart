import 'dart:io';

import 'package:fl_clash/common/release_asset.dart';
import 'package:path/path.dart' as p;

import 'context.dart';
import 'linux.dart';
import 'macos.dart';
import 'steps.dart';
import 'windows.dart';

const tsnetLibraries = {
  ReleaseOs.linux: 'libconcord_tsnet.so',
  ReleaseOs.windows: 'concord_tsnet.dll',
  ReleaseOs.macos: 'libconcord_tsnet.dylib',
};

Task? verifyDirectoryBundle(PackageContext context) {
  final library = tsnetLibraries[context.os];
  if (library == null) return null;
  final core = '$coreFileName${context.os == ReleaseOs.windows ? '.exe' : ''}';
  return Task('verify isolated directory core for $core', () async {
    final bundle = switch (context.os) {
      ReleaseOs.windows => windowsBundlePath(context),
      ReleaseOs.macos => p.join(macosAppPath(context), 'Contents', 'MacOS'),
      ReleaseOs.linux => linuxBundlePath(context),
      ReleaseOs.android => throw StateError(
        'Android packages do not pin tsnet',
      ),
    };
    if (!File(p.join(bundle, core)).existsSync() ||
        File(p.join(bundle, library)).existsSync()) {
      throw PackageError('Expected a self-contained $core in $bundle');
    }
  });
}
