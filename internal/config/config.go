// Package config loads, merges and validates the rssh configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Duration is a time.Duration that can be decoded from JSON either as a
// human readable string (for example "30s") or as a number of seconds.
type Duration time.Duration

// Std returns the value as a standard time.Duration.
func (d Duration) Std() time.Duration { return time.Duration(d) }

// String returns the value in Go duration syntax.
func (d Duration) String() string { return time.Duration(d).String() }

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		v, err := time.ParseDuration(str)
		if err != nil {
			return fmt.Errorf("invalid duration %q: %w", str, err)
		}
		*d = Duration(v)
		return nil
	}
	var secs float64
	if err := json.Unmarshal(b, &secs); err != nil {
		return fmt.Errorf("duration must be a string like \"30s\" or a number of seconds: %w", err)
	}
	*d = Duration(time.Duration(secs * float64(time.Second)))
	return nil
}

// MarshalJSON implements json.Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// Server describes the public SSH server (the cloud host) to connect to.
type Server struct {
	// Addr is the SSH server address in host:port form.
	Addr string `json:"addr"`
	// User is the SSH account used for the tunnel.
	User string `json:"user"`
	// KnownHostsFile enables strict host key verification against a known_hosts file.
	KnownHostsFile string `json:"known_hosts_file,omitempty"`
	// HostKeyFingerprint pins a single SHA256 host key fingerprint.
	HostKeyFingerprint string `json:"host_key_fingerprint,omitempty"`
	// InsecureIgnoreHostKey disables host key verification. Do not use in production.
	InsecureIgnoreHostKey bool `json:"insecure_ignore_host_key,omitempty"`
}

// Auth describes how the client authenticates to the SSH server.
type Auth struct {
	PrivateKeyFile           string `json:"private_key_file,omitempty"`
	PrivateKeyPEM            string `json:"private_key_pem,omitempty"`
	PrivateKeyPassphrase     string `json:"private_key_passphrase,omitempty"`
	PrivateKeyPassphraseFile string `json:"private_key_passphrase_file,omitempty"`
	Agent                    bool   `json:"agent"`
	Password                 string `json:"password,omitempty"`
}

// AgentInfoRequest is the global SSH request type an agent uses to tell
// the cloud server its device (computer) name, so the server can list it
// in its active-agents file.
const AgentInfoRequest = "agent-info@rssh"

// AgentInfo is the payload of an AgentInfoRequest.
type AgentInfo struct {
	Name string
}

// Forward is a single remote-to-local port mapping.
type Forward struct {
	// RemoteAddr is the address bound on the SSH server, for example "127.0.0.1:8080".
	RemoteAddr string `json:"remote_addr"`
	// LocalAddr is the target on this (NAT-ed) machine, for example "127.0.0.1:80".
	LocalAddr string `json:"local_addr"`
}

// Behavior controls connection handling and resilience.
type Behavior struct {
	Reconnect         bool     `json:"reconnect"`
	ReconnectMinDelay Duration `json:"reconnect_min_delay"`
	ReconnectMaxDelay Duration `json:"reconnect_max_delay"`
	ConnectTimeout    Duration `json:"connect_timeout"`
	KeepAliveInterval Duration `json:"keepalive_interval"`
	KeepAliveTimeout  Duration `json:"keepalive_timeout"`
	DialTimeout       Duration `json:"dial_timeout"`
}

// Log controls logging.
type Log struct {
	Level  string `json:"level"`
	Format string `json:"format"`
}

// Config is the root configuration.
type Config struct {
	Server   Server    `json:"server"`
	Auth     Auth      `json:"auth"`
	Forwards []Forward `json:"forwards"`
	Behavior Behavior  `json:"behavior"`
	Log      Log       `json:"log"`
	// DeviceName is the name reported to the server. If empty, os.Hostname() is used.
	DeviceName string `json:"device_name,omitempty"`
}

// Default returns a configuration populated with safe defaults.
func Default() *Config {
	return &Config{
		Auth: Auth{Agent: true},
		Behavior: Behavior{
			Reconnect:         true,
			ReconnectMinDelay: Duration(time.Second),
			ReconnectMaxDelay: Duration(30 * time.Second),
			ConnectTimeout:    Duration(10 * time.Second),
			KeepAliveInterval: Duration(30 * time.Second),
			KeepAliveTimeout:  Duration(10 * time.Second),
			DialTimeout:       Duration(10 * time.Second),
		},
		Log: Log{Level: "info", Format: "text"},
	}
}

// Load reads the optional JSON file into a default configuration and applies
// environment variable overrides.
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		if err := json.Unmarshal(data, c); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}
	applyEnv(c)
	return c, nil
}

