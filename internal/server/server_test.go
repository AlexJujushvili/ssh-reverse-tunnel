package server

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestValidateExposeRange(t *testing.T) {
	tests := []struct {
		name string
		min  uint32
		max  uint32
		ok   bool
	}{
		{"unset means unrestricted", 0, 0, true},
		{"normal range", 55000, 65000, true},
		{"single port", 55000, 55000, true},
		{"only min", 55000, 0, false},
		{"only max", 0, 65000, false},
		{"min greater than max", 65000, 55000, false},
		{"max beyond 65535", 55000, 70000, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{ExposePortMin: tt.min, ExposePortMax: tt.max}
			err := cfg.validateExposeRange()
			if tt.ok && err != nil {
				t.Fatalf("validateExposeRange(%d,%d) = %v, want nil", tt.min, tt.max, err)
			}
			if !tt.ok && err == nil {
				t.Fatalf("validateExposeRange(%d,%d) = nil, want error", tt.min, tt.max)
			}
		})
	}
}

func TestPortAllowedRange(t *testing.T) {
	s := &Server{cfg: Config{ExposePortMin: 55000, ExposePortMax: 65000}}
	for port, want := range map[uint32]bool{
		0:     true, // dynamic assignment request
		55000: true,
		60000: true,
		65000: true,
		2223:  false,
		54999: false,
		65001: false,
	} {
		if got := s.portAllowed(port); got != want {
			t.Errorf("portAllowed(%d) = %v, want %v", port, got, want)
		}
	}

	unrestricted := &Server{}
	if !unrestricted.portAllowed(2223) {
		t.Error("portAllowed(2223) with no range configured = false, want true")
	}
}

func TestListenForwardDynamicAllocatesInRange(t *testing.T) {
	s := &Server{cfg: Config{AllowAnyBind: true, ExposePortMin: 55000, ExposePortMax: 65000}, log: discardLogger()}

	ln1, err := s.listenForward("127.0.0.1", 0)
	if err != nil {
		t.Fatalf("listenForward dynamic: %v", err)
	}
	defer ln1.Close()
	p1 := ln1.Addr().(*net.TCPAddr).Port
	if p1 < 55000 || p1 > 65000 {
		t.Fatalf("dynamic port = %d, want within 55000-65000", p1)
	}

	// A second allocation must not collide with the first, and a fixed
	// port outside the range must be refused.
	ln2, err := s.listenForward("127.0.0.1", 0)
	if err != nil {
		t.Fatalf("second listenForward dynamic: %v", err)
	}
	defer ln2.Close()
	if p2 := ln2.Addr().(*net.TCPAddr).Port; p2 == p1 {
		t.Fatalf("two dynamic allocations both got port %d", p1)
	}

	if ln, err := s.listenForward("127.0.0.1", 2223); err == nil {
		ln.Close()
		t.Fatal("listenForward(2223) succeeded, want error (outside range)")
	}

	if ln, err := s.listenForward("127.0.0.1", uint32(p1)); err == nil {
		ln.Close()
		t.Fatal("listenForward on an occupied port succeeded, want error")
	}
}

// Several agents connected to one server at once, each exposing its own
// port: dynamic requests are assigned distinct ports inside the range,
// fixed in-range ports work, and out-of-range ports are refused.
func TestMultipleAgentsDistinctPorts(t *testing.T) {
	// Find a free port for the server's own SSH listener.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe listen: %v", err)
	}
	serverAddr := probe.Addr().String()
	_ = probe.Close()

	const (
		user = "tunnel"
		pass = "testpass123"
	)
	srv, err := New(Config{
		ListenAddr:     serverAddr,
		HostKeyFile:    filepath.Join(t.TempDir(), "host_key"),
		TunnelUser:     user,
		TunnelPassword: pass,
		AllowAnyBind:   true,
		ExposePortMin:  55000,
		ExposePortMax:  55010,
	}, discardLogger())
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.ListenAndServe(ctx) }()

	dial := func() *ssh.Client {
		t.Helper()
		var client *ssh.Client
		var err error
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			client, err = ssh.Dial("tcp", serverAddr, &ssh.ClientConfig{
				User:            user,
				Auth:            []ssh.AuthMethod{ssh.Password(pass)},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(),
				Timeout:         2 * time.Second,
			})
			if err == nil {
				return client
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("dial agent connection: %v", err)
		return nil
	}

	agent1 := dial()
	defer agent1.Close()
	agent2 := dial()
	defer agent2.Close()

	portOf := func(ln net.Listener) uint32 {
		t.Helper()
		tcp, ok := ln.Addr().(*net.TCPAddr)
		if !ok {
			t.Fatalf("listener addr %v is not TCP", ln.Addr())
		}
		return uint32(tcp.Port)
	}

	// Both agents ask for a dynamic port; the server assigns distinct
	// ports inside the range.
	ln1, err := agent1.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("agent1 dynamic listen: %v", err)
	}
	defer ln1.Close()
	ln2, err := agent2.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("agent2 dynamic listen: %v", err)
	}
	defer ln2.Close()

	p1, p2 := portOf(ln1), portOf(ln2)
	for _, p := range []uint32{p1, p2} {
		if p < 55000 || p > 55010 {
			t.Fatalf("assigned port %d outside test range 55000-55010", p)
		}
	}
	if p1 == p2 {
		t.Fatalf("both agents assigned the same port %d", p1)
	}

	// A fixed port inside the range works for a third agent...
	ln3, err := agent2.Listen("tcp", "127.0.0.1:55009")
	if err != nil {
		t.Fatalf("fixed in-range listen: %v", err)
	}
	defer ln3.Close()

	// ...but a port outside the range is refused by the server.
	if ln, err := agent1.Listen("tcp", "127.0.0.1:2223"); err == nil {
		ln.Close()
		t.Fatal("out-of-range listen (2223) succeeded, want refusal")
	}
	// And the same fixed port cannot be taken twice.
	if ln, err := agent1.Listen("tcp", "127.0.0.1:55009"); err == nil {
		ln.Close()
		t.Fatal("second listen on occupied port 55009 succeeded, want refusal")
	}
}
