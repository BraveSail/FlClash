package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	meshident "github.com/metacubex/mihomo/component/mesh"
	"github.com/metacubex/mihomo/component/meshclaims"
	"github.com/metacubex/mihomo/config"
	"github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/hub/executor"

	"go.yaml.in/yaml/v3"
)

var hubStoreMu sync.Mutex

type hubSnapshot struct {
	Profile   []byte `json:"profile"`
	Directory []byte `json:"directory"`
}

func settleHubProfile(id int64, accepted bool) error {
	if id <= 0 {
		return nil
	}
	hubStoreMu.Lock()
	defer hubStoreMu.Unlock()
	return settleHubLocked(constant.Path.HomeDir(), id, accepted)
}

func settleHubLocked(home string, id int64, accepted bool) error {
	path, cache := hubProfilePaths(home, id)
	marker := cache + ".pending"
	previous, err := readOptionalFile(marker)
	if err != nil || previous == nil {
		return err
	}
	if !accepted {
		var snap hubSnapshot
		if err := json.Unmarshal(previous, &snap); err != nil {
			return err
		}
		if err := replaceHubFile(cache, snap.Directory, 0600); err != nil {
			return err
		}
		if err := replaceHubFile(path, snap.Profile, 0644); err != nil {
			return err
		}
	}
	return os.Remove(marker)
}

type hubDirectory struct {
	Revision    int64             `json:"revision,omitempty"`
	ETag        string            `json:"etag,omitempty"`
	Source      string            `json:"source,omitempty"`
	ProfileHash [sha256.Size]byte `json:"profileHash"`
	Directory   *config.RawMesh   `json:"directory"`
}

func hubProfilePaths(home string, id int64) (string, string) {
	_, dir := providerPaths(home, id)
	return filepath.Join(home, "profiles", strconv.FormatInt(id, 10)+".yaml"), filepath.Join(dir, "hub.json")
}

func handleStoreHubProfile(params StoreHubParams) (bool, error) {
	if !isInit.Load() {
		return false, errNotInitialized
	}
	if params.ProfileID <= 0 {
		return false, errors.New("invalid profile id")
	}
	var body []byte
	if params.Path != "" {
		var err error
		body, err = os.ReadFile(params.Path)
		if err != nil {
			return false, err
		}
	}
	configMu.Lock()
	defer configMu.Unlock()
	if params.Source == "revoked" && params.Path == "" {
		hubStoreMu.Lock()
		defer hubStoreMu.Unlock()
		_, cache := hubProfilePaths(constant.Path.HomeDir(), params.ProfileID)
		old, err := readOptionalFile(cache)
		if err != nil || old == nil {
			return false, err
		}
		var state hubDirectory
		if err = json.Unmarshal(old, &state); err != nil {
			return false, err
		}
		if params.Revision > 0 && state.Revision > params.Revision {
			return false, nil
		}
		if appliedHubProfileID.Load() == params.ProfileID {
			meshclaims.Withdraw(meshclaims.Current())
		}
		if state.Directory == nil {
			return false, nil
		}
		state.Directory.ValidUntil = 1
		state.ETag = ""
		next, err := json.Marshal(state)
		if err != nil {
			return false, err
		}
		return false, replaceHubFile(cache, next, 0600)
	}
	if params.Check {
		block, err := loadHubDirectory(params.ProfileID)
		if err != nil {
			return false, err
		}
		return block != nil && block.ValidUntil != 1, nil
	}
	return storeHubVersion(constant.Path.HomeDir(), params.ProfileID, body, params)
}

func readOptionalFile(path string) ([]byte, error) {
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return body, err
}

// A nil body migrates the installed copy. Only a new Hub response can revoke a roster.
func storeHubProfile(home string, id int64, body []byte) (bool, error) {
	return storeHubVersion(home, id, body, StoreHubParams{})
}

