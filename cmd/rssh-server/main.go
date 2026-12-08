// Command rssh-server runs on the CLOUD (public) server.
//
// All settings are hardcoded below. Build and run it - no flags needed.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"rssh/internal/server"
)

var version = "dev"

// ================== SETTINGS (edit here, then build) ==================
const (
	// Public listen address for agent connections.
	ListenAddr = "0.0.0.0:2222"

	// Host key file name (created automatically next to the program).
	HostKeyFileName = "rssh_server_host_key"

	// Password for the remote agent to authenticate to this cloud server.
	// Must match the agent settings.
	TunnelUser     = "tunnel"
	TunnelPassword = "12345678"

	// Allow agent to expose a public port (0.0.0.0) so you can SSH from anywhere.
	AllowAnyBind = true

	// Port range agents may expose on this server (inclusive). Several
	// agents can run at once, each on its own port in this range; an
	// agent requesting port 0 is assigned the first free one. Open this
	// range in the cloud firewall/security list as well.
	ExposePortMin = 55000
	ExposePortMax = 65000

	// Active-agents status file, created next to this program and kept
	// rewritten in real time: one line per connected agent — device
	// name (sent by the agent), its source IP, exposed ports, connect
	// time — followed by a commented hint line with the ready-to-paste
	// ssh command for that port. An agent's lines disappear when it
	// disconnects.
	AgentsFileName = "active_agents.txt"

	// Server-side agent liveness check: ping every interval, disconnect
	// after this many consecutive unanswered pings (the agent's line is
	// removed from the agents file then). With 10s/5s/2 a silently dead
	// connection is detected within ~30 seconds.
	KeepAliveInterval    = 10 * time.Second
	KeepAliveTimeout     = 5 * time.Second
	KeepAliveMaxFailures = 2

	LogLevel  = "info"
	LogFormat = "text"
)

// ========================================================

func main() {
	logFile := setupLogFile()
	logger := newLogger(LogLevel, LogFormat, logFile)
	if logFile != nil {
		defer logFile.Close()
	}

	hostKeyPath := filepath.Join(exeDir(), HostKeyFileName)
	srv, err := server.New(server.Config{
		ListenAddr:           ListenAddr,
		HostKeyFile:          hostKeyPath,
		TunnelUser:           TunnelUser,
		TunnelPassword:       TunnelPassword,
		AllowAnyBind:         AllowAnyBind,
		ExposePortMin:        ExposePortMin,
		ExposePortMax:        ExposePortMax,
		AgentsFile:           filepath.Join(exeDir(), AgentsFileName),
		KeepAliveInterval:    KeepAliveInterval,
		KeepAliveTimeout:     KeepAliveTimeout,
		KeepAliveMaxFailures: KeepAliveMaxFailures,
	}, logger)
	if err != nil {
		exitErr(logger, "init: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("starting rssh-server", "version", version, "listen", ListenAddr, "agents_file", AgentsFileName)
	logger.Info("after agent connects use standard ssh", "example", "ssh -p 55000 root@141.147.61.240", "expose_range", fmt.Sprintf("%d-%d", ExposePortMin, ExposePortMax))

	if err := srv.ListenAndServe(ctx); err != nil {
		exitErr(logger, "serve: %v", err)
	}
}

func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

func setupLogFile() *os.File {
	f, err := os.OpenFile(filepath.Join(exeDir(), "rssh-server.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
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
	time.Sleep(200 * time.Millisecond)
	os.Exit(1)
}
