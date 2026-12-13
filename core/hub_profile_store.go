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

	"github.com/metacubex/mihomo/config"
	"github.com/metacubex/mihomo/constant"
	"go.yaml.in/yaml/v3"
)

var hubStoreMu sync.Mutex

type hubDirectory struct {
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
	return storeHubProfile(constant.Path.HomeDir(), params.ProfileID, body)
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
	hubStoreMu.Lock()
	defer hubStoreMu.Unlock()
	path, cache := hubProfilePaths(home, id)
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
			state, err = json.Marshal(hubDirectory{ProfileHash: sha256.Sum256(body), Directory: source.Mesh})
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
	newProfile, newState := !bytes.Equal(body, previous), !bytes.Equal(state, oldState)
	if !newProfile && !newState {
		return false, nil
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
		return os.Remove(path)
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
	if err = errors.Join(err, file.Chmod(mode), file.Close()); err != nil {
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
	if err != nil || body == nil || state.ProfileHash != sha256.Sum256(body) {
		return nil, err
	}
	return state.Directory, nil
}
