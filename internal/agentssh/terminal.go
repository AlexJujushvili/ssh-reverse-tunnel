package agentssh

import (
	"bufio"
	"io"
	"strings"
	"unicode/utf8"
)

// copyTerminalInput forwards input from a terminal-mode SSH client to a
// shell that is running over plain pipes (the Windows PTY fallback).
//
// A real PTY provides echo and canonical line handling; pipes provide
// neither, and a terminal client assumes both. Without this emulation
// typing appears to do nothing at all:
//
//   - nothing is echoed, so keystrokes are invisible;
//   - terminals send CR for Enter, but pipe readers (cmd.exe, sh) only
//     recognise LF, so entered commands never execute.
//
// copyTerminalInput therefore echoes printable input back immediately,
// buffers the line locally (so backspace/Ctrl-U/Ctrl-C edit it instead of
// sending control bytes into the shell's pipe), and forwards complete
// lines terminated with CRLF. Escape sequences (arrows, function keys)
// are swallowed: a piped shell has no way to act on them anyway.
//
// It returns when src reaches EOF, when dst fails (shell exited), or on
// Ctrl-D at an empty line. The caller closes dst, and the shell then
// exits on EOF.
func copyTerminalInput(dst io.Writer, src io.Reader, echo io.Writer) error {
	r := bufio.NewReader(src)
	var line []byte
	skipLF := false

	flushLine := func() error {
		out := make([]byte, 0, len(line)+2)
		out = append(out, line...)
		out = append(out, '\r', '\n')
		line = line[:0]
		if _, err := dst.Write(out); err != nil {
			return err
		}
		_, err := echo.Write([]byte("\r\n"))
		return err
	}

	for {
		b, err := r.ReadByte()
		if err != nil {
			return err
		}
		if skipLF {
			skipLF = false
			if b == '\n' {
				continue // swallow the LF half of a CRLF pair
			}
		}

		switch {
		case b == '\r':
			if err := flushLine(); err != nil {
				return err
			}
			skipLF = true
		case b == '\n':
			if err := flushLine(); err != nil {
				return err
			}
		case b == 0x7f || b == 0x08: // DEL / BS
			if len(line) > 0 {
				line = popLastRune(line)
				if _, err := echo.Write([]byte("\b \b")); err != nil {
					return err
				}
			}
		case b == 0x03: // Ctrl-C: abandon the buffered line, fresh prompt
			line = line[:0]
			if _, err := echo.Write([]byte("^C\r\n")); err != nil {
				return err
			}
			if _, err := dst.Write([]byte("\r\n")); err != nil {
				return err
			}
		case b == 0x04: // Ctrl-D: EOF, but only at an empty line
			if len(line) == 0 {
				return nil
			}
		case b == 0x15: // Ctrl-U: kill the buffered line
			if len(line) > 0 {
				if _, err := echo.Write([]byte(strings.Repeat("\b \b", utf8.RuneCount(line)))); err != nil {
					return err
				}
				line = line[:0]
			}
		case b == 0x0c: // Ctrl-L: clear the screen, redraw buffered input
			if _, err := echo.Write([]byte("\x1b[2J\x1b[H")); err != nil {
				return err
			}
			if len(line) > 0 {
				if _, err := echo.Write(line); err != nil {
					return err
				}
			}
		case b == 0x1b: // escape sequence (arrows, keys): swallow
			if err := consumeEscape(r); err != nil {
				return err
			}
		case b == '\t':
			line = append(line, b)
			if _, err := echo.Write([]byte{b}); err != nil {
				return err
			}
		case b < 0x20:
			// Other control characters have no meaning over a pipe;
			// swallow them instead of injecting them into the line.
		default:
			line = append(line, b)
			if _, err := echo.Write([]byte{b}); err != nil {
				return err
			}
		}
	}
}

// consumeEscape swallows one escape sequence after the ESC byte has been
// read: a CSI sequence (ESC [ ... final), an SS3 sequence (ESC O final),
// or a single Alt-modified character (ESC <char>).
func consumeEscape(r *bufio.Reader) error {
	b, err := r.ReadByte()
	if err != nil {
		return err
	}
	switch b {
	case '[':
		for {
			c, err := r.ReadByte()
			if err != nil {
				return err
			}
			if c >= 0x40 && c <= 0x7e {
				return nil
			}
		}
	case 'O':
		_, err := r.ReadByte()
		return err
	default:
		return nil
	}
}

// popLastRune removes the last UTF-8 rune (possibly multi-byte) from b.
func popLastRune(b []byte) []byte {
	i := len(b) - 1
	for i > 0 && b[i]&0xC0 == 0x80 {
		i--
	}
	return b[:i]
}
