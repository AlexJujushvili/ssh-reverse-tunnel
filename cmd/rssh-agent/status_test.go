package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func testStatusHandler(buf *bytes.Buffer) *statusHandler {
	return &statusHandler{
		out:   buf,
		level: slog.LevelInfo,
		cloud: "203.0.113.5",
		user:  "root",
	}
}

func TestStatusHandlerConnectedIsGreenAndShowsCommand(t *testing.T) {
	var buf bytes.Buffer
	h := testStatusHandler(&buf)

	r := slog.NewRecord(time.Now(), slog.LevelInfo, "forwarding", 0)
	r.AddAttrs(slog.String("remote", "0.0.0.0:55000"), slog.String("local", "127.0.0.1:5000"))
	if err := h.Handle(context.Background(), r); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	for _, want := range []string{
		"[OK] connected: 203.0.113.5:55000",
		"ssh -p 55000 root@203.0.113.5",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output %q does not contain %q", got, want)
		}
	}
	if strings.Contains(got, "level=") || strings.Contains(got, "time=") {
		t.Errorf("status line must not contain log metadata: %q", got)
	}
}

func TestStatusHandlerConnectionErrorIsRedWithReason(t *testing.T) {
	var buf bytes.Buffer
	h := testStatusHandler(&buf)

	r := slog.NewRecord(time.Now(), slog.LevelWarn, "disconnected; reconnecting", 0)
	r.AddAttrs(
		slog.Any("err", errors.New("dial tcp 203.0.113.5:2222: i/o timeout")),
		slog.Int("attempt", 2),
		slog.String("delay", "4s"),
	)
	if err := h.Handle(context.Background(), r); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	for _, want := range []string{
		"[!!] connection error: dial tcp 203.0.113.5:2222: i/o timeout",
		"attempt 2",
		"retry in 4s",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output %q does not contain %q", got, want)
		}
	}
}

func TestStatusHandlerDropsNoisyInfo(t *testing.T) {
	var buf bytes.Buffer
	h := testStatusHandler(&buf)

	for _, msg := range []string{"password auth ok", "starting rssh-agent", "ssh session connected"} {
		r := slog.NewRecord(time.Now(), slog.LevelInfo, msg, 0)
		if err := h.Handle(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	if buf.Len() != 0 {
		t.Fatalf("expected noisy info lines to be dropped, got %q", buf.String())
	}
}
