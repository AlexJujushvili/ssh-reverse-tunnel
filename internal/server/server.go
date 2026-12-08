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

	"golang.org/x/crypto/ssh"

	"rssh/internal/agentssh"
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
}

// Server accepts SSH clients and serves reverse port forwards.
type Server struct {
	cfg  Config
	log  *slog.Logger
	sshd *ssh.ServerConfig

	mu    sync.Mutex
	conns map[ssh.Conn]struct{}
	wg    sync.WaitGroup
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

	return &Server{cfg: cfg, log: log, sshd: sshd, conns: make(map[ssh.Conn]struct{})}, nil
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
	go s.handleGlobalRequests(conn, reqs)
	go func() {
		for newChan := range chans {
			_ = newChan.Reject(ssh.Prohibited, "this server only allows reverse port forwarding")
		}
	}()
	_ = conn.Wait()
	s.log.Info("agent disconnected", "user", conn.User(), "remote", conn.RemoteAddr().String())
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
		case "tcpip-forward":
			var payload struct {
				BindAddr string
				BindPort uint32
			}
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				replyFalse(req)
				continue
			}
			if !s.bindAllowed(payload.BindAddr) {
				s.log.Warn("forward bind denied", "user", conn.User(), "bind", payload.BindAddr, "port", payload.BindPort)
				replyFalse(req)
				continue
			}
			addr := net.JoinHostPort(payload.BindAddr, strconv.Itoa(int(payload.BindPort)))
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				s.log.Warn("forward listen failed", "addr", addr, "err", err)
				replyFalse(req)
				continue
			}

			actualPort := uint32(ln.Addr().(*net.TCPAddr).Port)
			mu.Lock()
			listeners[addr] = ln
			mu.Unlock()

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
			mu.Lock()
			if ln, ok := listeners[addr]; ok {
				_ = ln.Close()
				delete(listeners, addr)
			}
			mu.Unlock()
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
