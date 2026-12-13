import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:fl_clash/common/common.dart';
import 'package:fl_clash/enum/enum.dart';
import 'package:fl_clash/models/models.dart';
import 'package:fl_clash/providers/action.dart';
import 'package:fl_clash/providers/config.dart';
import 'package:fl_clash/providers/core.dart';
import 'package:fl_clash/providers/database.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

const _hubPollInterval = Duration(minutes: 5);
const _hubFetchTimeout = Duration(seconds: 20);
const _hubResumeMinInterval = Duration(seconds: 30);
const _hubFreshnessWindow = Duration(seconds: 30);
const _hubWatchPingInterval = Duration(seconds: 45);
const _hubWatchRetryFloor = Duration(seconds: 2);
const _hubWatchRetryCeiling = Duration(minutes: 2);
const _hubWatchHealthyDuration = Duration(seconds: 15);
const _hubMaxProfileBytes = 4 << 20;

/// Manages passive background updates (WebSocket push + periodic ETag poll)
/// for the built-in Hub subscription on Windows and Android.
///
/// The core never pulls from the Hub in app mode; this controller is the sole
/// passive updater, validating every pulled YAML through the core and only
/// reloading the core when the built-in Hub profile is currently active.
class HubSync extends Notifier<bool> {
  HubConfig _config = defaultHubConfig;
  String? _deviceId;
  String? _etag;
  int _generation = 0;
  int _revision = 0;
  int _received = 0;
  HttpClient? _pollClient;
  Timer? _pollTimer;
  WebSocket? _activeSocket;
  DateTime? _lastPollAttempt;
  Future<bool>? _pollInFlight;
  Future<void> _commitQueue = Future<void>.value();
  bool _disposed = false;

  @override
  bool build() {
    ref.onDispose(() {
      _disposed = true;
      stop();
    });
    return false;
  }

  /// Starts passive sync for [deviceId]. Idempotent if already running for the
  /// same device and Hub configuration.
  void start({required String deviceId, HubConfig? config}) {
    final effectiveConfig = config ?? defaultHubConfig;
    if (!effectiveConfig.isConfigured || deviceId.isEmpty) {
      return;
    }
    if (state && _deviceId == deviceId && _config == effectiveConfig) {
      return;
    }
    stop();
    _config = effectiveConfig;
    _deviceId = deviceId;
    _etag = null;
    _revision = 0;
    _received = 0;
    final generation = ++_generation;
    state = true;

    _pollTimer = Timer.periodic(_hubPollInterval, (_) {
      unawaited(pollOnce());
    });
    unawaited(_watchLoop(generation));
    unawaited(_initialSyncIfStale());
  }

  /// Stops all passive sync timers and closes any open watch socket.
  void stop() {
    _generation++;
    _pollClient?.close(force: true);
    _pollClient = null;
    _pollInFlight = null;
    _lastPollAttempt = null;
    _deviceId = null;
    _pollTimer?.cancel();
    _pollTimer = null;
    final socket = _activeSocket;
    _activeSocket = null;
    if (socket != null) {
      unawaited(socket.close().catchError((Object _) {}));
    }
    if (!_disposed && state) {
      state = false;
    }
  }

  /// Called when the app returns to foreground (e.g. Android wake / resume).
  void onAppResumed() {
    if (!state || _deviceId == null) return;
    final last = _lastPollAttempt;
    if (last != null &&
        DateTime.now().difference(last) < _hubResumeMinInterval) {
      return;
    }
    unawaited(pollOnce());
  }

  Future<void> _initialSyncIfStale() async {
    final hub = _findHubProfile();
    if (hub == null) return;
    final profileFile = File(await appPath.getProfilePath(hub.id.toString()));
    final exists = await profileFile.exists();
    final lastUpdate = hub.lastUpdateDate;
    final isFresh =
        exists &&
        await File(
          await appPath.getProviderDirPath(hub.id, 'hub.json'),
        ).exists() &&
        lastUpdate != null &&
        DateTime.now().difference(lastUpdate) < _hubFreshnessWindow;
    if (!isFresh) {
      await pollOnce();
    }
  }

