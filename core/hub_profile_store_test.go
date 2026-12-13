package core

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/metacubex/mihomo/component/mesh"
	"github.com/metacubex/mihomo/component/meshclaims"
	"github.com/metacubex/mihomo/component/profile/cachefile"
	"github.com/metacubex/mihomo/config"
	"github.com/metacubex/mihomo/hub/executor"

	"go.yaml.in/yaml/v3"
)

const hubTestProfile = `mode: rule
proxies: []
mesh:
  directory-url: http://127.0.0.1:1
  directory-token: local-test-only
  directory-resolved: true
  directory-id: local
  device-name: local
  device-os: test
  devices:
    - {name: sample, id: remote, domain: sample.test, port: 23333}
rules: ["MATCH,DIRECT"]
`

func readPublicProfile(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := yaml.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if _, found := fields["mesh"]; found || bytes.Contains(body, []byte("local-test-only")) || bytes.Contains(body, []byte("sample.test")) {
		t.Fatalf("%s contains private device data", filepath.Base(path))
	}
	return body
}

func TestHubStoreMigratesOnceAndTracksOnlyItsOwnRoster(t *testing.T) {
	home := withSpillHome(t, responseSpillThreshold)
	wasInit := isInit.Swap(true)
	t.Cleanup(func() { isInit.Store(wasInit) })
	const id = 9007199254740993
	path, cache := hubProfilePaths(home, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(hubTestProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	store := func(source string, want bool) {
		t.Helper()
		changed, err := handleStoreHubProfile(StoreHubParams{ProfileID: id, Path: source})
		if err != nil || changed != want {
			t.Fatalf("store = %v, %v, want changed %v", changed, err, want)
		}
	}
	store("", true)
	public := readPublicProfile(t, path)
	store("", false)
	store(writeBaseProfile(t, hubTestProfile), false)
	store(writeBaseProfile(t, strings.ReplaceAll(hubTestProfile, "sample.test", "updated.test")), true)
	if !bytes.Equal(public, readPublicProfile(t, path)) {
		t.Fatal("a roster change rewrote the public profile")
	}
	if _, err := handleStoreHubProfile(StoreHubParams{ProfileID: id, Path: writeBaseProfile(t, "mesh: [")}); err == nil {
		t.Fatal("malformed update accepted")
	}
	got, err := loadHubDirectory(id)
	if err != nil || got == nil || len(got.Devices) != 1 || got.Devices[0].Domain != "updated.test" {
		t.Fatalf("missing updated directory: %v", err)
	}
	if got, err := loadHubDirectory(id + 1); got != nil || err != nil {
		t.Fatal("a different profile inherited the directory")
	}
	store(writeBaseProfile(t, string(public)), true)
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("the Hub removed the directory but the cache remains: %v", err)
	}
	store(writeBaseProfile(t, string(public)), false)
}

func TestHubDirectoryOnlyExpandsInMemory(t *testing.T) {
	home := withSpillHome(t, responseSpillThreshold)
	t.Cleanup(func() {
		if db := cachefile.Cache().DB; db != nil && filepath.Dir(db.Path()) == home {
			_ = db.Close()
		}
	})
	const id = 123
	path, _ := hubProfilePaths(home, id)
	if _, err := storeHubProfile(home, id, []byte(hubTestProfile)); err != nil {
		t.Fatal(err)
	}
	base := &SetupBase{Path: path, Overlay: "mixed-port: 7890\nrules: []"}
	preview, err := handleBuildProfile(base)
	if err != nil {
		t.Fatal(err)
	}
	readPublicProfile(t, preview)
	check := func(cfg *config.Config, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.MeshSession.HasName("sample.test") || cfg.Proxies["mesh"] != nil || cfg.Proxies["sample"] != nil || slices.Contains(ruleStrings(cfg), "Domain,sample.test,mesh") || cfg.Listeners["mesh-in"] != nil || cfg.General.MixedPort != 7890 {
			t.Fatalf("lost runtime directory, listener or host overrides: %v", ruleStrings(cfg))
		}
	}
	check(loadSetupConfig(&SetupParams{HubProfileID: id, Base: base}))
	readPublicProfile(t, runningConfigPath())
	check(loadSetupConfig(&SetupParams{HubProfileID: id}))
	previous := appliedHubProfileID.Swap(id)
	t.Cleanup(func() { appliedHubProfileID.Store(previous) })
	check(executor.ParseWithPath(runningConfigPath()))
	plain, err := loadSetupConfig(&SetupParams{})
	if err != nil || plain.Proxies["mesh"] != nil {
		t.Fatalf("a non-Hub apply picked up the directory: %v", err)
	}
	if err := os.WriteFile(path, []byte("mode: global\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadHubDirectory(id); got != nil || err != nil {
		t.Fatal("a replaced profile inherited stale private data")
	}
}

func TestHubPublishKeepsLargeIDsAndCleansMergedYAML(t *testing.T) {
	home := withSpillHome(t, responseSpillThreshold)
	const id = 9007199254740993
	path, _ := hubProfilePaths(home, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	prefs := `{"flutter.config":"{\"currentProfileId\":9007199254740993}"}`
	if err := os.WriteFile(filepath.Join(home, "shared_preferences.json"), []byte(prefs), 0o600); err != nil {
		t.Fatal(err)
	}
	source := `<<: {mesh: {directory-token: local-test-only}, mode: rule}
hosts: {mesh: "127.0.0.1"}
proxies: [{name: a, type: socks5, server: 127.0.0.1, port: 1080, reality-opts: {short-id: 0123}}]
`
	if !publishToAppProfile([]byte(source)) {
		t.Fatal("publish failed")
	}
	body := readPublicProfile(t, path)
	if !bytes.Contains(body, []byte("0123")) || !bytes.Contains(body, []byte("127.0.0.1")) {
		t.Fatal("unrelated nested keys or short-id lost")
	}
	if block, err := loadHubDirectory(id); err != nil || block == nil || block.DirectoryToken != "local-test-only" {
		t.Fatalf("missing private data from merge key: %v", err)
	}
}

func TestHubRejectedCandidatePreservesKnownGoodPair(t *testing.T) {
	home := withSpillHome(t, responseSpillThreshold)
	const id = 17
	old := appliedHubProfileID.Swap(id)
	defer appliedHubProfileID.Store(old)
	path, _ := hubProfilePaths(home, id)
	if _, err := storeHubProfile(home, id, []byte(hubTestProfile)); err != nil {
		t.Fatal(err)
	}
	initial := readPublicProfile(t, path)
	if _, err := storeHubProfile(home, id, []byte("rules: ['MATCH,nonexistent-group']")); err == nil {
		t.Fatal("invalid rule committed")
	}
	if got := readPublicProfile(t, path); !bytes.Equal(initial, got) {
		t.Fatal("invalid candidate replaced last good")
	}
	if _, err := storeHubProfile(home, id, []byte(strings.ReplaceAll(hubTestProfile, "sample.test", "other.test"))); err != nil {
		t.Fatal(err)
	}
	if err := settleHubProfile(id, false); err != nil {
		t.Fatal(err)
	}
	block, err := loadHubDirectory(id)
	if err != nil || block.Devices[0].Domain != "sample.test" {
		t.Fatalf("rollback failed: %v", err)
	}
	if err := os.WriteFile(runningConfigPath(), initial, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSetupConfig(&SetupParams{HubProfileID: id, Base: &SetupBase{Path: path, Overlay: "rules: [\"MATCH,missing-target\"]"}}); err == nil {
		t.Fatal("invalid overlay accepted")
	}
	if got := readPublicProfile(t, runningConfigPath()); !bytes.Equal(initial, got) {
		t.Fatal("overwrote last runtime file")
	}
}

func TestScriptedMeshLivesOnlyInRuntime(t *testing.T) {
	home := withSpillHome(t, responseSpillThreshold)
	path, _ := hubProfilePaths(home, 19)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(hubTestProfile), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadSetupConfig(&SetupParams{ScriptProfileID: 19, Base: &SetupBase{Path: path, Overlay: "rules: [\"MATCH,DIRECT\"]"}})
	if err != nil || !cfg.MeshSession.HasName("sample.test") || cfg.Listeners["mesh-in"] != nil {
		t.Fatalf("missing scripted listener: %v", err)
	}
	readPublicProfile(t, runningConfigPath())
}

func TestHubRosterUpdatesWithoutProfileReload(t *testing.T) {
	home := withSpillHome(t, responseSpillThreshold)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") }))
	defer server.Close()
	local, err := mesh.LoadOrCreateKeys(home)
	if err != nil {
		t.Fatal(err)
	}
	other, err := mesh.LoadOrCreateKeys(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := int64(777)
	oldID := appliedHubProfileID.Swap(0)
	oldConfig := currentConfig
	defer func() {
		executor.ApplyMesh(nil, nil)
		meshclaims.Publish(nil)
		currentConfig = oldConfig
		appliedHubProfileID.Store(oldID)
		if db := cachefile.Cache().DB; db != nil && filepath.Dir(db.Path()) == home {
			db.Close()
		}
	}()
	now := time.Now().Add(time.Hour).Unix()
	render := func(rev int64, name string, port int) (bool, error) {
		yaml := fmt.Sprintf(`mode: global
rules: ["MATCH,REJECT"]
mesh:
  directory-url: %s
  directory-id: a
  listener: {listen: "127.0.0.1"}
  valid-until: %d
  peer-auth: pair-v1
  devices:
    - {name: a, id: a, port: 23955, uuid: %s, encryption: %s}
    - {name: b, id: b, domain: %s, port: %d, uuid: %s, encryption: %s, addr: "2001:db8::2"}
`, server.URL, now, local.UUID, local.Encryption, name, port, other.UUID, other.Encryption)
		return storeHubVersion(home, id, []byte(yaml), StoreHubParams{Revision: rev, Source: "poll", ETag: fmt.Sprint(rev)})
	}
	if changed, e := render(1, "original.test", 23231); e != nil || !changed {
		t.Fatal(changed, e)
	}
	path, cache := hubProfilePaths(home, id)
	public, err := os.ReadFile(path)
	if err != nil || bytes.Contains(public, []byte("mesh:")) {
		t.Fatal("public roster", err)
	}
	dir, err := loadHubDirectory(id)
	if err != nil {
		t.Fatal(err)
	}
	base, err := loadConfigWithDirectory(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	currentConfig = base
	appliedHubProfileID.Store(id)
	if e := executor.ApplyMesh(base.MeshSession, nil); e != nil {
		t.Fatal(e)
	}
	first := base.MeshSession
	if changed, e := render(2, "renamed.test", 24444); e != nil || changed {
		t.Fatal("requested full reload", changed, e)
	}
	if currentConfig != base || currentConfig.MeshSession == first || !currentConfig.MeshSession.HasName("renamed.test") {
		t.Fatal("not a mesh-only change")
	}
	if state, _, _ := meshclaims.Current().Lookup("original.test"); state != meshclaims.Guarded {
		t.Fatal("forgot former name")
	}
	if got := meshclaims.Current().Members["b"]; got.Port != 24444 || !got.Addr.Is6() {
		t.Fatal("stale endpoint")
	}
	view := meshclaims.Current()
	if _, e := render(1, "original.test", 23231); e == nil {
		t.Fatal("stale revision accepted")
	}
	if _, e := render(3, "bad.test", 70000); e == nil {
		t.Fatal("bad port committed")
	}
	if meshclaims.Current() != view {
		t.Fatal("lost current generation")
	}
	stored, _ := os.ReadFile(cache)
	if !bytes.Contains(stored, []byte("renamed.test")) || bytes.Contains(stored, []byte("bad.test")) {
		t.Fatal("bad disk generation")
	}
	if b, e := os.ReadFile(path); e != nil || !bytes.Equal(b, public) {
		t.Fatal("public profile changed")
	}
}
