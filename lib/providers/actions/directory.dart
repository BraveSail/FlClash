part of '../action.dart';

typedef _DirectoryOffer = ({String id, String path});

class _DirectoryLink {
  _DirectoryLink(this._readRef, this._core);
  final Ref Function() _readRef;
  final CoreController Function() _core;
  StreamSubscription<Map<String, dynamic>>? _changes;
  int? _profile;
  int _epoch = 0;
  String? _lastOffer;
  bool _disposed = false;
  Ref get _ref => _readRef();

  void dispose() {
    _disposed = true;
    _epoch++;
    unawaited(_changes?.cancel());
  }

  void _listen(int id, int epoch) {
    if (_disposed || _epoch != epoch || _changes != null) return;
    _changes = _core().api.watchDirectory().listen(
      (state) {
        if (_disposed ||
            _epoch != epoch ||
            state['profileId'] != id ||
            _ref.read(currentProfileIdProvider) != id) {
          return;
        }
        final next = state['pending'];
        if (next is! Map) {
          _lastOffer = null;
          return;
        }
        final ticket = next['id'];
        if (ticket is! String || ticket == _lastOffer) return;
        _lastOffer = ticket;
        _ref
            .read(setupActionProvider.notifier)
            .applyProfileDebounce(force: true, silence: true);
      },
      onError: (Object error) {
        if (!_disposed && _epoch == epoch) {
          commonPrint.log('Directory stream ended', logLevel: LogLevel.warning);
        }
      },
      onDone: () {
        if (_epoch == epoch) _changes = null;
      },
    );
  }

  Future<_DirectoryOffer?> select(Profile? profile) async {
    final origin = hubOrigin;
    if (origin == null || _disposed || _ref.read(safeModeProvider)) return null;
    final managed = isHubProfile(profile)
        ? profile
        : _ref.read(profilesProvider).where(isHubProfile).firstOrNull;
    if (managed == null) {
      if (_profile != null) {
        _epoch++;
        await _changes?.cancel();
        _changes = null;
        await _core().api.unbindDirectory();
        _profile = null;
        _lastOffer = null;
      }
      return null;
    }
    final id = managed.id;
    final inactive = id != profile?.id;
    if (_profile != id) {
      _epoch++;
      await _changes?.cancel();
      _changes = null;
      _lastOffer = null;
      _profile = id;
    }
    final epoch = _epoch;
    final state = await _core().api.bindDirectory(
      url: origin.toString(),
      profileId: id,
      inactive: inactive,
      deviceName: Platform.localHostname,
      deviceOs: Platform.operatingSystem,
    );
    if (_disposed ||
        epoch != _epoch ||
        state['profileId'] != id ||
        _ref.read(currentProfileIdProvider) != profile?.id) {
      throw StateError('The managed profile changed during binding');
    }
    if (inactive) {
      _epoch++;
      await _changes?.cancel();
      _changes = null;
      _lastOffer = null;
      return null;
    }
    final candidate = state['pending'];
    _lastOffer = candidate is Map ? candidate['id'] as String? : null;
    _listen(id, epoch);
    if (candidate is! Map) return null;
    final ticket = candidate['id'];
    final path = candidate['path'];
    if (ticket is! String ||
        path is! String ||
        !RegExp(
          r'^mesh-directory/[0-9a-f]{64}/candidate\.yaml$',
        ).hasMatch(path)) {
      throw StateError('Invalid directory candidate');
    }
    return (id: ticket, path: join(await appPath.homeDirPath, path));
  }

  Future<void> refresh() async {
    if (_disposed || _profile == null || _ref.read(safeModeProvider)) return;
    _lastOffer = null;
    await _core().api.refreshDirectory();
    final id = _profile;
    if (!_disposed && id != null) {
      _listen(id, _epoch);
    }
  }

  void rejected(_DirectoryOffer? offer) {
    if (offer != null && offer.id == _lastOffer) _lastOffer = null;
  }

  void disconnected() {
    _epoch++;
    unawaited(_changes?.cancel());
    _changes = null;
    _lastOffer = null;
  }
}
