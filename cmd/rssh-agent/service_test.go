package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestParseArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    cliAction
		wantErr bool
	}{
		{"no flags runs interactively", nil, actionNone, false},
		{"install", []string{"-install"}, actionInstall, false},
		{"uninstall", []string{"-uninstall"}, actionUninstall, false},
		{"start", []string{"-start"}, actionStart, false},
		{"stop", []string{"-stop"}, actionStop, false},
		{"restart", []string{"-restart"}, actionRestart, false},
		{"status", []string{"-status"}, actionStatus, false},
		{"internal service", []string{"-service"}, actionRunService, false},
		{"two actions rejected", []string{"-install", "-start"}, "", true},
		{"unknown flag rejected", []string{"-bogus"}, "", true},
		{"extra argument rejected", []string{"-install", "extra"}, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseArgs(tc.args)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseArgs(%v) error = %v, wantErr %v", tc.args, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("parseArgs(%v) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

type fakeServiceLogger struct {
	info  []string
	error []string
}

func (l *fakeServiceLogger) Error(v ...interface{}) error {
	l.error = append(l.error, strings.TrimSpace(fmt.Sprint(v...)))
	return nil
}
func (l *fakeServiceLogger) Warning(v ...interface{}) error {
	l.info = append(l.info, strings.TrimSpace(fmt.Sprint(v...)))
	return nil
}
func (l *fakeServiceLogger) Info(v ...interface{}) error {
	l.info = append(l.info, strings.TrimSpace(fmt.Sprint(v...)))
	return nil
}
func (l *fakeServiceLogger) Errorf(f string, a ...interface{}) error {
	return l.Error(fmt.Sprintf(f, a...))
}
func (l *fakeServiceLogger) Warningf(f string, a ...interface{}) error {
	return l.Warning(fmt.Sprintf(f, a...))
}
func (l *fakeServiceLogger) Infof(f string, a ...interface{}) error {
	return l.Info(fmt.Sprintf(f, a...))
}

func TestServiceLogWriterRoutesLines(t *testing.T) {
	l := &fakeServiceLogger{}
	w := &serviceLogWriter{logger: l}
	_, _ = w.Write([]byte("[i] connecting ...\n[OK] connected: 203.0.113.5:55000\n[!!] connection error: timeout"))
	// The last line has no trailing newline yet; flushing a newline completes it.
	_, _ = w.Write([]byte("\n"))

	if len(l.info) != 2 || l.info[0] != "[i] connecting ..." || l.info[1] != "[OK] connected: 203.0.113.5:55000" {
		t.Errorf("unexpected info lines: %v", l.info)
	}
	if len(l.error) != 1 || l.error[0] != "[!!] connection error: timeout" {
		t.Errorf("unexpected error lines: %v", l.error)
	}
	if w.buf.Len() != 0 {
		t.Errorf("buffer not drained: %q", w.buf.String())
	}
}

func TestStatusHandlerWithServiceLogWriter(t *testing.T) {
	l := &fakeServiceLogger{}
	h := &statusHandler{out: &serviceLogWriter{logger: l}, level: slog.LevelInfo, cloud: "203.0.113.5", user: "root"}
	r := slog.NewRecord(time.Now(), slog.LevelInfo, "forwarding", 0)
	r.AddAttrs(slog.String("remote", "0.0.0.0:55000"))
	if err := h.Handle(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(l.info, "\n")
	if len(l.info) != 2 || !strings.Contains(joined, "[OK] connected: 203.0.113.5:55000") ||
		!strings.Contains(joined, "ssh -p 55000 root@203.0.113.5") {
		t.Errorf("unexpected info lines: %v", l.info)
	}
	if strings.Contains(joined, "\x1b[") {
		t.Errorf("service log must not contain ANSI colors: %q", joined)
	}
}
