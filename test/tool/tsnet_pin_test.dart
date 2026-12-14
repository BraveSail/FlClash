import 'dart:io';

import 'package:fl_clash/common/release_asset.dart';
import 'package:path/path.dart' as p;
import 'package:test/test.dart';

import '../../tool/src/package/context.dart';
import '../../tool/src/package/steps.dart';
import '../../tool/src/package/tsnet_pin.dart';

PackageContext _context(Directory root, ReleaseOs os) {
  return PackageContext(
    root: root.path,
    os: os,
    arch: ReleaseArch.arm64,
    version: '1.0.0',
    channel: 'pre',
    commit: '1234567',
    pubspecVersion: '1.0.0+1',
    description: 'test',
    outputDirectory: p.join(root.path, 'dist'),
  );
}

void main() {
  test(
    'verifyDirectoryBundle skips Android and checks every desktop bundle',
    () async {
      final root = Directory.systemTemp.createTempSync('tsnet_pin_test_');
      addTearDown(() => root.deleteSync(recursive: true));

      expect(verifyDirectoryBundle(_context(root, ReleaseOs.android)), isNull);

      final cases = [
        (
          os: ReleaseOs.linux,
          bundle: 'build/linux/arm64/release/bundle',
          core: 'FlClashCore',
          library: 'libconcord_tsnet.so',
        ),
        (
          os: ReleaseOs.windows,
          bundle: 'build/windows/arm64/runner/Release',
          core: 'FlClashCore.exe',
          library: 'concord_tsnet.dll',
        ),
        (
          os: ReleaseOs.macos,
          bundle:
              'build/macos/Build/Products/Release/FlClash.app/Contents/MacOS',
          core: 'FlClashCore',
          library: 'libconcord_tsnet.dylib',
        ),
      ];

      for (final item in cases) {
        final dir = Directory(p.join(root.path, item.bundle))
          ..createSync(recursive: true);
        File(p.join(dir.path, item.core)).writeAsStringSync('core');
        final task = verifyDirectoryBundle(_context(root, item.os))!;
        await task.run(verbose: false);

        File(p.join(dir.path, item.library)).writeAsStringSync('tampered');
        await expectLater(
          task.run(verbose: false),
          throwsA(isA<PackageError>()),
        );
      }
    },
  );
}
