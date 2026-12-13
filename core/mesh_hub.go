package core

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/metacubex/mihomo/common/yaml"
	"github.com/metacubex/mihomo/component/dialer"
	"github.com/metacubex/mihomo/component/hubprofile"
	meshident "github.com/metacubex/mihomo/component/mesh"
	"github.com/metacubex/mihomo/component/profile/cachefile"
	"github.com/metacubex/mihomo/config"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/hub"
	"github.com/metacubex/mihomo/hub/executor"
	"github.com/metacubex/mihomo/log"
)

var (
	meshHubMu     sync.Mutex
	meshHubCancel context.CancelFunc
	// meshHubKey identifies the channel that is running, so a configuration
	// change that leaves the hub alone does not restart it.
	meshHubKey       string
	lastPushedConfig *config.Config
	lastPushedHash   [32]byte
)

// startMeshHub keeps this device's configuration in step with the hub that owns
// it, when the configuration that was just applied asks for one - or when the
// build itself names a hub and the configuration says nothing.
//
// Called from every configuration apply, so it is idempotent: the same hub
// leaves the running channel alone, and a changed one replaces it.
func startMeshHub() {
	block := meshHubBlock()
	if block == nil || !block.Enabled() {
		stopMeshHub()
		return
	}
	key := block.URL + "\x00" + block.ID + "\x00" + block.Token

	meshHubMu.Lock()
	if key == meshHubKey {
		meshHubMu.Unlock()
		return
	}
	if meshHubCancel != nil {
		meshHubCancel()
		meshHubCancel = nil
	}
	meshHubKey = key
	meshHubMu.Unlock()

	if err := block.Validate(); err != nil {
		log.Warnln("[Profile] the hub block is incomplete, staying on the file: %s", err.Error())
		return
	}

	// First contact is a registration, not a pull: the hub only hands a
	// profile to a device whose key it knows, and it only knows a key that was
	// offered. A device that has never been seen registers itself and waits to
	// be let in; the next attempt - the poll, a minute later - is signed and
	// succeeds.
	//
	// None of this may run on the caller's goroutine: this is called from the
	// apply that answers the app's setup, and that answer must not wait on a
	// hub - the tunnel and DNS were just rebuilt, so a registration issued here
	// can sit on a route that is not carrying yet, and the app times out on a
	// core that finished its work.
	ctx, cancel := context.WithCancel(context.Background())
	meshHubMu.Lock()
	meshHubCancel = cancel
	meshHubMu.Unlock()
	safeGo("hub sync", func() {
		registerDeviceKey(*block)

		var pending atomic.Pointer[[]byte]
		block.MemoryOnly = true
		client, err := hubprofile.New(*block, func(body []byte) error {
			if err := applyPushedProfile(ctx, body); err != nil {
				return err
			}
			pending.Store(&body)
			tryPublish(&pending)
			return nil
		})
		if err != nil {
			log.Warnln("[Profile] %s", err.Error())
			cancel()
			return
		}
		log.Infoln("[Profile] this device takes its configuration from %s as %q", block.URL, block.ID)
		client.Start(ctx)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				tryPublish(&pending)
			}
		}
	})
}

// The first pull can precede the app's profile selection. A 304 won't retry it.
func tryPublish(pending *atomic.Pointer[[]byte]) {
	if body := pending.Load(); body != nil && publishToAppProfile(*body) {
		pending.CompareAndSwap(body, nil)
	}
}

func stopMeshHub() {
	meshHubMu.Lock()
	defer meshHubMu.Unlock()
	if meshHubCancel != nil {
		meshHubCancel()
		meshHubCancel = nil
	}
	meshHubKey = ""
}