  /// Performs a single conditional HTTP poll (`If-None-Match`) against the Hub.
  /// Returns `true` if the profile content changed and was committed.
  Future<bool> pollOnce() {
    final existing = _pollInFlight;
    if (existing != null) return existing;
    final task = _doPoll(_generation);
    _pollInFlight = task;
    return task.whenComplete(() {
      if (identical(_pollInFlight, task)) {
        _pollInFlight = null;
      }
    });
  }

  bool owns(Profile profile) =>
      !_disposed && state && _findHubProfile()?.id == profile.id;

  Future<bool> _doPoll(int generation) async {
    final deviceId = _deviceId;
    if (_disposed || !state || deviceId == null || !_config.isConfigured) {
      return false;
    }
    _lastPollAttempt = DateTime.now();
    final config = _config;
    final uri = config.profileUri(deviceId);
    final client = _createClient();
    _pollClient = client;
    final startedAt = _received;
    final deadline = Timer(_hubFetchTimeout, () => client.close(force: true));
    try {
      final identity = await loadOrCreateHubIdentity();
      if (identity.deviceId != deviceId) return false;
      final request = await client.getUrl(uri).timeout(_hubFetchTimeout);
      request.followRedirects = false;
      (await identity.signGet(uri)).forEach(request.headers.set);
      final hub = _findHubProfile();
      if (hub == null || !_active(generation)) return false;
      if (_etag != null) {
        var valid = false;
        try {
          valid = await ref
              .read(coreHandlerProvider)
              .storeHubProfile(hub.id, check: true)
              .timeout(_hubFetchTimeout);
        } on Exception {
          valid = false;
        }
        if (!_active(generation)) return false;
        if (!valid && _received == startedAt) {
          _etag = null;
          _revision = 0;
        }
      }
      final etag = _etag;
      if (etag != null && etag.isNotEmpty) {
        request.headers.set(HttpHeaders.ifNoneMatchHeader, etag);
      }
      final response = await request.close().timeout(_hubFetchTimeout);
      if (response.statusCode == HttpStatus.notModified) {
        await response.drain<void>().timeout(_hubFetchTimeout);
        return false;
      }
      if (response.statusCode != HttpStatus.ok) {
        await response.drain<void>().timeout(_hubFetchTimeout);
        if ((response.statusCode == HttpStatus.unauthorized ||
                response.statusCode == HttpStatus.forbidden) &&
            _active(generation) &&
            startedAt == _received &&
            _findHubProfile()?.id == hub.id) {
          await ref
              .read(coreHandlerProvider)
              .storeHubProfile(hub.id, revision: _revision, source: 'revoked');
          if (!_active(generation) || startedAt != _received) return false;
          _revision = 0;
          _etag = null;
          await _registerPending(client, config, identity);
        }
        commonPrint.log(
          'hubSync poll returned HTTP ${response.statusCode}',
          logLevel: LogLevel.warning,
        );
        return false;
      }
      final bytes = await _readBoundedBytes(
        response,
        _hubMaxProfileBytes,
      ).timeout(_hubFetchTimeout);
      deadline.cancel();
      if (bytes == null || bytes.isEmpty) {
        return false;
      }
      final responseEtag = response.headers
          .value(HttpHeaders.etagHeader)
          ?.trim();
      final revision =
          int.tryParse(response.headers.value('x-mesh-revision') ?? '') ?? 0;
      if (generation != _generation ||
          (revision == 0 && startedAt != _received)) {
        return false;
      }
      return await _enqueueCommit(
        bytes,
        generation,
        revision,
        responseEtag,
        'poll',
      );
    } catch (error) {
      if (generation != _generation) return false;
      commonPrint.log(
        'hubSync poll error: ${compactError(error)}',
        logLevel: LogLevel.warning,
      );
      return false;
    } finally {
      deadline.cancel();
      if (identical(client, _pollClient)) _pollClient = null;
      client.close(force: true);
    }
  }

