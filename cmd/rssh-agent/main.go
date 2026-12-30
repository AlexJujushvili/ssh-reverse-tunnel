// Command rssh-agent runs on the REMOTE machine (behind NAT/firewall).
//
// All settings are hardcoded below. Build and run it directly (console /
// double-click), or manage it as a system service with the flags below:
//
//	rssh-agent -install    # install Windows Service / Linux systemd unit
//	rssh-agent -start      # start the service
//	rssh-agent -stop       # stop the service
//	rssh-agent -restart    # restart the service
//	rssh-agent -status     # print service status
//	rssh-agent -uninstall  # remove the service
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"rssh/internal/agentssh"
	"rssh/internal/config"
	"rssh/internal/tunnel"
)

var version = "dev"

// ================== SETTINGS (edit here, then build) ==================
const (
	// სერვერის მისამართი (rssh-server).
	ServerAddr = "141.147.61.240:2222"

	// Password for this agent to authenticate to the cloud rssh-server.
	// Must match the cloud server settings.
	TunnelUser     = "tunnel"
	TunnelPassword = "12345678"

	// Login for the STANDARD ssh client connecting to this remote machine (password only).
	LoginUser     = "root"
	LoginPassword = "12345678"

	// Device name reported to the cloud server (shown in active_agents.txt).
	// If empty, the computer's hostname is used automatically.
	DeviceName = "pabellon desk"

	// Embedded SSH server host key file name (created automatically next to the program).
	AgentHostKeyFileName = "rssh_host_key"

	// Shell for sessions (empty = %ComSpec%/cmd.exe on Windows,
	// $SHELL or /bin/sh elsewhere). You may set e.g. "powershell.exe".
	Shell = ""

	// Only warnings/errors are shown; info records are filtered out by the
	// status handler (see status.go). Keep "info" so the green "connected"
	// status is not lost.
	LogLevel = "info"
)

// Ports exposed on the cloud server for incoming SSH/SFTP connections,
// all forwarded to this machine's embedded SSH server. The cloud server
// only allows ports in its configured range (55000-65000 by default):
//
//   - a fixed port, e.g. "0.0.0.0:55000" — then connect with
//     ssh -p 55000 root@<cloud-ip>;
//   - "0.0.0.0:0" — the server assigns the first free port in its range
//     and the agent logs the actual port ("forwarding" remote=...).
//
// Several agents can run at once on the same cloud server as long as
// their ports differ. Add more entries here to expose this same machine
// on several cloud ports at once.
var ExposeOnCloud = []string{
	"0.0.0.0:55008",
}

// ========================================================

func main() {
	action, err := parseArgs(os.Args[1:])
	if err != nil {
		printUsage(os.Stderr)
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}

	if action == actionHelp {
		printUsage(os.Stdout)
		return
	}

	if action != actionNone {
		s, err := newService()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error: service init failed:", err)
			os.Exit(1)
		}
		if action == actionRunService {
			if err := s.Run(); err != nil {
				if l, lerr := s.SystemLogger(nil); lerr == nil {
					_ = l.Error(err)
				}
				os.Exit(1)
			}
			return
		}
		if err := runControl(s, action); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			printPrivilegeHint(err)
			os.Exit(1)
		}
		return
	}

	// No log file on the agent: it would grow without bound (e.g. a
	// reconnect warning every ~30s during a long outage) and eventually
	// fill the disk. The console shows only a compact status view
	// (status.go); the cloud server keeps the durable log file
	// (rssh-server.log next to rssh-server).
	logger, status := newStatusLogger(LogLevel)
	status.Printf(colorDim, "[i] connecting to %s ...", ServerAddr)

	r, err := newRunner(logger)
	if err != nil {
		exitErr(logger, "%v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := r.run(ctx); err != nil {
		exitErr(logger, "%v", err)
	}
	status.Printf(colorDim, "[i] stopped")
}

// runner holds the initialized local SSH server and reverse tunnel so that
// startup failures can be reported synchronously (both in console and service
// mode) before the service manager considers the start successful.
type runner struct {
	ln       net.Listener
	embedded *agentssh.Server
	tun      *tunnel.Tunnel
}

func newRunner(logger *slog.Logger) (*runner, error) {
	hostKeyPath := filepath.Join(exeDir(), AgentHostKeyFileName)
	hostSigner, err := agentssh.LoadOrCreateSigner(hostKeyPath)
	if err != nil {
		return nil, fmt.Errorf("load host key: %w", err)
	}

	embedded, err := agentssh.New(agentssh.Config{
		Username: LoginUser,
		Password: LoginPassword,
		Shell:    Shell,
	}, hostSigner, logger)
	if err != nil {
		return nil, fmt.Errorf("init embedded ssh: %w", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen local ssh: %w", err)
	}
	localAddr := ln.Addr().String()
	logger.Info("embedded ssh server listening", "local", localAddr)

	cfg := buildConfig(localAddr)
	if err := cfg.Validate(); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("config: %w", err)
	}

	tun, err := tunnel.New(cfg, logger)
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("tunnel: %w", err)
	}

	return &runner{ln: ln, embedded: embedded, tun: tun}, nil
}

func buildConfig(localAddr string) *config.Config {
	cfg := config.Default()
	cfg.Server.Addr = ServerAddr
	cfg.Server.User = TunnelUser
	cfg.Server.InsecureIgnoreHostKey = true
	cfg.Auth = config.Auth{Password: TunnelPassword, Agent: false}
	cfg.DeviceName = DeviceName
	for _, remoteAddr := range ExposeOnCloud {
		cfg.Forwards = append(cfg.Forwards, config.Forward{RemoteAddr: remoteAddr, LocalAddr: localAddr})
	}
	cfg.Behavior.Reconnect = true
	cfg.Behavior.ReconnectMinDelay = config.Duration(1 * time.Second)
	cfg.Behavior.ReconnectMaxDelay = config.Duration(30 * time.Second)
	cfg.Behavior.KeepAliveInterval = config.Duration(20 * time.Second)
	cfg.Behavior.KeepAliveTimeout = config.Duration(10 * time.Second)
	cfg.Log = config.Log{Level: LogLevel, Format: "text"}
	return cfg
}

func (r *runner) run(ctx context.Context) error {
	go func() {
		<-ctx.Done()
		_ = r.ln.Close()
	}()
	go func() {
		for {
			c, err := r.ln.Accept()
			if err != nil {
				return
			}
			go r.embedded.HandleConn(c)
		}
	}()
	return r.tun.Run(ctx)
}

func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

func exitErr(logger *slog.Logger, format string, v ...any) {
	logger.Error(fmt.Sprintf(format, v...))
	fmt.Println()
	fmt.Println("Press Enter to exit...")
	_, _ = fmt.Scanln()
	os.Exit(1)
}
