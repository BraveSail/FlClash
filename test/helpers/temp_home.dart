import 'dart:io';

Future<void> removeTestHome(Directory home) async {
  for (var attempt = 0; ; attempt++) {
    try {
      await home.delete(recursive: true);
      return;
    } on FileSystemException catch (error) {
      final code = error.osError?.errorCode;
      if (!Platform.isWindows || attempt >= 5 || (code != 32 && code != 145)) {
        rethrow;
      }
      await Future<void>.delayed(Duration(milliseconds: 15 << attempt));
    }
  }
}
