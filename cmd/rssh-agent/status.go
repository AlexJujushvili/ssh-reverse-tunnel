package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// ANSI colors for the status-only agent console.
const (
	colorReset = "\x1b[0m"
	colorGreen = "\x1b[32m"
	colorRed   = "\x1b[31m"
	colorDim   = "\x1b[90m"
)

// statusHandler turns the agent's slog records into a compact, colored status
// view: one green block per established forward and one red line per error.
// Everything else (startup chatter, per-session logs) is dropped on purpose:
// the agent must not spam the console and must not write a log file.
type statusHandler struct {
	mu    sync.Mutex
	out   io.Writer
	color bool
	level slog.Level

	cloud string // cloud server host, e.g. 141.147.61.240
	user  string // login user shown in the ssh example
}

func (h *statusHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level
}

func (h *statusHandler) Handle(_ context.Context, r slog.Record) error {
	switch r.Message {
	case "forwarding":
		// Info from internal/tunnel: a remote port is ready on the cloud
		// server. This is the moment the machine becomes reachable, so
		// print the full green status block here.
		remote, _ := recordString(r, "remote")
		host, port := splitAddr(remote)
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = h.cloud
		}
		command := fmt.Sprintf("ssh -p %s %s@%s", port, h.user, host)
		return h.write(colorGreen, fmt.Sprintf("[OK] connected: %s:%s\n     %s\n", host, port, command))

	case "disconnected; reconnecting":
		// Warn from internal/tunnel after a failed dial, a dropped
		// connection or a keepalive timeout.
		reason, _ := recordString(r, "err")
		line := "[!!] connection error: " + reason
		if attempt, ok := recordString(r, "attempt"); ok && attempt != "" {
			line += " (attempt " + attempt
			if delay, ok := recordString(r, "delay"); ok && delay != "" {
				line += ", retry in " + delay
			}
			line += ")"
		}
		return h.write(colorRed, line+"\n")

	case "keepalive failed; closing session":
		reason, _ := recordString(r, "err")
		return h.write(colorRed, "[!!] keepalive failed: "+reason+"; reconnecting\n")
	}

	// Anything below a warning is noise for this console.
	if r.Level < slog.LevelWarn {
		return nil
	}

	// Generic warning/error (auth failure, shell start failure, ...).
	line := "[!!] " + r.Message
	if reason, ok := recordString(r, "err"); ok && reason != "" {
		line += ": " + reason
	}
	if ctx := shortAttrs(r); ctx != "" {
		line += " (" + ctx + ")"
	}
	return h.write(colorRed, line+"\n")
}

// Printf writes a colored status line directly (used for startup/shutdown).
func (h *statusHandler) Printf(color, format string, args ...any) {
	_ = h.write(color, fmt.Sprintf(format, args...)+"\n")
}

func (h *statusHandler) write(color, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.color {
		text = color + text + colorReset
	}
	_, err := io.WriteString(h.out, text)
	return err
}

// WithAttrs is a no-op: this handler only renders the fields it needs.
func (h *statusHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

// WithGroup is a no-op for the same reason.
func (h *statusHandler) WithGroup(string) slog.Handler { return h }

func parseLogLevel(levelStr string) slog.Level {
	switch strings.ToLower(levelStr) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func newStatusLogger(levelStr string) (*slog.Logger, *statusHandler) {
	out := os.Stdout
	h := &statusHandler{
		out:   out,
		color: colorEnabled(out),
		level: parseLogLevel(levelStr),
		cloud: cloudHost(ServerAddr),
		user:  LoginUser,
	}
	return slog.New(h), h
}

func colorEnabled(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false // redirected to a file/pipe: no escape codes
	}
	return enableANSI(f)
}

func cloudHost(addr string) string {
	if host, _ := splitAddr(addr); host != "" {
		return host
	}
	return addr
}

func splitAddr(addr string) (string, string) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", ""
	}
	return strings.Trim(host, "[]"), port
}

func recordString(r slog.Record, key string) (string, bool) {
	var out string
	var ok bool
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != key {
			return true
		}
		out, ok = attrText(a), true
		return false
	})
	return out, ok
}

func shortAttrs(r slog.Record) string {
	var parts []string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "err" && a.Key != "" {
			parts = append(parts, a.Key+"="+attrText(a))
		}
		return true
	})
	return strings.Join(parts, " ")
}

func attrText(a slog.Attr) string {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return v.String()
	case slog.KindDuration:
		return v.Duration().String()
	case slog.KindTime:
		return v.Time().Format(time.RFC3339)
	default:
		if err, ok := v.Any().(error); ok {
			return err.Error()
		}
		return fmt.Sprint(v.Any())
	}
}
