package agentssh

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// A terminal-mode client (raw mode) sends CR for Enter and expects the
// server side to echo keystrokes. Over plain pipes neither happens by
// itself: cmd.exe/sh would see no echo and no LF-terminated line, so
// typing appears to do nothing.
func TestCopyTerminalInput(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantDst  string // forwarded to the shell's stdin
		wantEcho string // written back to the client terminal
	}{
		{"CR submits line", "echo hi\r", "echo hi\r\n", "echo hi\r\n"},
		{"CRLF submits once", "echo hi\r\n", "echo hi\r\n", "echo hi\r\n"},
		{"LF submits line", "echo hi\n", "echo hi\r\n", "echo hi\r\n"},
		{"blank CR gives fresh prompt", "\r", "\r\n", "\r\n"},
		{"backspace edits buffer", "whoamiX\x7f\r", "whoami\r\n", "whoamiX\b \b\r\n"},
		{"ctrl-u kills line", "garbage\x15echo ok\r", "echo ok\r\n", "garbage\b \b\b \b\b \b\b \b\b \b\b \b\b \becho ok\r\n"},
		{"ctrl-c discards line", "echo bad\x03echo ok\r", "\r\necho ok\r\n", "echo bad^C\r\necho ok\r\n"},
		{"arrow keys swallowed", "echo\x1b[A ok\r", "echo ok\r\n", "echo ok\r\n"},
		{"tab forwarded", "echo\thi\r", "echo\thi\r\n", "echo\thi\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dst, echo bytes.Buffer
			err := copyTerminalInput(&dst, strings.NewReader(tt.input), &echo)
			if err != nil && err != io.EOF {
				t.Fatalf("copyTerminalInput: %v", err)
			}
			if dst.String() != tt.wantDst {
				t.Fatalf("shell stdin = %q, want %q", dst.String(), tt.wantDst)
			}
			if echo.String() != tt.wantEcho {
				t.Fatalf("echo = %q, want %q", echo.String(), tt.wantEcho)
			}
		})
	}
}

func TestCopyTerminalInputCtrlD(t *testing.T) {
	var dst, echo bytes.Buffer
	if err := copyTerminalInput(&dst, strings.NewReader("\x04"), &echo); err != nil {
		t.Fatalf("Ctrl-D at empty line: err = %v, want nil (clean EOF)", err)
	}
	if dst.Len() != 0 {
		t.Fatalf("Ctrl-D forwarded %q to shell, want nothing", dst.String())
	}
}
