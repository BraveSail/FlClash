package core

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
		for _, name := range []string{"mesh", "sample"} {
			if proxy := cfg.Proxies[name]; proxy != nil {
				defer proxy.Close()
			} else {
				t.Errorf("missing internal outbound %s", name)
			}
		}
		if !slices.Contains(ruleStrings(cfg), "Domain,sample.test,mesh") || cfg.Listeners["mesh-in"] == nil || cfg.General.MixedPort != 7890 {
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
	if err != nil || cfg.Listeners["mesh-in"] == nil {
		t.Fatalf("missing scripted listener: %v", err)
	}
	readPublicProfile(t, runningConfigPath())
}
