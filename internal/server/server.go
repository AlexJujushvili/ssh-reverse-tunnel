package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"rssh/internal/agentssh"
	"rssh/internal/config"
)

// Config configures the reverse-tunnel relay SSH server (runs on cloud).
type Config struct {
	ListenAddr  string
	HostKeyFile string
	// Password auth for agents (remote machines). If empty, password auth disabled.
	TunnelUser     string
	TunnelPassword string
	// AllowAnyBind allows clients to request 0.0.0.0/:: binds.
	AllowAnyBind bool
	// ExposePortMin/ExposePortMax restrict the ports agents may expose on
	// this server to the inclusive range [Min, Max] — several agents can
	// run side by side, each on its own port inside the range. An agent
	// requesting port 0 is assigned the first free port in the range.
	// Both zero means no restriction (legacy behaviour).
	ExposePortMin uint32
	ExposePortMax uint32
	// AgentsFile, when set, is rewritten in real time with one line per
	// connected agent (device name, source IP, exposed ports). Empty
	// disables the file.
	AgentsFile string
	// Server-side liveness check: ping each agent every KeepAliveInterval
	// and disconnect it (removing its agents-file line) after
	// KeepAliveMaxFailures consecutive unanswered pings, so an agent
	// whose network path silently died does not linger as "active".
	// Zero values get defaults (10s / 5s / 2).
	KeepAliveInterval    time.Duration
	KeepAliveTimeout     time.Duration
	KeepAliveMaxFailures int
}

// Server accepts SSH clients and serves reverse port forwards.
type Server struct {
	cfg  Config
	log  *slog.Logger
	sshd *ssh.ServerConfig

	mu    sync.Mutex
	conns map[ssh.Conn]struct{}
	wg    sync.WaitGroup

	registry *agentRegistry
}

// New creates a server from config.
func New(cfg Config, log *slog.Logger) (*Server, error) {
	if cfg.ListenAddr == "" {
		return nil, errors.New("listen address is required")
	}
	if cfg.HostKeyFile == "" {
		return nil, errors.New("host key file is required")
	}
	if cfg.TunnelPassword == "" {
		return nil, errors.New("tunnel password is required")
	}
	if err := cfg.validateExposeRange(); err != nil {
		return nil, err
	}
	if cfg.KeepAliveInterval <= 0 {
		cfg.KeepAliveInterval = 10 * time.Second
	}
	if cfg.KeepAliveTimeout <= 0 {
		cfg.KeepAliveTimeout = 5 * time.Second
	}
	if cfg.KeepAliveMaxFailures <= 0 {
		cfg.KeepAliveMaxFailures = 2
	}

	signer, err := agentssh.LoadOrCreateSigner(cfg.HostKeyFile)
	if err != nil {
		return nil, err
	}

	sshd := &ssh.ServerConfig{ServerVersion: "SSH-2.0-rssh-server"}
	sshd.PasswordCallback = func(meta ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
		userOK := cfg.TunnelUser == "" || meta.User() == cfg.TunnelUser
		passOK := subtle.ConstantTimeCompare(pass, []byte(cfg.TunnelPassword)) == 1
		if userOK && passOK {
			log.Info("agent authenticated", "user", meta.User(), "remote", meta.RemoteAddr().String())
			return &ssh.Permissions{}, nil
		}
		log.Warn("agent auth failed", "user", meta.User(), "remote", meta.RemoteAddr().String())
		return nil, fmt.Errorf("password rejected for %q", meta.User())
	}
	sshd.AddHostKey(signer)

	return &Server{cfg: cfg, log: log, sshd: sshd, conns: make(map[ssh.Conn]struct{}), registry: newAgentRegistry(cfg.AgentsFile, log)}, nil
}

// ListenAndServe listens on cfg.ListenAddr and serves until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.cfg.ListenAddr, err)
	}
	s.log.Info("server listening", "addr", ln.Addr().String())

	go func() {
		<-ctx.Done()
		_ = ln.Close()
		s.closeAllConns()
	}()

	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.wg.Wait()
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		s.wg.Add(1)
		go s.handleConn(nc)
	}
}

func (s *Server) handleConn(nc net.Conn) {
	defer s.wg.Done()
	defer nc.Close()

	if tcp, ok := nc.(*net.TCPConn); ok {
		_ = tcp.SetKeepAlive(true)
		_ = tcp.SetKeepAlivePeriod(s.cfg.KeepAliveInterval)
	}

	conn, chans, reqs, err := ssh.NewServerConn(nc, s.sshd)
	if err != nil {
		s.log.Warn("ssh handshake failed", "remote", nc.RemoteAddr().String(), "err", err)
		return
	}
	s.mu.Lock()
	s.conns[conn] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
	}()

	s.log.Info("agent connected", "user", conn.User(), "remote", conn.RemoteAddr().String(), "client_version", string(conn.ClientVersion()))
	s.registry.register(conn)
	defer s.registry.remove(conn)
	keepAliveDone := make(chan struct{})
	defer close(keepAliveDone)
	go s.keepaliveLoop(conn, keepAliveDone)
	go s.handleGlobalRequests(conn, reqs)
	go func() {
		for newChan := range chans {
			_ = newChan.Reject(ssh.Prohibited, "this server only allows reverse port forwarding")
		}
	}()
	_ = conn.Wait()
	s.log.Info("agent disconnected", "user", conn.User(), "remote", conn.RemoteAddr().String())
}

