// Command rssh-agent runs on the REMOTE machine (behind NAT/firewall).
//
// All settings are hardcoded below. Build and run it (double-click / execute) - no flags needed.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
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

	// Embedded SSH server host key file name (created automatically next to the program).
	AgentHostKeyFileName = "rssh_agent_host_key"

	// Shell for sessions (empty = %ComSpec%/cmd.exe on Windows,
	// $SHELL or /bin/sh elsewhere). You may set e.g. "powershell.exe".
	Shell = ""

	LogLevel  = "info"
	LogFormat = "text"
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
	"0.0.0.0:55000",
}

// ========================================================

func main() {
	logFile := setupLogFile()
	logger := newLogger(LogLevel, LogFormat, logFile)
	if logFile != nil {
		defer logFile.Close()
	}

	hostKeyPath := filepath.Join(exeDir(), AgentHostKeyFileName)
	hostSigner, err := agentssh.LoadOrCreateSigner(hostKeyPath)
	if err != nil {
		exitErr(logger, "load host key: %v", err)
	}

	embedded, err := agentssh.New(agentssh.Config{
		Username: LoginUser,
		Password: LoginPassword,
		Shell:    Shell,
	}, hostSigner, logger)
	if err != nil {
		exitErr(logger, "init embedded ssh: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		exitErr(logger, "listen local ssh: %v", err)
	}
	localAddr := ln.Addr().String()
	logger.Info("embedded ssh server listening", "local", localAddr)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go embedded.HandleConn(c)
		}
	}()

	cfg := config.Default()
	cfg.Server.Addr = ServerAddr
	cfg.Server.User = TunnelUser
	cfg.Server.InsecureIgnoreHostKey = true
	cfg.Auth = config.Auth{Password: TunnelPassword, Agent: false}
	for _, remoteAddr := range ExposeOnCloud {
		cfg.Forwards = append(cfg.Forwards, config.Forward{RemoteAddr: remoteAddr, LocalAddr: localAddr})
	}
	cfg.Behavior.Reconnect = true
	cfg.Behavior.ReconnectMinDelay = config.Duration(1 * time.Second)
	cfg.Behavior.ReconnectMaxDelay = config.Duration(30 * time.Second)
	cfg.Behavior.KeepAliveInterval = config.Duration(20 * time.Second)
	cfg.Behavior.KeepAliveTimeout = config.Duration(10 * time.Second)
	cfg.Log = config.Log{Level: LogLevel, Format: LogFormat}

	if err := cfg.Validate(); err != nil {
		exitErr(logger, "config: %v", err)
	}

	tun, err := tunnel.New(cfg, logger)
	if err != nil {
		exitErr(logger, "tunnel: %v", err)
	}

	logger.Info("starting rssh-agent", "version", version, "cloud", ServerAddr, "expose_on_cloud", strings.Join(ExposeOnCloud, ","))
	if p := portOf(ExposeOnCloud[0]); p != "0" {
		logger.Info("after connect use standard ssh", "command", fmt.Sprintf("ssh -p %s %s@141.147.61.240", p, LoginUser))
	} else {
		logger.Info("after connect use standard ssh", "note", "the cloud server assigns a free port from its range; see the 'forwarding' log line for the actual port")
	}

	if err := tun.Run(ctx); err != nil {
		exitErr(logger, "run: %v", err)
	}
}

func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

func portOf(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return port
}

func setupLogFile() *os.File {
	// Also write logs next to the executable so double-click runs are diagnosable.
	f, err := os.OpenFile(filepath.Join(exeDir(), "rssh-agent.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil
	}
	return f
}

type multiOut struct {
	files []*os.File
}

func (m multiOut) Write(p []byte) (int, error) {
	for _, f := range m.files {
		if f != nil {
			_, _ = f.Write(p)
		}
	}
	return len(p), nil
}

func newLogger(levelStr, format string, logFile *os.File) *slog.Logger {
	var level slog.Level
	switch levelStr {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	out := multiOut{files: []*os.File{os.Stderr, logFile}}
	var h slog.Handler
	if format == "json" {
		h = slog.NewJSONHandler(out, opts)
	} else {
		h = slog.NewTextHandler(out, opts)
	}
	return slog.New(h)
}

func exitErr(logger *slog.Logger, format string, v ...any) {
	logger.Error(fmt.Sprintf(format, v...))
	fmt.Println()
	fmt.Println("Press Enter to exit...")
	_, _ = fmt.Scanln()
	os.Exit(1)
}