  Future<void> _registerPending(
    HttpClient client,
    HubConfig config,
    HubIdentity identity,
  ) async {
    final request = await client
        .postUrl(config.registerUri)
        .timeout(_hubFetchTimeout);
    request.followRedirects = false;
    request.headers.contentType = ContentType.json;
    request.write(
      jsonEncode({
        'id': identity.deviceId,
        'publicKey': await identity.publicKey(),
      }),
    );
    final response = await request.close().timeout(_hubFetchTimeout);
    await response.drain<void>().timeout(_hubFetchTimeout);
  }

  Future<void> _watchLoop(int generation) async {
    var backoff = _hubWatchRetryFloor;
    while (!_disposed && generation == _generation) {
      final deviceId = _deviceId;
      if (deviceId == null || !_config.isConfigured) return;

      final base = _config.watchUri(deviceId);
      final uri = base.replace(
        queryParameters: {...base.queryParameters, 'etag': ?_etag},
      );
      final client = _createClient();
      final connectedAt = DateTime.now();
      var receivedValidMessage = false;
      WebSocket? socket;
      try {
        final identity = await loadOrCreateHubIdentity();
        if (identity.deviceId != deviceId) return;
        socket = await WebSocket.connect(
          uri.toString(),
          headers: await identity.signGet(uri),
          customClient: client,
        ).timeout(_hubFetchTimeout);
        if (_disposed || generation != _generation) {
          await socket.close();
          return;
        }
        socket.pingInterval = _hubWatchPingInterval;
        _activeSocket = socket;

        await for (final message in socket) {
          if (_disposed || generation != _generation) {
            break;
          }
          if (await _handleWatchMessage(message, generation)) {
            receivedValidMessage = true;
          }
        }
      } catch (error) {
        if (!_disposed && generation == _generation) {
          commonPrint.log(
            'hubSync watch ended: ${compactError(error)}',
            logLevel: LogLevel.debug,
          );
        }
      } finally {
        if (identical(_activeSocket, socket)) {
          _activeSocket = null;
        }
        if (socket != null) {
          unawaited(socket.close().catchError((Object _) {}));
        }
        client.close(force: true);
      }

      if (_disposed || generation != _generation) {
        return;
      }
      final healthy =
          receivedValidMessage ||
          DateTime.now().difference(connectedAt) >= _hubWatchHealthyDuration;
      if (healthy) {
        backoff = _hubWatchRetryFloor;
      } else {
        final nextMs = backoff.inMilliseconds * 2;
        backoff = Duration(
          milliseconds: nextMs > _hubWatchRetryCeiling.inMilliseconds
              ? _hubWatchRetryCeiling.inMilliseconds
              : nextMs,
        );
      }
      await Future<void>.delayed(backoff);
    }
  }

  Future<bool> _handleWatchMessage(Object? message, int generation) async {
    final String text;
    if (message is String) {
      text = message;
    } else if (message is List<int>) {
      text = utf8.decode(message, allowMalformed: true);
    } else {
      return false;
    }
    if (text.isEmpty) return false;
    try {
      final decoded = jsonDecode(text);
      if (decoded is! Map) return false;
      if (decoded['type'] == 'heartbeat') return true;
      if (decoded['type'] != 'profile') return false;
      final yaml = decoded['yaml'];
      if (yaml is! String || yaml.trim().isEmpty) return false;
      final etag = (decoded['etag'] as String?)?.trim();
      final bytes = utf8.encode(yaml);
      if (bytes.length > _hubMaxProfileBytes) return false;
      await _enqueueCommit(
        bytes,
        generation,
        (decoded['revision'] as int?) ?? 0,
        etag,
        'watch',
      );
      return true;
    } catch (error) {
      commonPrint.log(
        'hubSync watch message ignored: ${compactError(error)}',
        logLevel: LogLevel.debug,
      );
      return false;
    }
  }