func storeHubVersion(home string, id int64, body []byte, params StoreHubParams) (bool, error) {
	hubStoreMu.Lock()
	defer hubStoreMu.Unlock()
	path, cache := hubProfilePaths(home, id)
	if body == nil {
		if err := settleHubLocked(home, id, false); err != nil {
			return false, err
		}
	}
	previous, err := readOptionalFile(path)
	if err != nil {
		return false, err
	}
	migrate := body == nil
	if migrate {
		body = previous
		if len(body) == 0 {
			return false, nil
		}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return false, err
	}
	root, err := documentMapping(&doc)
	if err != nil {
		return false, err
	}
	var source struct {
		Mesh *config.RawMesh `yaml:"mesh"`
	}
	if err := root.Decode(&source); err != nil {
		return false, err
	}
	var state []byte
	if node := mappingValue(root, "mesh"); node != nil {
		removeMesh(root)
		body, err = yaml.Marshal(root)
		if err != nil {
			return false, err
		}
		if source.Mesh != nil {
			state, err = json.Marshal(hubDirectory{Revision: params.Revision, ETag: params.ETag, Source: params.Source, ProfileHash: sha256.Sum256(body), Directory: source.Mesh})
			if err != nil {
				return false, err
			}
		}
	} else if migrate {
		return false, nil
	}
	visible, err := unmarshalRawConfig(body)
	if err != nil {
		return false, err
	}
	if visible.Mesh != nil {
		return false, errors.New("could not separate the profile directory")
	}
	oldState, err := readOptionalFile(cache)
	if err != nil {
		return false, err
	}
	var prior hubDirectory
	if !migrate && (params.Revision > 0 || params.Source == "poll" || params.Source == "watch") && json.Unmarshal(oldState, &prior) == nil && prior.ProfileHash == sha256.Sum256(previous) {
		if params.Revision < prior.Revision {
			return false, errors.New("stale hub revision")
		}
		if params.Revision > 0 && params.Revision == prior.Revision && prior.ETag != "" && params.ETag != "" && (params.ETag != prior.ETag || !bytes.Equal(body, previous)) {
			return false, errors.New("conflicting hub revision")
		}
		if params.Revision == prior.Revision && params.ETag != "" && prior.ETag == params.ETag && bytes.Equal(body, previous) {
			return false, nil
		}
	}
	newProfile, newState := !bytes.Equal(body, previous), !bytes.Equal(state, oldState)
	if !newProfile && !newState {
		return false, nil
	}
	if !migrate {
		visible.Mesh = source.Mesh
		if params.Revision > 0 && !newProfile && newState && source.Mesh != nil && currentConfig != nil && appliedHubProfileID.Load() == id {
			if _, e := os.Stat(cache + ".pending"); os.IsNotExist(e) {
				next, e := config.PrepareMesh(source.Mesh, currentConfig.MeshSession.ReservedPorts())
				if e != nil {
					return false, e
				}
				if e = executor.ApplyMesh(next, func() error { return replaceHubFile(cache, state, 0600) }); e != nil {
					return false, e
				}
				currentConfig.MeshSession = next
				if reg := meshident.Running(); reg != nil {
					reg.NoteChannelRoute(params.Source)
					reg.NoteApply(params.ETag)
				}
				scheduleReclaimOwnership()
				return false, nil
			}
		}
		if candidate, err := config.ParseRawConfig(visible); err != nil {
			return false, fmt.Errorf("invalid hub candidate: %w", err)
		} else {
			candidate.MeshSession.Close()
		}
		if len(previous) > 0 && appliedHubProfileID.Load() == id {
			if _, err := os.Stat(cache + ".pending"); errors.Is(err, os.ErrNotExist) {
				snap, err := json.Marshal(hubSnapshot{previous, oldState})
				if err != nil {
					return false, err
				}
				if err := replaceHubFile(cache+".pending", snap, 0600); err != nil {
					return false, err
				}
			} else if err != nil {
				return false, err
			}
		}
	}
	if newState {
		if err := replaceHubFile(cache, state, 0o600); err != nil {
			return false, err
		}
	}
	if newProfile {
		if err := replaceHubFile(path, body, 0o644); err != nil {
			if newState {
				err = errors.Join(err, replaceHubFile(cache, oldState, 0o600))
			}
			return false, err
		}
	}
	scheduleReclaimOwnership()
	return true, nil
}

func replaceHubFile(path string, data []byte, mode os.FileMode) error {
	if data == nil {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".hub-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err = errors.Join(err, file.Sync(), file.Chmod(mode), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func loadHubDirectory(id int64) (*config.RawMesh, error) {
	if id <= 0 {
		return nil, nil
	}
	hubStoreMu.Lock()
	defer hubStoreMu.Unlock()
	path, cache := hubProfilePaths(constant.Path.HomeDir(), id)
	data, err := readOptionalFile(cache)
	if err != nil || data == nil {
		return nil, err
	}
	var state hubDirectory
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("invalid hub directory: %w", err)
	}
	body, err := readOptionalFile(path)
	if err != nil || body == nil {
		return nil, err
	}
	if state.ProfileHash != sha256.Sum256(body) {
		return nil, nil
	}
	return state.Directory, nil
}
