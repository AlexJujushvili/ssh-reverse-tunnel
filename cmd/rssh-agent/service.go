package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kardianos/service"
)

const (
	serviceName        = "rssh-agent"
	serviceDisplayName = "RSSH Agent (Reverse SSH Tunnel)"
	serviceDescription = "Keeps a reverse SSH tunnel to the cloud relay so this machine is reachable via standard SSH/SFTP."
)

type cliAction string

const (
	actionNone        cliAction = ""
	actionInstall     cliAction = "install"
	actionUninstall   cliAction = "uninstall"
	actionStart       cliAction = "start"
	actionStop        cliAction = "stop"
	actionRestart     cliAction = "restart"
	actionStatus      cliAction = "status"
	actionRunService  cliAction = "service"
)

var actionFlags = []struct {
	name   string
	action cliAction
	usage  string
}{
	{"install", actionInstall, "install as a system service (Windows Service / Linux systemd)"},
	{"uninstall", actionUninstall, "uninstall the system service"},
	{"start", actionStart, "start the system service"},
	{"stop", actionStop, "stop the system service"},
	{"restart", actionRestart, "restart the system service"},
	{"status", actionStatus, "show the system service status"},
	{"service", actionRunService, "internal: run under the OS service manager"},
}

// parseArgs interprets the -install/-uninstall/-start/-stop/-restart/-status
// flags. With no flags the agent runs interactively as before.
func parseArgs(args []string) (cliAction, error) {
	fs := flag.NewFlagSet("rssh-agent", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	flags := make(map[cliAction]*bool, len(actionFlags))
	for _, af := range actionFlags {
		flags[af.action] = fs.Bool(af.name, false, af.usage)
	}
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() > 0 {
		return "", fmt.Errorf("unexpected arguments: %v", fs.Args())
	}

	var selected []cliAction
	for _, af := range actionFlags {
		if *flags[af.action] {
			selected = append(selected, af.action)
		}
	}
	switch len(selected) {
	case 0:
		return actionNone, nil
	case 1:
		return selected[0], nil
	default:
		return "", errors.New("use only one of the service flags at a time")
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, "usage: rssh-agent [-install | -uninstall | -start | -stop | -restart | -status]")
	fmt.Fprintln(os.Stderr, "       rssh-agent            (run interactively in the console)")
}

func printPrivilegeHint(err error) {
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "access is denied") && !strings.Contains(msg, "permission denied") {
		return
	}
	if runtime.GOOS == "windows" {
		fmt.Fprintln(os.Stderr, "hint: run this command from an elevated Administrator terminal.")
	} else {
		fmt.Fprintln(os.Stderr, "hint: run this command with sudo (root privileges).")
	}
}

func newService() (service.Service, error) {
	// Config.Dependencies means Windows SCM service names, but systemd unit
	// directives on Linux. Only set it on Linux so Windows has no bogus
	// dependency that prevents the service from starting (error 1075).
	var deps []string
	if runtime.GOOS == "linux" {
		deps = []string{
			"After=network-online.target",
			"Wants=network-online.target",
		}
	}

	return service.New(&program{}, &service.Config{
		Name:        serviceName,
		DisplayName: serviceDisplayName,
		Description: serviceDescription,
		// The service manager starts the same binary with -service so that
		// service.Run() is used instead of the interactive console mode.
		Arguments:    []string{"-service"},
		Dependencies: deps,
		Option: service.KeyValue{
			// Windows
			"StartType":              "automatic",
			"OnFailure":              "restart",
			"OnFailureDelayDuration": "5s",
			// Linux (systemd)
			"Restart": "always",
		},
	})
}

func runControl(s service.Service, action cliAction) error {
	if action == actionStatus {
		st, err := s.Status()
		if err != nil {
			return fmt.Errorf("status: %w", err)
		}
		text := "unknown"
		switch st {
		case service.StatusRunning:
			text = "running"
		case service.StatusStopped:
			text = "stopped"
		}
		fmt.Printf("service %s (%s): %s\n", s, s.Platform(), text)
		if st == service.StatusStopped {
			fmt.Println("start it with: rssh-agent -start")
		}
		return nil
	}

	if err := service.Control(s, string(action)); err != nil {
		return err
	}

	switch action {
	case actionInstall:
		fmt.Printf("installed service %s (%s)\n", s, s.Platform())
		fmt.Println("start it with: rssh-agent -start")
	case actionUninstall:
		fmt.Printf("uninstalled service %s (%s)\n", s, s.Platform())
	case actionStart:
		fmt.Printf("started service %s (%s)\n", s, s.Platform())
	case actionStop:
		fmt.Printf("stopped service %s (%s)\n", s, s.Platform())
	case actionRestart:
		fmt.Printf("restarted service %s (%s)\n", s, s.Platform())
	}
	return nil
}

// program implements service.Interface for kardianos/service.
type program struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// Start must return quickly; the tunnel runs in a goroutine.
func (p *program) Start(s service.Service) error {
	sysLog, err := s.Logger(nil)
	if err != nil {
		return err
	}

	st := &statusHandler{
		out:   &serviceLogWriter{logger: sysLog},
		color: false,
		level: parseLogLevel(LogLevel),
		cloud: cloudHost(ServerAddr),
		user:  LoginUser,
	}
	logger := slog.New(st)
	st.Printf(colorDim, "[i] connecting to %s ...", ServerAddr)

	r, err := newRunner(logger)
	if err != nil {
		_ = sysLog.Error("rssh-agent startup failed: " + err.Error())
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.mu.Lock()
	p.cancel = cancel
	p.done = done
	p.mu.Unlock()

	go func() {
		defer close(done)
		if err := r.run(ctx); err != nil {
			_ = sysLog.Error("rssh-agent stopped: " + err.Error())
			return
		}
		st.Printf(colorDim, "[i] stopped")
	}()
	return nil
}

// Stop cancels the tunnel context and waits briefly for cleanup.
func (p *program) Stop(s service.Service) error {
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
	return nil
}

// serviceLogWriter adapts statusHandler's line-oriented output to
// service.Logger (Windows Event Log / Linux journald / syslog).
type serviceLogWriter struct {
	logger service.Logger
	buf    bytes.Buffer
}

func (w *serviceLogWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	for {
		data := w.buf.Bytes()
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(data[:i]), "\r")
		w.buf.Next(i + 1)
		w.emit(line)
	}
	return len(p), nil
}

func (w *serviceLogWriter) emit(line string) {
	if line == "" {
		return
	}
	if strings.HasPrefix(line, "[!!]") {
		_ = w.logger.Error(line)
		return
	}
	_ = w.logger.Info(line)
}
