import 'dart:io';

import 'package:path/path.dart' as p;
import 'package:sqlite3/sqlite3.dart';

abstract final class ProfileDatabaseRecovery {
  static int _version(Database db) =>
      db.select('PRAGMA user_version').single.values.first as int;

  static void _verify(Database db, int expected) {
    final columns = db.select('PRAGMA table_info(profiles)');
    if (_version(db) != expected ||
        columns.isEmpty ||
        columns.any((row) => row['name'] == 'trust_inbounds') !=
            (expected == 27) ||
        db.select('PRAGMA quick_check').single.values.first != 'ok') {
      throw const FormatException('Invalid profile database snapshot');
    }
  }

  static File? beforeUpgrade(Database db, File file) {
    if (_version(db) != 26) return null;
    return _snapshot(db, file.parent, 'pre-concord-26-', 26);
  }

  static File exportV26(File source, Directory output) {
    final current = sqlite3.open(source.path, mode: OpenMode.readOnly);
    try {
      _verify(current, 27);
      return _snapshot(current, output, 'rollback-26-', 27);
    } finally {
      current.close();
    }
  }

  static File _snapshot(
    Database source,
    Directory parent,
    String prefix,
    int version,
  ) {
    final folder = parent.createTempSync(prefix);
    final result = File(p.join(folder.path, 'database.sqlite'));
    try {
      source.execute('VACUUM INTO ?', [result.path]);
      final copy = sqlite3.open(result.path, mode: OpenMode.readWrite);
      try {
        copy.execute('PRAGMA journal_mode = DELETE');
        _verify(copy, version);
        if (version == 27) _downgrade(copy);
      } finally {
        copy.close();
      }
      return result;
    } catch (_) {
      folder.deleteSync(recursive: true);
      rethrow;
    }
  }

  static void _downgrade(Database copy) {
    copy.execute('BEGIN IMMEDIATE');
    try {
      copy.execute('ALTER TABLE profiles DROP COLUMN trust_inbounds');
      copy.execute('PRAGMA user_version = 26');
      _verify(copy, 26);
      if (copy.select('PRAGMA foreign_key_check').isNotEmpty) {
        throw const FormatException('Invalid profile references');
      }
      copy.execute('COMMIT');
    } catch (_) {
      copy.execute('ROLLBACK');
      rethrow;
    }
  }
}
