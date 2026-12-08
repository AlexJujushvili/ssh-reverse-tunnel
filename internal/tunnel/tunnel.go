// Package tunnel implements a persistent SSH reverse tunnel client.
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"net"
	"time"

	"golang.org/x/crypto/ssh"

	"rssh/internal/auth"
	"rssh/internal/config"
)

// Tunnel maintains a set of remote port forwards to a local target.
type Tunnel struct {
	cfg       *config.Config
	log       *slog.Logger
	sshConfig *ssh.ClientConfig
}

// New validates the authentication and host key configuration and returns a Tunnel.
func New(cfg *config.Config, log *slog.Logger) (*Tunnel, error) {
	methods, err := auth.Methods(&cfg.Auth)
	if err != nil {
		return nil, err
	}
	hostKey, err := auth.HostKeyCallback(&cfg.Server)
	if err != nil {
		return nil, err
	}
	return &Tunnel{
		cfg: cfg,
		log: log,
		sshConfig: &ssh.ClientConfig{
			User:            cfg.Server.User,
			Auth:            methods,
			HostKeyCallback: hostKey,
			Timeout:         cfg.Behavior.ConnectTimeout.Std(),
		},
	}, nil
}

// Run connects to the server and reconnects automatically until ctx is cancelled.
// It returns nil on a clean shutdown.
func (t *Tunnel) Run(ctx context.Context) error {
	attempt := 0
	for {
		if ctx.Err() != nil {
			return nil
		}

		started := time.Now()
		err := t.runSession(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			err = errors.New("session ended unexpectedly")
		}
		if !t.cfg.Behavior.Reconnect {
			return err
		}

		// A session that stayed up for a while resets the backoff counter.
		if time.Since(started) >= t.cfg.Behavior.ReconnectMaxDelay.Std() {
			attempt = 0
		}
		attempt++

		delay := t.backoff(attempt)
		t.log.Warn("disconnected; reconnecting",
			"err", err,
			"attempt", attempt,
			"delay", delay.String(),
		)

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func (t *Tunnel) dial(ctx context.Context) (*ssh.Client, error) {
	timeout := t.cfg.Behavior.ConnectTimeout.Std()
	dialCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		dialCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	dialer := net.Dialer{}
	netConn, err := dialer.DialContext(dialCtx, "tcp", t.cfg.Server.Addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", t.cfg.Server.Addr, err)
	}
	if deadline, ok := dialCtx.Deadline(); ok {
		_ = netConn.SetDeadline(deadline)
	}

	conn, chans, reqs, err := ssh.NewClientConn(netConn, t.cfg.Server.Addr, t.sshConfig)
	if err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("ssh handshake with %s: %w", t.cfg.Server.Addr, err)
	}
	_ = netConn.SetDeadline(time.Time{})
	return ssh.NewClient(conn, chans, reqs), nil
}

// backoff returns an exponentially growing delay with +/-20% jitter, clamped
// to the configured min/max values.
func (t *Tunnel) backoff(attempt int) time.Duration {
	min := t.cfg.Behavior.ReconnectMinDelay.Std()
	max := t.cfg.Behavior.ReconnectMaxDelay.Std()
	if min <= 0 {
		min = time.Second
	}
	if max < min {
		max = min
	}

	d := min
	for i := 1; i < attempt && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}

	jittered := time.Duration(float64(d) * (0.8 + rand.Float64()*0.4))
	if jittered < min {
		jittered = min
	}
	if jittered > max {
		jittered = max
	}
	return jittered
}
