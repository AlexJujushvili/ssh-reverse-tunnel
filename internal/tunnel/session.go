package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"rssh/internal/config"
)

// session is a single live SSH connection and all of its forwards.
type session struct {
	t      *Tunnel
	client *ssh.Client

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool

	handlers sync.WaitGroup
}

// runSession establishes one connection, starts all forwards and blocks until
// the connection fails or ctx is cancelled.
func (t *Tunnel) runSession(ctx context.Context) error {
	client, err := t.dial(ctx)
	if err != nil {
		return err
	}

	s := &session{t: t, client: client, conns: make(map[net.Conn]struct{})}
	t.log.Info("connected", "server", t.cfg.Server.Addr, "user", t.cfg.Server.User)
	defer s.shutdown()

	keepAliveCtx, cancelKeepAlive := context.WithCancel(ctx)
	defer cancelKeepAlive()
	go s.keepAlive(keepAliveCtx)

	// Tell the server this machine's name so it can list us in its
	// active-agents file. Older servers simply ignore unknown requests.
	name := t.cfg.DeviceName
	if name == "" {
		if host, err := os.Hostname(); err == nil {
			name = host
		}
	}
	if name != "" {
		if _, _, err := client.SendRequest(config.AgentInfoRequest, true, ssh.Marshal(&config.AgentInfo{Name: name})); err != nil {
			t.log.Warn("send agent info failed", "err", err)
		}
	}

	listeners := make([]net.Listener, len(t.cfg.Forwards))
	for i, f := range t.cfg.Forwards {
		ln, err := client.Listen("tcp", f.RemoteAddr)
		if err != nil {
			for _, opened := range listeners[:i] {
				_ = opened.Close()
			}
			return fmt.Errorf("request remote forward %s: %w", f.RemoteAddr, err)
		}
		listeners[i] = ln
		// Log the listener's actual address: for a requested port 0 the
		// server assigns the real port, which differs from f.RemoteAddr.
		t.log.Info("forwarding", "remote", ln.Addr().String(), "local", f.LocalAddr)
	}

	serveCtx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()

	errCh := make(chan error, len(listeners))
	var serveWG sync.WaitGroup
	for i := range listeners {
		f := t.cfg.Forwards[i]
		ln := listeners[i]
		serveWG.Add(1)
		go func() {
			defer serveWG.Done()
			if err := s.acceptLoop(serveCtx, ln, f.LocalAddr); err != nil {
				select {
				case errCh <- err:
				default:
				}
			}
		}()
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errCh:
	}

	cancelServe()
	for _, ln := range listeners {
		_ = ln.Close()
	}
	serveWG.Wait()
	return runErr
}

func (s *session) acceptLoop(ctx context.Context, ln net.Listener, localAddr string) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept on %s: %w", ln.Addr(), err)
		}
		s.handlers.Add(1)
		go s.handle(ctx, conn, localAddr)
	}
}

func (s *session) handle(ctx context.Context, remote net.Conn, localAddr string) {
	defer s.handlers.Done()
	defer remote.Close()
	s.track(remote)
	defer s.untrack(remote)

	dialer := net.Dialer{Timeout: s.t.cfg.Behavior.DialTimeout.Std()}
	local, err := dialer.DialContext(ctx, "tcp", localAddr)
	if err != nil {
		s.t.log.Warn("dial local target failed", "local", localAddr, "err", err)
		return
	}
	defer local.Close()
	s.track(local)
	defer s.untrack(local)

	s.t.log.Debug("new connection", "remote", remote.RemoteAddr().String(), "local", localAddr)
	proxy(remote, local)
}

func (s *session) track(c net.Conn) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = c.Close()
		return
	}
	s.conns[c] = struct{}{}
	s.mu.Unlock()
}

func (s *session) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

func (s *session) shutdown() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()

	_ = s.client.Close()
	s.handlers.Wait()
}

func (s *session) keepAlive(ctx context.Context) {
	interval := s.t.cfg.Behavior.KeepAliveInterval.Std()
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.ping(ctx); err != nil {
				s.t.log.Warn("keepalive failed; closing session", "err", err)
				_ = s.client.Close()
				return
			}
		}
	}
}

func (s *session) ping(ctx context.Context) error {
	timeout := s.t.cfg.Behavior.KeepAliveTimeout.Std()
	done := make(chan error, 1)
	go func() {
		_, _, err := s.client.SendRequest("keepalive@openssh.com", true, nil)
		done <- err
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	case <-timer.C:
		return fmt.Errorf("keepalive timed out after %s", timeout)
	}
}

// proxy copies data in both directions and performs a half-close when one side
// finishes writing, so protocols such as HTTP and SSH terminate cleanly.
func proxy(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(a, b)
		closeWrite(a)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(b, a)
		closeWrite(b)
	}()
	wg.Wait()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}