// keepaliveLoop pings the agent periodically; a healthy client replies
// to keepalive@openssh.com automatically (even with a "false" reply —
// any reply means the peer's SSH stack is alive). After
// KeepAliveMaxFailures consecutive unanswered pings the connection is
// closed, which removes the agent from the registry file and frees its
// forwarded ports. This catches agents whose network path died without
// a TCP FIN/RST, where conn.Wait alone could block indefinitely.
func (s *Server) keepaliveLoop(conn ssh.Conn, done <-chan struct{}) {
	ticker := time.NewTicker(s.cfg.KeepAliveInterval)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		}

		result := make(chan error, 1)
		go func() {
			_, _, err := conn.SendRequest("keepalive@openssh.com", true, nil)
			result <- err
		}()
		select {
		case <-done:
			return
		case err := <-result:
			if err == nil {
				failures = 0
				continue
			}
			failures++
			s.log.Warn("agent keepalive failed", "remote", conn.RemoteAddr().String(), "err", err, "failures", failures)
		case <-time.After(s.cfg.KeepAliveTimeout):
			failures++
			s.log.Warn("agent keepalive timed out", "remote", conn.RemoteAddr().String(), "failures", failures)
		}
		if failures >= s.cfg.KeepAliveMaxFailures {
			s.log.Warn("agent unresponsive; disconnecting", "remote", conn.RemoteAddr().String(), "failures", failures)
			_ = conn.Close()
			return
		}
	}
}

func (s *Server) handleGlobalRequests(conn ssh.Conn, reqs <-chan *ssh.Request) {
	var mu sync.Mutex
	listeners := make(map[string]net.Listener)
	defer func() {
		mu.Lock()
		for _, ln := range listeners {
			_ = ln.Close()
		}
		mu.Unlock()
	}()

	for req := range reqs {
		switch req.Type {
		case config.AgentInfoRequest:
			var payload config.AgentInfo
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				replyFalse(req)
				continue
			}
			s.registry.setName(conn, payload.Name)
			s.log.Info("agent info", "user", conn.User(), "remote", conn.RemoteAddr().String(), "device", payload.Name)
			if req.WantReply {
				_ = req.Reply(true, nil)
			}

		case "tcpip-forward":
			var payload struct {
				BindAddr string
				BindPort uint32
			}
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				replyFalse(req)
				continue
			}
			if !s.bindAllowed(payload.BindAddr) || !s.portAllowed(payload.BindPort) {
				s.log.Warn("forward bind denied", "user", conn.User(), "bind", payload.BindAddr, "port", payload.BindPort,
					"allowed_range", fmt.Sprintf("%d-%d", s.cfg.ExposePortMin, s.cfg.ExposePortMax))
				replyFalse(req)
				continue
			}
			ln, err := s.listenForward(payload.BindAddr, payload.BindPort)
			if err != nil {
				s.log.Warn("forward listen failed", "bind", payload.BindAddr, "port", payload.BindPort, "err", err)
				replyFalse(req)
				continue
			}

			// Key listeners by bind address + actual port: for a dynamic
			// (port 0) request that differs from the requested one, and
			// cancel-tcpip-forward arrives with the actual port. The same
			// string goes into the agents file (ln.Addr() would print
			// "[::]:55000" for a 0.0.0.0 bind).
			actualPort := uint32(ln.Addr().(*net.TCPAddr).Port)
			listenAddr := net.JoinHostPort(payload.BindAddr, strconv.Itoa(int(actualPort)))
			mu.Lock()
			listeners[listenAddr] = ln
			mu.Unlock()
			s.registry.addPort(conn, listenAddr)

			s.log.Info("reverse forward registered", "user", conn.User(), "remote", conn.RemoteAddr().String(), "bind", payload.BindAddr, "port", actualPort)
			if req.WantReply {
				if payload.BindPort == 0 {
					_ = req.Reply(true, ssh.Marshal(struct{ Port uint32 }{Port: actualPort}))
				} else {
					_ = req.Reply(true, nil)
				}
			}

			s.wg.Add(1)
			go func(bindAddr string) {
				defer s.wg.Done()
				s.acceptForwarded(conn, ln, bindAddr)
			}(payload.BindAddr)

		case "cancel-tcpip-forward":
			var payload struct {
				BindAddr string
				BindPort uint32
			}
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				replyFalse(req)
				continue
			}
			addr := net.JoinHostPort(payload.BindAddr, strconv.Itoa(int(payload.BindPort)))
			removedAddr := ""
			mu.Lock()
			if ln, ok := listeners[addr]; ok {
				removedAddr = addr
				_ = ln.Close()
				delete(listeners, addr)
			} else {
				// Fall back to matching by port.
				for key, ln := range listeners {
					if tcp, ok := ln.Addr().(*net.TCPAddr); ok && uint32(tcp.Port) == payload.BindPort {
						removedAddr = key
						_ = ln.Close()
						delete(listeners, key)
						break
					}
				}
			}
			mu.Unlock()
			if removedAddr != "" {
				s.registry.removePort(conn, removedAddr)
			}
			s.log.Info("reverse forward cancelled", "user", conn.User(), "addr", addr)
			if req.WantReply {
				_ = req.Reply(true, nil)
			}

		default:
			if req.Type == "keepalive@openssh.com" {
				if req.WantReply {
					_ = req.Reply(true, nil)
				}
				continue
			}
			replyFalse(req)
		}
	}
}

