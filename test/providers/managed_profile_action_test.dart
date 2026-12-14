import 'package:fl_clash/common/hub_config.dart';
import 'package:fl_clash/models/models.dart';
import 'package:fl_clash/providers/action.dart';
import 'package:fl_clash/providers/app.dart';
import 'package:fl_clash/providers/config.dart';
import 'package:fl_clash/providers/database.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

import '../helpers/test_profiles.dart';

class _Profiles extends TestProfiles {
  _Profiles(super.initial);

  int writes = 0;

  @override
  Future<void> putAndWait(Profile profile) async {
    writes++;
    put(profile);
  }
}

class _Refresh extends SetupAction {
  int requests = 0;

  @override
  void build() {}

  @override
  Future<void> refreshDirectory() async {
    requests++;
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  final personal = Profile.normal(
    label: 'Hub',
    url: 'https://personal.invalid/feed',
  ).copyWith(id: 14);
  final origin = hubOrigin;
  final refresh = _Refresh();

  ProviderContainer open(
    _Profiles profiles,
    int selected, {
    bool safe = false,
    _Refresh? setup,
  }) {
    final container = ProviderContainer(
      overrides: [
        safeModeProvider.overrideWithValue(safe),
        profilesProvider.overrideWith(() => profiles),
        currentProfileIdProvider.overrideWithBuild((_, _) => selected),
        if (setup != null) setupActionProvider.overrideWith(() => setup),
      ],
    );
    addTearDown(container.dispose);
    container.listen(currentProfileIdProvider, (_, _) {});
    container.listen(profilesProvider, (_, _) {});
    return container;
  }

  test(
    'safe mode never changes the selected source or saves a profile',
    () async {
      final state = _Profiles([personal]);
      final app = open(state, personal.id, safe: true);
      await app.read(profilesActionProvider.notifier).ensureHubProfile();
      expect(app.read(currentProfileIdProvider), personal.id);
      expect(app.read(profilesProvider), [personal]);
      expect(state.writes, 0);
    },
  );

  if (origin == null) {
    test('an unmanaged build leaves a user profile named Hub alone', () async {
      final state = _Profiles([personal]);
      final app = open(state, personal.id);
      await app.read(profilesActionProvider.notifier).ensureHubProfile();
      expect(app.read(profilesProvider), [personal]);
      expect(state.writes, 0);
    });
    return;
  }

  test(
    'activating another source keeps just one managed row across restarts',
    () async {
      final state = _Profiles([personal]);
      final app = open(state, personal.id);
      final actions = app.read(profilesActionProvider.notifier);
      await actions.ensureHubProfile();
      await actions.ensureHubProfile();
      final saved = app.read(profilesProvider);
      final managed = saved.singleWhere(isHubProfile);
      expect(managed.label, 'Hub(1)');
      expect(saved, hasLength(2));
      expect(saved, contains(personal));
      expect(app.read(currentProfileIdProvider), personal.id);
      expect(state.writes, 1);

      final next = _Profiles(List.of(saved));
      final reopened = open(next, managed.id);
      final restarted = reopened.read(profilesActionProvider.notifier);
      await restarted.ensureHubProfile();
      expect(reopened.read(currentProfileIdProvider), managed.id);
      expect(reopened.read(profilesProvider), saved);
      expect(next.writes, 0);
    },
  );

  test(
    'managed refresh and removal do not replace an active personal source',
    () async {
      final managed = managedProfile(origin, [personal], personal.id);
      final state = _Profiles([personal, managed]);
      final app = open(state, personal.id, setup: refresh);
      final actions = app.read(profilesActionProvider.notifier);
      await actions.updateProfile(managed);
      expect(refresh.requests, 1);
      await actions.deleteProfile(managed.id);
      expect(app.read(profilesProvider), [personal, managed]);
      expect(app.read(currentProfileIdProvider), personal.id);
      expect(state.writes, 0);
    },
  );

  test(
    'an older managed profile keeps its ID, script and selections',
    () async {
      final legacy =
          Profile.normal(
            label: 'Hub(1)',
            url: hubProfileUrl(
              origin,
            ).replace(queryParameters: {'id': 'old'}).toString(),
          ).copyWith(
            id: 71,
            scriptId: 9,
            selectedMap: const {'test': 'A'},
            autoUpdate: true,
          );
      final state = _Profiles([personal, legacy]);
      final app = open(state, legacy.id);
      final actions = app.read(profilesActionProvider.notifier);
      await actions.ensureHubProfile();
      await actions.ensureHubProfile();
      final restored = app.read(profilesProvider).singleWhere(isHubProfile);
      expect(restored.id, 71);
      expect(restored.scriptId, 9);
      expect(restored.selectedMap, legacy.selectedMap);
      expect(restored.autoUpdate, isFalse);
      expect(restored.url, hubProfileUrl(origin).toString());
      expect(app.read(currentProfileIdProvider), legacy.id);
      expect(state.writes, 1);
    },
  );
}
