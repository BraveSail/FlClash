import 'package:fl_clash/common/hub_config.dart';
import 'package:fl_clash/models/models.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('an unrelated name collision does not duplicate a managed profile', () {
    final origin = parseHubOrigin('https://control.test')!;
    final other = Profile.normal(
      label: 'Hub',
      url: 'https://plain.test/sub',
    ).copyWith(id: 1);
    final first = managedProfile(origin, [other], 1);
    expect(first.label, 'Hub(1)');
    expect(first.id, isNot(other.id));
    expect(isManagedSource(first, origin), isTrue);
    expect(first.autoUpdate, isFalse);
    expect(managedProfile(origin, [other, first], 1), first);
    expect(managedProfile(origin, [first], first.id), first);
  });
  test(
    'old device URLs retain the selected ID without exposing it in the URL',
    () {
      final origin = parseHubOrigin('https://control.test')!;
      final legacy = Profile.normal(
        label: 'Hub',
        url: 'https://control.test/profile?id=old',
      ).copyWith(id: 44, scriptId: 8);
      final selected = managedProfile(origin, [legacy], 44);
      expect(selected.id, 44);
      expect(selected.scriptId, 8);
      expect(selected.url, 'https://control.test/profile');
      expect(selected.autoUpdate, isFalse);
    },
  );

  test('only a trusted directory can back a managed profile', () {
    final origin = parseHubOrigin(' https://control.test/api/// ')!;
    expect(
      hubProfileUrl(origin).toString(),
      'https://control.test/api/profile',
    );
    final old = Profile.normal(
      label: hubProfileLabel,
      url: 'https://control.test/api/profile?id=test',
    );
    expect(isManagedSource(old, origin), isTrue);
    expect(isManagedSource(old.copyWith(label: 'Hub(2)'), origin), isTrue);
    expect(isManagedSource(old.copyWith(label: 'Hub(0)'), origin), isFalse);
    for (final suffix in ['?id=one&id=two', '?token=legacy', '?id=../other']) {
      expect(
        isManagedSource(
          old.copyWith(url: 'https://control.test/api/profile$suffix'),
          origin,
        ),
        isFalse,
      );
    }
    expect(isManagedSource(old.copyWith(label: 'other'), origin), isFalse);
    for (final url in [
      'https://other.test/api/profile',
      'https://control.test:9443/api/profile',
      'https://control.test/api/not-profile',
      'https://user@control.test/api/profile',
    ]) {
      expect(isManagedSource(old.copyWith(url: url), origin), isFalse);
    }
  });
  test('rejects untrusted HTTP, user info, fragments and query strings', () {
    for (final url in [
      '',
      'http://api.test',
      'https://user@api.test',
      'https://api.test?a=b',
      'https://api.test#x',
      'select://group',
    ]) {
      expect(parseHubOrigin(url), isNull);
    }
    expect(parseHubOrigin('http://127.0.0.1:40000'), isNotNull);
  });
}
