package server

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"rssh/internal/config"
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

// The agents file mirrors live agents: created at startup, a line with
// device name / source IP / exposed port appears per agent, and the line
// disappears when the agent disconnects.
func TestAgentRegistryFile(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe listen: %v", err)
	}
	serverAddr := probe.Addr().String()
	_ = probe.Close()

	agentsFile := filepath.Join(t.TempDir(), "active_agents.txt")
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
		AgentsFile:     agentsFile,
	}, discardLogger())
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.ListenAndServe(ctx) }()

	readFile := func() string {
		data, err := os.ReadFile(agentsFile)
		if err != nil {
			return ""
		}
		return string(data)
	}
	waitFor := func(what string, cond func(string) bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if cond(readFile()) {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s; file:\n%s", what, readFile())
	}

	// Created at startup, header only.
	waitFor("agents file to be created", func(s string) bool {
		return strings.Contains(s, "# active agents")
	})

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
		t.Fatalf("dial: %v", err)
		return nil
	}
	sendInfo := func(c *ssh.Client, name string) {
		t.Helper()
		ok, _, err := c.SendRequest(config.AgentInfoRequest, true, ssh.Marshal(&config.AgentInfo{Name: name}))
		if err != nil || !ok {
			t.Fatalf("send agent info %q: ok=%v err=%v", name, ok, err)
		}
	}

	agent1 := dial()
	ln1, err := agent1.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("agent1 listen: %v", err)
	}
	sendInfo(agent1, "test-pc")
	waitFor("test-pc line with source IP", func(s string) bool {
		return strings.Contains(s, "test-pc") && strings.Contains(s, "\t127.0.0.1\t")
	})
	assigned := ln1.Addr().String()
	waitFor("assigned port in file", func(s string) bool {
		return strings.Contains(s, assigned)
	})
	assignedPort := assigned[strings.LastIndex(assigned, ":")+1:]
	waitFor("ssh command hint under the agent line", func(s string) bool {
		return strings.Contains(s, "#   ssh -p "+assignedPort+" root@"+connectCommandHost)
	})

	agent2 := dial()
	sendInfo(agent2, "laptop-2")
	ln2, err := agent2.Listen("tcp", "127.0.0.1:55009")
	if err != nil {
		t.Fatalf("agent2 listen: %v", err)
	}
	waitFor("laptop-2 line with fixed port", func(s string) bool {
		return strings.Contains(s, "laptop-2") && strings.Contains(s, "127.0.0.1:55009")
	})

	// Disconnecting an agent removes exactly its line.
	_ = ln2.Close()
	_ = agent2.Close()
	waitFor("laptop-2 line removed", func(s string) bool {
		return !strings.Contains(s, "laptop-2") && strings.Contains(s, "test-pc")
	})

	_ = ln1.Close()
	_ = agent1.Close()
	waitFor("all lines removed", func(s string) bool {
		return !strings.Contains(s, "test-pc") && strings.Contains(s, "# active agents")
	})
}

// blockingConn freezes a client connection in place: reads block (the
// SSH stack stops processing packets, so keepalives go unanswered) while
// the TCP socket itself stays open — a silently dead network path, with
// no FIN/RST for the server to notice.
type blockingConn struct {
	net.Conn
	blocked atomic.Bool
	unblock chan struct{}
	once    atomic.Bool
}

func (c *blockingConn) Read(p []byte) (int, error) {
	if c.blocked.Load() {
		<-c.unblock
	}
	return c.Conn.Read(p)
}

func (c *blockingConn) freeze() { c.blocked.Store(true) }

func (c *blockingConn) release() {
	if c.once.CompareAndSwap(false, true) {
		c.blocked.Store(false)
		close(c.unblock)
	}
}

// If the connection between agent and server silently dies (no FIN/RST),
// the server's keepalive pings go unanswered and the server must drop
// the agent and remove its line from the agents file.
func TestServerDetectsUnresponsiveAgent(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe listen: %v", err)
	}
	serverAddr := probe.Addr().String()
	_ = probe.Close()

	agentsFile := filepath.Join(t.TempDir(), "active_agents.txt")
	srv, err := New(Config{
		ListenAddr:           serverAddr,
		HostKeyFile:          filepath.Join(t.TempDir(), "host_key"),
		TunnelUser:           "tunnel",
		TunnelPassword:       "testpass123",
		AllowAnyBind:         true,
		ExposePortMin:        55000,
		ExposePortMax:        55010,
		AgentsFile:           agentsFile,
		KeepAliveInterval:    100 * time.Millisecond,
		KeepAliveTimeout:     150 * time.Millisecond,
		KeepAliveMaxFailures: 2,
	}, discardLogger())
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.ListenAndServe(ctx) }()

	readFile := func() string {
		data, err := os.ReadFile(agentsFile)
		if err != nil {
			return ""
		}
		return string(data)
	}
	waitFor := func(what string, cond func(string) bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if cond(readFile()) {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s; file:\n%s", what, readFile())
	}

	// Connect through a freezable conn, register as an agent.
	rawConn, err := net.DialTimeout("tcp", serverAddr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial raw: %v", err)
	}
	wrapped := &blockingConn{Conn: rawConn, unblock: make(chan struct{})}
	sshConn, chans, reqs, err := ssh.NewClientConn(wrapped, serverAddr, &ssh.ClientConfig{
		User:            "tunnel",
		Auth:            []ssh.AuthMethod{ssh.Password("testpass123")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("client conn: %v", err)
	}
	agent := ssh.NewClient(sshConn, chans, reqs)
	// Release the frozen conn before closing anything: closing the
	// listener on a frozen conn waits forever for a cancel reply.
	defer func() {
		wrapped.release()
		_ = agent.Close()
	}()

	ln, err := agent.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("agent listen: %v", err)
	}
	ok, _, err := agent.SendRequest(config.AgentInfoRequest, true, ssh.Marshal(&config.AgentInfo{Name: "ghost-pc"}))
	if err != nil || !ok {
		t.Fatalf("send agent info: ok=%v err=%v", ok, err)
	}
	waitFor("ghost-pc line present", func(s string) bool {
		return strings.Contains(s, "ghost-pc")
	})

	// A responsive agent survives many keepalive cycles unfrozen.
	time.Sleep(500 * time.Millisecond)
	if s := readFile(); !strings.Contains(s, "ghost-pc") {
		t.Fatalf("responsive agent was dropped; file:\n%s", s)
	}

	// Freeze the connection: silent death, no FIN, no replies.
	wrapped.freeze()
	waitFor("ghost-pc line removed after keepalive timeouts", func(s string) bool {
		return !strings.Contains(s, "ghost-pc")
	})

	// Unfreeze before closing the listener, or its cancel-tcpip-forward
	// request waits forever for a reply on the frozen conn.
	wrapped.release()
	_ = ln.Close()
}