func applyEnv(c *Config) {
	if v := os.Getenv("RSSH_SERVER"); v != "" {
		c.Server.Addr = v
	}
	if v := os.Getenv("RSSH_USER"); v != "" {
		c.Server.User = v
	}
	if v := os.Getenv("RSSH_IDENTITY"); v != "" {
		c.Auth.PrivateKeyFile = v
	}
	if v := os.Getenv("RSSH_KNOWN_HOSTS"); v != "" {
		c.Server.KnownHostsFile = v
	}
	if v := os.Getenv("RSSH_LOG_LEVEL"); v != "" {
		c.Log.Level = v
	}
	if v := os.Getenv("RSSH_LOG_FORMAT"); v != "" {
		c.Log.Format = v
	}
	if v := os.Getenv("RSSH_INSECURE_IGNORE_HOST_KEY"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Server.InsecureIgnoreHostKey = b
		}
	}
	if v := os.Getenv("RSSH_AGENT"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Auth.Agent = b
		}
	}
}

// ParseForward parses a "REMOTE=LOCAL" forward specification.
func ParseForward(s string) (Forward, error) {
	parts := strings.SplitN(s, "=", 2)
	if len(parts) != 2 {
		return Forward{}, fmt.Errorf("forward %q must be REMOTE=LOCAL (e.g. 127.0.0.1:8080=127.0.0.1:80)", s)
	}
	f := Forward{
		RemoteAddr: strings.TrimSpace(parts[0]),
		LocalAddr:  strings.TrimSpace(parts[1]),
	}
	if err := validateHostPort(f.RemoteAddr); err != nil {
		return Forward{}, fmt.Errorf("forward %q remote address: %w", s, err)
	}
	if err := validateHostPort(f.LocalAddr); err != nil {
		return Forward{}, fmt.Errorf("forward %q local address: %w", s, err)
	}
	return f, nil
}

// Validate checks the configuration for consistency and reports the first problem.
func (c *Config) Validate() error {
	if c.Server.Addr == "" {
		return errors.New("server.addr is required (host:port)")
	}
	if err := validateHostPort(c.Server.Addr); err != nil {
		return fmt.Errorf("server.addr %q: %w", c.Server.Addr, err)
	}
	if c.Server.User == "" {
		return errors.New("server.user is required")
	}
	if len(c.Forwards) == 0 {
		return errors.New("at least one forward is required")
	}
	for i, f := range c.Forwards {
		if err := validateHostPort(f.RemoteAddr); err != nil {
			return fmt.Errorf("forwards[%d].remote_addr: %w", i, err)
		}
		if err := validateHostPort(f.LocalAddr); err != nil {
			return fmt.Errorf("forwards[%d].local_addr: %w", i, err)
		}
	}
	if !c.Auth.Agent && c.Auth.PrivateKeyFile == "" && c.Auth.PrivateKeyPEM == "" && c.Auth.Password == "" {
		return errors.New("no authentication method configured: set auth.password, auth.private_key_file, auth.private_key_pem or enable auth.agent")
	}

	positive := map[string]Duration{
		"behavior.reconnect_min_delay": c.Behavior.ReconnectMinDelay,
		"behavior.reconnect_max_delay": c.Behavior.ReconnectMaxDelay,
		"behavior.connect_timeout":     c.Behavior.ConnectTimeout,
		"behavior.keepalive_interval":  c.Behavior.KeepAliveInterval,
		"behavior.keepalive_timeout":   c.Behavior.KeepAliveTimeout,
		"behavior.dial_timeout":        c.Behavior.DialTimeout,
	}
	for name, d := range positive {
		if d.Std() <= 0 {
			return fmt.Errorf("%s must be greater than zero", name)
		}
	}
	if c.Behavior.ReconnectMaxDelay.Std() < c.Behavior.ReconnectMinDelay.Std() {
		return errors.New("behavior.reconnect_max_delay must be >= behavior.reconnect_min_delay")
	}

	switch strings.ToLower(c.Log.Level) {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log.level %q must be one of debug, info, warn, error", c.Log.Level)
	}
	switch strings.ToLower(c.Log.Format) {
	case "text", "json":
	default:
		return fmt.Errorf("log.format %q must be text or json", c.Log.Format)
	}
	return nil
}

func validateHostPort(addr string) error {
	if addr == "" {
		return errors.New("address is empty")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("must be host:port: %w", err)
	}
	if host == "" {
		return errors.New("host part is empty; use an explicit address such as 127.0.0.1 or 0.0.0.0")
	}
	if port == "" {
		return errors.New("port is empty")
	}
	if _, err := strconv.Atoi(port); err != nil {
		return fmt.Errorf("port %q is not numeric", port)
	}
	return nil
}
