package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
)

const (
	configVersion = 1
	// DefaultLocalPort is the loopback MCP port.
	DefaultLocalPort = 39281
	// DefaultNetworkPort is the private-network HTTPS port.
	DefaultNetworkPort    = 39282
	maxAttachmentFolders  = 32
	maxICloudDriveFolders = 32
	maxAllowlistEntries   = 64
)

// Config is the engine's persisted, non-secret configuration.
type Config struct {
	Version            int           `json:"version"`
	LocalPort          int           `json:"local_port"`
	AttachmentFolders  []string      `json:"attachment_folders"`
	ICloudDriveFolders []string      `json:"icloud_drive_folders"`
	Network            NetworkConfig `json:"network"`
	Remote             RemoteConfig  `json:"remote"`
}

// NetworkConfig controls the optional private-network listener.
type NetworkConfig struct {
	Enabled bool `json:"enabled"`
	// Address is a specific local interface address to bind; never a wildcard.
	Address string `json:"address"`
	Port    int    `json:"port"`
	// Allowlist holds IPv4/IPv6 addresses or CIDR prefixes allowed to connect.
	Allowlist []string `json:"allowlist"`
	// TLSMode is "self_signed", "custom", or "encrypted_path". The last serves
	// plain HTTP and is only for an interface the owner has already secured
	// (for example a VPN); it is never the default.
	TLSMode  string `json:"tls_mode"`
	CertFile string `json:"cert_file,omitempty"`
	KeyFile  string `json:"key_file,omitempty"`
	// Hostnames are extra names clients use to reach the address.
	Hostnames []string `json:"hostnames"`
}

// TLS modes for the private-network listener.
const (
	TLSSelfSigned    = "self_signed"
	TLSCustom        = "custom"
	TLSEncryptedPath = "encrypted_path"
)

// RemoteConfig controls built-in public remote access.
type RemoteConfig struct {
	// Enabled is the owner's on/off switch for the current engine run.
	Enabled bool `json:"enabled"`
	// AutoStart turns remote access on when the engine launches, provided
	// this Mac has already been signed in to the remote provider. Without it,
	// remote access is always off after a launch.
	AutoStart bool `json:"auto_start"`
	// Hostname is the device name requested from the remote provider.
	Hostname string `json:"hostname"`
}

func defaultConfig() Config {
	return Config{
		Version:            configVersion,
		LocalPort:          DefaultLocalPort,
		AttachmentFolders:  []string{},
		ICloudDriveFolders: []string{},
		Network:            NetworkConfig{Port: DefaultNetworkPort, Allowlist: []string{}, TLSMode: TLSSelfSigned, Hostnames: []string{}},
		Remote:             RemoteConfig{Hostname: "footbridge"},
	}
}

// Validate checks a configuration without touching the network.
func (c Config) Validate() error {
	if c.Version != configVersion {
		return fmt.Errorf("unsupported configuration version %d", c.Version)
	}
	if c.LocalPort < 1024 || c.LocalPort > 65535 {
		return errors.New("local port must be between 1024 and 65535")
	}
	if len(c.AttachmentFolders) > maxAttachmentFolders {
		return fmt.Errorf("at most %d attachment folders are allowed", maxAttachmentFolders)
	}
	for _, folder := range c.AttachmentFolders {
		if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder || folder == "/" {
			return fmt.Errorf("attachment folder %q must be a clean absolute path other than /", folder)
		}
	}
	if len(c.ICloudDriveFolders) > maxICloudDriveFolders {
		return fmt.Errorf("at most %d iCloud Drive folders are allowed", maxICloudDriveFolders)
	}
	for _, folder := range c.ICloudDriveFolders {
		if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder || folder == "/" {
			return fmt.Errorf("iCloud Drive folder %q must be a clean absolute path other than /", folder)
		}
	}
	if err := c.Network.validate(c.LocalPort); err != nil {
		return err
	}
	if c.Remote.Hostname != "" && !validHostLabel(c.Remote.Hostname) {
		return errors.New("remote device name must use letters, digits, and hyphens (at most 63)")
	}
	return nil
}

func (n NetworkConfig) validate(localPort int) error {
	if n.Port < 1024 || n.Port > 65535 {
		return errors.New("network port must be between 1024 and 65535")
	}
	if n.Port == localPort {
		return errors.New("network port must differ from the local port")
	}
	if len(n.Allowlist) > maxAllowlistEntries {
		return fmt.Errorf("at most %d allowlist entries are allowed", maxAllowlistEntries)
	}
	for _, entry := range n.Allowlist {
		if _, err := ParseAllowEntry(entry); err != nil {
			return err
		}
	}
	switch n.TLSMode {
	case TLSSelfSigned, TLSEncryptedPath:
	case TLSCustom:
		if !filepath.IsAbs(n.CertFile) || !filepath.IsAbs(n.KeyFile) {
			return errors.New("a custom certificate needs absolute certificate and key file paths")
		}
	default:
		return errors.New("choose a supported encryption mode for private-network access")
	}
	if len(n.Hostnames) > 8 {
		return errors.New("at most 8 hostnames are allowed")
	}
	for _, host := range n.Hostnames {
		if !validHostname(host) {
			return fmt.Errorf("%q is not a valid hostname", host)
		}
	}
	if !n.Enabled {
		return nil
	}
	address, err := netip.ParseAddr(n.Address)
	if err != nil {
		return errors.New("choose a specific network address for private-network access")
	}
	if address.IsUnspecified() || address.IsMulticast() {
		return errors.New("the network address must be a specific interface address, not a wildcard")
	}
	if address.IsLoopback() {
		return errors.New("loopback is already served locally; choose a network interface address")
	}
	if len(n.Allowlist) == 0 {
		return errors.New("add at least one allowed address or network before enabling private-network access")
	}
	return nil
}

// ParseAllowEntry parses an IP address or CIDR prefix.
func ParseAllowEntry(entry string) (netip.Prefix, error) {
	entry = strings.TrimSpace(entry)
	if strings.Contains(entry, "/") {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("%q is not a valid network prefix", entry)
		}
		if prefix.Addr().Zone() != "" {
			return netip.Prefix{}, fmt.Errorf("%q must not include a zone", entry)
		}
		return prefix.Masked(), nil
	}
	address, err := netip.ParseAddr(entry)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is not a valid IP address", entry)
	}
	address = address.WithZone("")
	return netip.PrefixFrom(address, address.BitLen()), nil
}

func validHostLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, r := range label {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func validHostname(name string) bool {
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		if !validHostLabel(label) {
			return false
		}
	}
	return true
}

func loadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		config := defaultConfig()
		return config, writePrivateJSON(path, config)
	}
	if err != nil {
		return Config{}, fmt.Errorf("read configuration: %w", err)
	}
	config := defaultConfig()
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&config); err != nil {
		return Config{}, fmt.Errorf("decode configuration: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("configuration contains trailing data")
	}
	if config.AttachmentFolders == nil {
		config.AttachmentFolders = []string{}
	}
	if config.ICloudDriveFolders == nil {
		config.ICloudDriveFolders = []string{}
	}
	if config.Network.Allowlist == nil {
		config.Network.Allowlist = []string{}
	}
	if config.Network.Hostnames == nil {
		config.Network.Hostnames = []string{}
	}
	if err := config.Validate(); err != nil {
		return Config{}, fmt.Errorf("configuration is invalid: %w", err)
	}
	return config, nil
}

// writePrivateJSON atomically replaces path with an owner-only JSON file.
func writePrivateJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(append(data, '\n')); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
