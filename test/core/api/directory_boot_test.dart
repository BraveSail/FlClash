import 'package:fl_clash/common/constant.dart';
import 'package:fl_clash/common/hub_config.dart';
import 'package:fl_clash/core/api/core_client.dart';
import 'package:fl_clash/core/api/errors.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_channel.dart';

void main() {
  test(
    'the managed handshake gates each directory operation before setup',
    () async {
      const required = {
        'directory.bind',
        'directory.status',
        'directory.watch',
        'directory.unbind',
        'directory.refresh',
      };
      final guarded = hubOrigin != null && !safeModeBuild;
      for (final absent in <String?>[null, ...required, 'all']) {
        final channel = FakeFrameChannel();
        final client = CoreClient(channel);
        try {
          channel.connect();
          await Future<void>.delayed(Duration.zero);
          final ready = client.ready();
          await Future<void>.delayed(Duration.zero);
          final methods = [
            'core.hello',
            'config.apply',
            if (absent != 'all')
              ...required.where((method) => method != absent),
          ];
          channel.answerHello(extra: {'methods': methods});
          if (guarded && absent != null) {
            await expectLater(
              ready,
              throwsA(
                isA<CoreMethodException>().having(
                  (error) => error.message,
                  'missing capability',
                  contains('directory-capable'),
                ),
              ),
            );
          } else {
            expect((await ready).methods, containsAll(methods));
          }
          expect(channel.sent.map((e) => e['method']), ['core.hello']);
        } finally {
          await client.close();
          await channel.close();
        }
      }
    },
  );
}
