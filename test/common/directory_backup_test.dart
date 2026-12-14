import 'dart:convert';
import 'dart:io';

import 'package:archive/archive_io.dart';
import 'package:fl_clash/common/backup.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:path/path.dart';

import '../helpers/temp_home.dart';

void main() {
  test(
    'profile backup leaves identity, membership, drafts and rollback state on device',
    () async {
      final home = await Directory.systemTemp.createTemp('directory-backup-');
      addTearDown(() => removeTestHome(home));
      const private = [
        'mesh-key.json',
        'mesh-key.lock',
        'mesh-names.json',
        'mesh-directory-memory.json',
        'mesh-bootstrap.json',
        'mesh-directory/scope/current.json',
        'mesh-directory/scope/candidate.yaml',
        'mesh-directory/scope/rollback.json',
        'mesh-directory/scope/inactive.json',
        'profiles/providers/51/hub.json',
        'pre-concord-26-test/database.sqlite',
      ];
      for (final name in private) {
        final f = File(join(home.path, name));
        await f.parent.create(recursive: true);
        await f.writeAsString('PRIVATE-FIXTURE');
      }
      final profile = BackupEntries.profile(51);
      final visible = File(join(home.path, profile));
      await visible.parent.create(recursive: true);
      await visible.writeAsString('mode: direct\n');
      final db = File(join(home.path, 'database.sqlite'));
      await db.writeAsString('synthetic public snapshot');
      final archive = File(join(home.path, 'fixture.zip'));
      await writeBackupArchive(
        archivePath: archive.path,
        configMap: const {},
        databaseSnapshotPath: db.path,
        homeDirPath: home.path,
        entries: BackupEntries.of(
          profileIds: [51],
          scriptIds: const [],
          providers: const [],
        ),
      );
      final decoded = ZipDecoder().decodeBytes(await archive.readAsBytes());
      expect(decoded.files.map((e) => e.name), contains(profile));
      for (final entry in decoded.files) {
        expect(private, isNot(contains(entry.name)));
        expect(utf8.decode(entry.content), isNot(contains('PRIVATE-FIXTURE')));
      }
    },
  );
}