  Future<bool> _enqueueCommit(
    Uint8List bytes,
    int generation,
    int revision,
    String? etag,
    String source,
  ) {
    if (!_active(generation)) return Future.value(false);
    _received++;
    final id = _findHubProfile()?.id;
    final completer = Completer<bool>();
    _commitQueue = _commitQueue.then((_) async {
      try {
        if (!_active(generation) ||
            id == null ||
            _findHubProfile()?.id != id ||
            (_revision > 0 && revision <= _revision)) {
          completer.complete(false);
          return;
        }
        if (etag != null && etag.isNotEmpty && etag == _etag) {
          _revision = revision;
          completer.complete(false);
          return;
        }
        final changed = await _commitYamlBytes(
          bytes,
          generation,
          revision,
          etag,
          source,
        );
        if (_active(generation) && _findHubProfile()?.id == id) {
          _revision = revision;
          _etag = etag;
        }
        completer.complete(changed);
      } catch (error, stackTrace) {
        completer.completeError(error, stackTrace);
      }
    });
    return completer.future;
  }

  bool _active(int gen) => !_disposed && gen == _generation && state;

  Future<bool> _commitYamlBytes(
    Uint8List bytes,
    int generation,
    int revision,
    String? etag,
    String source,
  ) async {
    if (!_active(generation)) return false;
    final deviceId = _deviceId;
    if (deviceId == null) return false;
    final hub = _findHubProfile();
    if (hub == null) return false;

    final core = ref.read(coreHandlerProvider);
    final changed = await hub.saveHubFile(
      bytes,
      validate: (path, key) => core.validateProfile(path, key),
      storeHub: (id, {path}) async {
        if (!_active(generation) || _findHubProfile()?.id != id) return false;
        return core.storeHubProfile(
          id,
          path: path,
          revision: revision,
          etag: etag,
          source: source,
        );
      },
    );
    if (!changed || !_active(generation)) return false;

    final latest = ref.read(profilesProvider).getProfile(hub.id);
    if (latest == null) return false;

    final canonicalUrl = _config.profileUri(deviceId).toString();
    ref
        .read(profilesProvider.notifier)
        .put(
          latest.copyWith(
            label: hubProfileLabel,
            url: canonicalUrl,
            autoUpdate: true,
            lastUpdateDate: DateTime.now(),
          ),
        );

    if (ref.read(currentProfileIdProvider) == latest.id) {
      final ok = await ref
          .read(setupActionProvider.notifier)
          .applyProfile(silence: true, force: true);
      if (!ok && _active(generation)) {
        await core.storeHubProfile(latest.id);
        throw const FormatException('Hub configuration was not applied');
      }
    }
    return true;
  }

  Profile? _findHubProfile() {
    final profiles = ref.read(profilesProvider);
    final currentId = ref.read(currentProfileIdProvider);
    Profile? fallback;
    for (final profile in profiles) {
      if (!_config.isHubProfile(profile)) continue;
      if (profile.id == currentId) return profile;
      fallback ??= profile;
    }
    return fallback;
  }

  HttpClient _createClient() {
    final client = HttpClient()
      ..connectionTimeout = _hubFetchTimeout
      ..badCertificateCallback = ((_, _, _) => false)
      ..findProxy = (uri) => FlClashHttpOverrides.hubRoute(ref.read, uri);
    return client;
  }
}

final hubSyncProvider = NotifierProvider<HubSync, bool>(HubSync.new);

Future<Uint8List?> _readBoundedBytes(
  HttpClientResponse response,
  int maxBytes,
) async {
  final builder = BytesBuilder(copy: false);
  var total = 0;
  await for (final chunk in response) {
    total += chunk.length;
    if (total > maxBytes) {
      return null;
    }
    builder.add(chunk);
  }
  return builder.takeBytes();
}
