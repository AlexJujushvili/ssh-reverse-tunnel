package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDurationJSON(t *testing.T) {
	var c struct {
		D Duration `json:"d"`
	}

	if err := json.Unmarshal([]byte(`{"d":"1m30s"}`), &c); err != nil {
		t.Fatalf("string duration: %v", err)
	}
	if got := c.D.Std(); got != 90*time.Second {
		t.Fatalf("string duration = %v, want 1m30s", got)
	}

	if err := json.Unmarshal([]byte(`{"d":5}`), &c); err != nil {
		t.Fatalf("numeric duration: %v", err)
	}
	if got := c.D.Std(); got != 5*time.Second {
		t.Fatalf("numeric duration = %v, want 5s", got)
	}

	out, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(out) != `{"d":"5s"}` {
		t.Fatalf("marshal = %s, want {\"d\":\"5s\"}", out)
	}

	if err := json.Unmarshal([]byte(`{"d":"oops"}`), &c); err == nil {
		t.Fatal("expected invalid duration error")
	}
}

func TestParseForward(t *testing.T) {
	f, err := ParseForward("127.0.0.1:8080=127.0.0.1:80")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if f.RemoteAddr != "127.0.0.1:8080" || f.LocalAddr != "127.0.0.1:80" {
		t.Fatalf("unexpected forward: %+v", f)
	}

	for _, bad := range []string{
		"127.0.0.1:8080",
		"127.0.0.1:8080=nope",
		"=127.0.0.1:80",
		"127.0.0.1:8080=",
		":8080=127.0.0.1:80",
	} {
		if _, err := ParseForward(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestLoadFileAppliesDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	content := `{
		"server": {"addr": "127.0.0.1:22", "user": "tunnel"},
		"auth": {"private_key_file": "/tmp/key", "agent": false},
		"forwards": [{"remote_addr": "127.0.0.1:8080", "local_addr": "127.0.0.1:80"}]
	}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if got := cfg.Behavior.KeepAliveInterval.Std(); got != 30*time.Second {
		t.Fatalf("default keepalive interval = %v, want 30s", got)
	}
	if !cfg.Behavior.Reconnect {
		t.Fatal("reconnect should default to true")
	}
	if cfg.Log.Level != "info" || cfg.Log.Format != "text" {
		t.Fatalf("unexpected log defaults: %+v", cfg.Log)
	}
}

func TestEnvOverrides(t *testing.T) {
	t.Setenv("RSSH_SERVER", "example.com:2222")
	t.Setenv("RSSH_USER", "tunnel")
	t.Setenv("RSSH_IDENTITY", "/tmp/id")
	t.Setenv("RSSH_LOG_LEVEL", "debug")
	t.Setenv("RSSH_AGENT", "false")

	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Addr != "example.com:2222" {
		t.Fatalf("server = %q", cfg.Server.Addr)
	}
	if cfg.Server.User != "tunnel" {
		t.Fatalf("user = %q", cfg.Server.User)
	}
	if cfg.Auth.PrivateKeyFile != "/tmp/id" {
		t.Fatalf("identity = %q", cfg.Auth.PrivateKeyFile)
	}
	if cfg.Log.Level != "debug" {
		t.Fatalf("log level = %q", cfg.Log.Level)
	}
	if cfg.Auth.Agent {
		t.Fatal("agent should be false")
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr bool
	}{
		{"default is incomplete", func(*Config) {}, true},
		{"missing forwards", func(c *Config) {
			c.Server.Addr = "127.0.0.1:22"
			c.Server.User = "u"
			c.Auth.PrivateKeyFile = "/tmp/key"
		}, true},
		{"missing auth", func(c *Config) {
			c.Server.Addr = "127.0.0.1:22"
			c.Server.User = "u"
			c.Auth.Agent = false
			c.Forwards = []Forward{{RemoteAddr: "127.0.0.1:8080", LocalAddr: "127.0.0.1:80"}}
		}, true},
		{"bad log level", func(c *Config) {
			c.Server.Addr = "127.0.0.1:22"
			c.Server.User = "u"
			c.Auth.PrivateKeyFile = "/tmp/key"
			c.Forwards = []Forward{{RemoteAddr: "127.0.0.1:8080", LocalAddr: "127.0.0.1:80"}}
			c.Log.Level = "verbose"
		}, true},
		{"valid", func(c *Config) {
			c.Server.Addr = "127.0.0.1:22"
			c.Server.User = "u"
			c.Auth.PrivateKeyFile = "/tmp/key"
			c.Forwards = []Forward{{RemoteAddr: "127.0.0.1:8080", LocalAddr: "127.0.0.1:80"}}
		}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			tc.mutate(cfg)
			err := cfg.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("expected an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
