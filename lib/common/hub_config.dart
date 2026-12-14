import 'package:fl_clash/enum/enum.dart';
import 'package:fl_clash/models/models.dart';

const hubProfileLabel = 'Hub';
const hubBaseUrl = String.fromEnvironment('HUB_URL');

Uri? parseHubOrigin(String url) {
  final parsed = Uri.tryParse(url.trim());
  if (parsed == null ||
      parsed.host.isEmpty ||
      parsed.userInfo.isNotEmpty ||
      parsed.hasQuery ||
      parsed.hasFragment ||
      (parsed.scheme != 'https' &&
          !(parsed.scheme == 'http' &&
              const {'127.0.0.1', '::1'}.contains(parsed.host)))) {
    return null;
  }
  return parsed.replace(path: parsed.path.replaceAll(RegExp(r'/+$'), ''));
}

final hubOrigin = parseHubOrigin(hubBaseUrl);
final _managedLabel = RegExp(r'^Hub(?:\([1-9][0-9]{0,8}\))?$');
final _legacyId = RegExp(r'^id=[a-zA-Z0-9._-]{1,63}$');
Uri hubProfileUrl(Uri origin) => origin.replace(path: '${origin.path}/profile');

bool isManagedSource(Profile profile, Uri? origin) {
  if (origin == null ||
      profile.type != ProfileType.url ||
      !_managedLabel.hasMatch(profile.label)) {
    return false;
  }
  final source = Uri.tryParse(profile.url);
  if (source == null ||
      source.userInfo.isNotEmpty ||
      source.hasFragment ||
      (source.hasQuery && !_legacyId.hasMatch(source.query)) ||
      source.path != hubProfileUrl(origin).path ||
      source.host != origin.host) {
    return false;
  }
  return source.scheme == origin.scheme && source.port == origin.port ||
      origin.scheme == 'https' && source.scheme == 'http' && source.port == 80;
}

bool isHubProfile(Profile? profile) =>
    profile != null && isManagedSource(profile, hubOrigin);

Profile managedProfile(Uri origin, List<Profile> profiles, int? current) {
  final existing = profiles.where(
    (profile) => isManagedSource(profile, origin),
  );
  final selected =
      existing.where((item) => item.id == current).firstOrNull ??
      existing.firstOrNull;
  final url = hubProfileUrl(origin).toString();
  if (selected != null) return selected.copyWith(url: url, autoUpdate: false);
  return profiles.optimizeLabel(
    Profile.normal(
      label: hubProfileLabel,
      url: url,
    ).copyWith(autoUpdate: false),
  );
}