// applyPushedProfile installs a whole configuration the hub pushed, through the
// same executor the app's own updates use.
func applyPushedProfile(ctx context.Context, pulled []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	configMu.Lock()
	defer configMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	hash, err := config.ProfileWithoutMesh(pulled)
	if err != nil {
		return err
	}
	if currentConfig != nil && lastPushedConfig == currentConfig && hash == lastPushedHash {
		raw, e := config.UnmarshalRawConfig(pulled)
		if e != nil {
			return e
		}
		candidate, e := config.PrepareMesh(raw.Mesh, currentConfig.MeshSession.ReservedPorts())
		if e != nil {
			return e
		}
		if ctx.Err() != nil {
			candidate.Close()
			return ctx.Err()
		}
		if e = executor.ApplyMesh(candidate, nil); e != nil {
			return e
		}
		currentConfig.MeshSession = candidate
		return nil
	}
	parsed, err := executor.ParseWithBytes(pulled)
	if err != nil {
		return err
	}
	// A pushed profile is a profile: proxies, groups, providers, rules. Its
	// ports, TUN, DNS and controller are the publishing device's, not this
	// host's - applying them rebinds mixed 7890 to the hub's own numbering and a
	// device that was proxying fine minutes earlier answers nothing on the port
	// its app was told to use.
	merged := withPlatformLimits(parsed)
	if currentConfig != nil {
		merged.General = currentConfig.General
		merged.DNS = currentConfig.DNS
		merged.Controller = currentConfig.Controller
		merged.Experimental = currentConfig.Experimental
		merged.NTP = currentConfig.NTP
		merged.Profile = currentConfig.Profile
		merged.Sniffer = currentConfig.Sniffer
		merged.Listeners = currentConfig.Listeners
	}
	if ctx.Err() != nil {
		merged.MeshSession.Close()
		return ctx.Err()
	}
	if err = hub.ApplyConfig(merged); err != nil {
		return err
	}
	currentConfig = merged
	lastPushedConfig, lastPushedHash = merged, hash
	if merged.General != nil {
		noteCoreEvent("pushed profile applied; host ports kept (mixed %d)", merged.General.MixedPort)
	}
	// The pushed configuration's groups start at their first member; the picks
	// the device already made are not part of it and would be lost here. What
	// the core stored when those picks were made is what puts them back.
	patchSelectGroup(cachefile.Cache().SelectedMap())
	updateListeners(currentConfig)
	bumpRouteEpoch()
	return nil
}

// registerDeviceKey offers this device's public key to the hub.
//
// It is idempotent and silent: a device already known answers the same way as
// one that just arrived, and the answer is deliberately empty - a device learns
// it was let in by its next request succeeding, not by a message here.
func registerDeviceKey(block hubprofile.Config) {
	identity := meshident.Derive()
	if identity.ID == "" {
		return
	}
	keys, err := meshident.LoadOrCreateKeys("")
	if err != nil {
		log.Debugln("[Profile] cannot read this device's key: %v", err)
		return
	}
	payload, err := json.Marshal(map[string]string{
		"id":        identity.ID,
		"publicKey": meshident.PublicKeyBase64(keys.Signing),
		"name":      identity.Name,
		"os":        identity.OS,
	})
	if err != nil {
		return
	}
	url := strings.TrimSuffix(block.URL, "/") + "/register"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return
	}
	request.Header.Set("content-type", "application/json")
	client := &http.Client{Transport: &http.Transport{DialContext: dialer.ControlDial}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		log.Debugln("[Profile] could not register this device: %v", err)
		return
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode/100 != 2 {
		log.Debugln("[Profile] the hub answered %d to this device's registration", response.StatusCode)
	}
}

// meshHubBlock answers which hub this device belongs to: the one its
// configuration names, or - when the configuration names none - the one its
// build was linked against.
func meshHubBlock() *hubprofile.Config {
	if raw := runningRawConfig(); raw != nil && raw.Hub != nil && raw.Hub.URL != "" {
		return raw.Hub
	}
	if C.HubURL == "" {
		return nil
	}
	identity := meshident.Derive()
	if identity.ID == "" {
		log.Warnln("[Profile] this build belongs to %s but it has no key to answer with", C.HubURL)
		return nil
	}
	return &hubprofile.Config{
		URL: C.HubURL,
		ID:  identity.ID,
		Keep: map[string]any{
			"mesh.directory-id": identity.ID,
			"mesh.device-name":  identity.Name,
			"mesh.device-os":    identity.OS,
		},
	}
}

func runningRawConfig() *config.RawConfig {
	buf, err := os.ReadFile(runningConfigPath())
	if err != nil {
		return nil
	}
	var raw config.RawConfig
	if err := yaml.Unmarshal(buf, &raw); err != nil {
		return nil
	}
	return &raw
}