func (c Config) validateExposeRange() error {
	if c.ExposePortMin == 0 && c.ExposePortMax == 0 {
		return nil // unrestricted
	}
	if c.ExposePortMin == 0 || c.ExposePortMax == 0 {
		return errors.New("expose port range: both min and max must be set, or neither")
	}
	if c.ExposePortMin > c.ExposePortMax {
		return fmt.Errorf("expose port range: min %d > max %d", c.ExposePortMin, c.ExposePortMax)
	}
	if c.ExposePortMax > 65535 {
		return fmt.Errorf("expose port range: max %d exceeds 65535", c.ExposePortMax)
	}
	return nil
}

func (s *Server) rangeConfigured() bool {
	return s.cfg.ExposePortMin != 0 || s.cfg.ExposePortMax != 0
}

// portAllowed reports whether an agent may expose port on this server.
// Port 0 is always allowed: it requests dynamic assignment, which
// listenForward satisfies from inside the configured range.
func (s *Server) portAllowed(port uint32) bool {
	if !s.rangeConfigured() {
		return true
	}
	if port == 0 {
		return true
	}
	return port >= s.cfg.ExposePortMin && port <= s.cfg.ExposePortMax
}

// listenForward opens the listener for a tcpip-forward request, allocating
// the first free port in the configured range when the agent asked for
// port 0. Bind address and fixed ports are checked against the config.
func (s *Server) listenForward(bindAddr string, bindPort uint32) (net.Listener, error) {
	if !s.bindAllowed(bindAddr) {
		return nil, fmt.Errorf("bind address %q not allowed", bindAddr)
	}
	if !s.portAllowed(bindPort) {
		return nil, fmt.Errorf("port %d outside allowed range %d-%d", bindPort, s.cfg.ExposePortMin, s.cfg.ExposePortMax)
	}
	if bindPort != 0 || !s.rangeConfigured() {
		return net.Listen("tcp", net.JoinHostPort(bindAddr, strconv.Itoa(int(bindPort))))
	}
	var lastErr error
	for p := s.cfg.ExposePortMin; p <= s.cfg.ExposePortMax; p++ {
		ln, err := net.Listen("tcp", net.JoinHostPort(bindAddr, strconv.Itoa(int(p))))
		if err == nil {
			return ln, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("no free port in range %d-%d: %w", s.cfg.ExposePortMin, s.cfg.ExposePortMax, lastErr)
}

func (s *Server) bindAllowed(bindAddr string) bool {
	ip := net.ParseIP(bindAddr)
	if ip == nil {
		return bindAddr == "localhost"
	}
	if ip.IsLoopback() {
		return true
	}
	if ip.IsUnspecified() {
		return s.cfg.AllowAnyBind
	}
	return s.cfg.AllowAnyBind
}

func (s *Server) acceptForwarded(conn ssh.Conn, ln net.Listener, bindAddr string) {
	for {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go s.forwardConn(conn, nc, bindAddr)
	}
}

func (s *Server) forwardConn(conn ssh.Conn, nc net.Conn, bindAddr string) {
	defer s.wg.Done()
	defer nc.Close()

	local := nc.LocalAddr().(*net.TCPAddr)
	remote, ok := nc.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return
	}

	payload := struct {
		ConnectedAddress  string
		ConnectedPort     uint32
		OriginatorAddress string
		OriginatorPort    uint32
	}{
		ConnectedAddress:  bindAddr,
		ConnectedPort:     uint32(local.Port),
		OriginatorAddress: remote.IP.String(),
		OriginatorPort:    uint32(remote.Port),
	}

	ch, chReqs, err := conn.OpenChannel("forwarded-tcpip", ssh.Marshal(&payload))
	if err != nil {
		s.log.Warn("open forwarded-tcpip channel failed", "err", err)
		return
	}
	go ssh.DiscardRequests(chReqs)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(ch, nc)
		_ = ch.CloseWrite()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(nc, ch)
		if tcp, ok := nc.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		} else {
			_ = nc.Close()
		}
	}()
	wg.Wait()
	_ = ch.Close()
}

func (s *Server) closeAllConns() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close()
	}
}

func replyFalse(req *ssh.Request) {
	if req.WantReply {
		_ = req.Reply(false, nil)
	}
}

var _ = os.ReadFile
