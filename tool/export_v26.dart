import 'dart:io';

import 'package:fl_clash/database/profile_recovery.dart';

void main(List<String> args) {
  if (args.length != 2) {
    stderr.writeln(
      'Usage: dart run tool/export_v26.dart <v27 database> <private directory>',
    );
    exitCode = 64;
    return;
  }
  final result = ProfileDatabaseRecovery.exportV26(
    File(args.first),
    Directory(args.last),
  );
  stdout.writeln(result.path);
}
