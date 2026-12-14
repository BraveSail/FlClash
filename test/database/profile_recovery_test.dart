import 'dart:io';

import 'package:fl_clash/database/database.dart' as fl;
import 'package:fl_clash/database/profile_recovery.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:path/path.dart' as p;
import 'package:sqlite3/sqlite3.dart';

import '../helpers/temp_home.dart';

void main() {
  late Directory dir;
  late File file;

  setUp(() async {
    dir = await Directory.systemTemp.createTemp('concord-database-');
    file = File(p.join(dir.path, 'database.sqlite'));
    final db = fl.Database.onFile(file);
    await db.customSelect('SELECT 1').get();
    await db.close();
  });

  tearDown(() async {
    await removeTestHome(dir);
  });

  test('v26 WAL and post-upgrade edits both survive rollback', () async {
    final writer = sqlite3.open(file.path);
    addTearDown(writer.close);
    writer
      ..execute('PRAGMA journal_mode = WAL')
      ..execute('PRAGMA wal_autocheckpoint = 0')
      ..execute('ALTER TABLE profiles DROP COLUMN trust_inbounds')
      ..execute('PRAGMA user_version = 26')
      ..execute(
        "INSERT INTO scripts (id,label,last_update_time) VALUES (8,'s',1)",
      )
      ..execute(
        'INSERT INTO profiles (id,type,label,url,extend_type,script_id,'
        'auto_update_duration_millis,auto_update,selected_map,unfold_set) '
        "VALUES (42,'url','old','https://example.invalid/sub','standard',8,"
        "3600000,1,'{\"g\":\"choice\"}','[]')",
      );
    expect(File('${file.path}-wal').lengthSync(), greaterThan(0));
    final db = fl.Database.onFile(file);
    try {
      final rows = await db.profilesDao.query().get();
      expect(rows.single.id, 42);
      expect(rows.single.trustInbounds, isFalse);
      expect(rows.single.scriptId, 8);
      expect(rows.single.selectedMap, {'g': 'choice'});
      await db.customStatement(
        "UPDATE profiles SET label = 'after', auto_update = 0, trust_inbounds = 1",
      );
      final snapshot = dir.listSync().whereType<Directory>().single;
      final old = sqlite3.open(p.join(snapshot.path, 'database.sqlite'));
      try {
        expect(old.select('PRAGMA user_version').single.values.first, 26);
        expect(old.select('SELECT label FROM profiles').single['label'], 'old');
      } finally {
        old.close();
      }
      final rollback = ProfileDatabaseRecovery.exportV26(file, dir);
      final raw = sqlite3.open(rollback.path);
      try {
        expect(raw.select('PRAGMA user_version').single.values.first, 26);
        final row = raw.select('SELECT * FROM profiles').single;
        expect(row['id'], 42);
        expect(row['label'], 'after');
        expect(row['script_id'], 8);
        expect(row['auto_update'], 0);
        expect(row['selected_map'], '{"g":"choice"}');
        expect(row.keys, isNot(contains('trust_inbounds')));
        expect(raw.select('SELECT label FROM scripts').single['label'], 's');
      } finally {
        raw.close();
      }
      expect((await db.profilesDao.query().get()).single.trustInbounds, isTrue);
    } finally {
      await db.close();
    }
  });

  test('refuse to convert an unknown schema without altering the source', () {
    final db = sqlite3.open(file.path);
    db.execute('PRAGMA user_version = 99');
    db.close();
    expect(
      () => ProfileDatabaseRecovery.exportV26(file, dir),
      throwsFormatException,
    );
    expect(dir.listSync().whereType<Directory>(), isEmpty);
  });
}
