package hostclient

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

var ErrSymlinkRefused = daemon.ErrSymlinkRefused

// HostProfile stores pairing credentials for one host (never sent to WebView).
type HostProfile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	RelayURL    string `json:"relayUrl,omitempty"`
	LANURL      string `json:"lanUrl,omitempty"`
	LocalURL    string `json:"localUrl,omitempty"`
	ConnectCode string `json:"connectCode"`
	IsLocal     bool   `json:"isLocal,omitempty"`
}

// PublicHostProfile is the redacted host projection safe to expose to the WebView UI.
type PublicHostProfile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RelayURL string `json:"relayUrl,omitempty"`
	LANURL   string `json:"lanUrl,omitempty"`
	LocalURL string `json:"localUrl,omitempty"`
	IsLocal  bool   `json:"isLocal,omitempty"`
}

// Public strips ConnectCode from a HostProfile.
func (p HostProfile) Public() PublicHostProfile {
	return PublicHostProfile{
		ID:       p.ID,
		Name:     p.Name,
		RelayURL: p.RelayURL,
		LANURL:   p.LANURL,
		LocalURL: p.LocalURL,
		IsLocal:  p.IsLocal,
	}
}

// DefaultProfilesPath returns $XDG_CONFIG_HOME/tea-hc/hosts.json or ~/.config/tea-hc/hosts.json.
func DefaultProfilesPath() string {
	if cfg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); cfg != "" {
		return filepath.Join(cfg, "tea-hc", "hosts.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "tea-hc", "hosts.json")
}

// ProfileStore persists HostProfiles atomically with mode 0600 and symlink refusal.
type ProfileStore struct {
	path string
}

func NewProfileStore(path string) *ProfileStore {
	if path == "" {
		path = DefaultProfilesPath()
	}
	return &ProfileStore{path: path}
}

func (s *ProfileStore) Load() ([]HostProfile, error) {
	data, err := daemon.ReadFileNoSymlink(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []HostProfile{}, nil
		}
		return nil, err
	}
	var out []HostProfile
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ProfileStore) Save(profiles []HostProfile) error {
	data, err := json.MarshalIndent(profiles, "", "  ")
	if err != nil {
		return err
	}
	return daemon.AtomicWriteFileNoSymlink(s.path, append(data, '\n'), 0o600)
}

// ProfileFromPairingURI parses a tea-hc://connect?... URI into a HostProfile.
func ProfileFromPairingURI(name, rawURI string) (HostProfile, error) {
	parsed, err := e2e.ParsePairingURI(rawURI)
	if err != nil {
		return HostProfile{}, err
	}
	encoded, err := e2e.EncodeConnectCode(parsed.ConnectCode)
	if err != nil {
		return HostProfile{}, err
	}
	var idBytes [6]byte
	_, _ = rand.Read(idBytes[:])
	label := strings.TrimSpace(name)
	if label == "" {
		label = "Remote Host"
	}
	return HostProfile{
		ID:          "remote-" + hex.EncodeToString(idBytes[:]),
		Name:        label,
		RelayURL:    parsed.RelayURL,
		LANURL:      parsed.LANURL,
		ConnectCode: encoded,
	}, nil
}
