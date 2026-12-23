package agentssh

import (
	"bytes"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	psftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	testUser     = "root"
	testPassword = "testpass123"
)

func startTestServer(t *testing.T) string {
	t.Helper()
	signer, err := LoadOrCreateSigner(filepath.Join(t.TempDir(), "host_key"))
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	srv, err := New(Config{Username: testUser, Password: testPassword}, signer,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("agentssh.New: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.HandleConn(c)
		}
	}()
	return ln.Addr().String()
}

func dialTestServer(t *testing.T, addr string, methods ...ssh.AuthMethod) *ssh.Client {
	t.Helper()
	client, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            testUser,
		Auth:            methods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func readChunks(r io.Reader, chunks chan<- []byte) {
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunks <- append([]byte(nil), buf[:n]...)
		}
		if err != nil {
			return
		}
	}
}

// Regression test for "shell request failed on channel 0": an interactive
// client requests a PTY then a shell. On Windows creack/pty always fails
// ("unsupported"), which used to abort the session; the server must fall
// back to a piped shell instead.
func TestInteractiveShellWithPTY(t *testing.T) {
	addr := startTestServer(t)
	client := dialTestServer(t, addr, ssh.Password(testPassword))

	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	defer session.Close()

	stdin, err := session.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	if err := session.RequestPty("xterm-256color", 24, 80, ssh.TerminalModes{}); err != nil {
		t.Fatalf("request pty: %v", err)
	}
	if err := session.Shell(); err != nil {
		t.Fatalf("shell request failed: %v", err)
	}

	chunks := make(chan []byte, 100)
	go readChunks(stdout, chunks)
	go readChunks(stderr, chunks)

	// Give the shell a moment to bring up its terminal (ConPTY in
	// particular drops input that arrives before the console is ready).
	time.Sleep(300 * time.Millisecond)

	const marker = "rssh-pty-test-ok"
	// Simulate a real terminal: a line terminated by Enter (CR, not LF).
	if _, err := stdin.Write([]byte("echo " + marker + "\r")); err != nil {
		t.Fatalf("write command: %v", err)
	}

	// The marker appears twice: once echoed back in the typed command and
	// once as the command's output. ConPTY redraws the prompt without a
	// trailing newline, so scan the raw stream instead of whole lines.
	var seen []byte
	deadline := time.After(15 * time.Second)
found:
	for {
		select {
		case chunk := <-chunks:
			seen = append(seen, chunk...)
			if bytes.Count(seen, []byte(marker)) >= 2 {
				break found
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q in shell output; got %q", marker, seen)
		}
	}

	_, _ = io.WriteString(stdin, "exit\r")
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("shell did not exit after 'exit'")
	}
}

func TestExecCommand(t *testing.T) {
	addr := startTestServer(t)
	client := dialTestServer(t, addr, ssh.Password(testPassword))

	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	defer session.Close()

	// "echo <marker>" works in cmd.exe (/c), PowerShell -Command and sh -c.
	out, err := session.Output("echo rssh-exec-test-ok")
	if err != nil {
		t.Fatalf("exec failed: %v (output %q)", err, out)
	}
	if !strings.Contains(string(out), "rssh-exec-test-ok") {
		t.Fatalf("exec output = %q, want it to contain marker", out)
	}
}

// Regression test: on Windows there is no sftp-server binary, which used
// to fail the subsystem request ("sftp-server not found"). The agent must
// serve SFTP itself so standard sftp clients can connect. Password auth
// was never the problem — it succeeds, then the subsystem was refused.
func TestSFTPSubsystem(t *testing.T) {
	addr := startTestServer(t)
	client := dialTestServer(t, addr, ssh.Password(testPassword))

	sc, err := psftp.NewClient(client)
	if err != nil {
		t.Fatalf("sftp client (subsystem request): %v", err)
	}
	defer sc.Close()

	// Absolute path: the session's default directory varies by OS
	// (C:\ on Windows) and may not be writable for new files.
	name := "/" + filepath.ToSlash(filepath.Join(t.TempDir(), "rssh_sftp_test_file.txt"))
	defer sc.Remove(name)

	w, err := sc.Create(name)
	if err != nil {
		t.Fatalf("sftp create: %v", err)
	}
	if _, err := w.Write([]byte("hello sftp")); err != nil {
		t.Fatalf("sftp write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("sftp close: %v", err)
	}

	r, err := sc.Open(name)
	if err != nil {
		t.Fatalf("sftp open: %v", err)
	}
	data, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("sftp read: %v", err)
	}
	if string(data) != "hello sftp" {
		t.Fatalf("sftp round-trip = %q, want %q", data, "hello sftp")
	}
}

func TestKeyboardInteractiveAuth(t *testing.T) {
	addr := startTestServer(t)
	client := dialTestServer(t, addr, ssh.KeyboardInteractive(
		func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i, q := range questions {
				if strings.Contains(q, "Password") {
					answers[i] = testPassword
				}
			}
			return answers, nil
		}))
	_ = client // dial succeeding is the assertion
}
