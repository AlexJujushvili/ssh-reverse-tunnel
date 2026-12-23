package agentssh

import (
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/creack/pty"
	psftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Config configures the embedded SSH server running on the remote machine.
type Config struct {
	// Password auth (used when you connect with a standard ssh client).
	Username string // empty means any username is accepted
	Password string
	// Shell to run for sessions. Empty defaults to %ComSpec% (cmd.exe)
	// on Windows, or $SHELL / /bin/sh elsewhere. cmd.exe, PowerShell and
	// sh-like shells are invoked with their own argument conventions
	// (see makeShellCommand).
	Shell string
}

// Server is an embedded SSH server that handles incoming SSH sessions.
type Server struct {
	cfg  Config
	log  *slog.Logger
	sshd *ssh.ServerConfig
}

// New creates the embedded SSH server.
func New(cfg Config, hostSigner ssh.Signer, log *slog.Logger) (*Server, error) {
	if hostSigner == nil {
		return nil, errors.New("host signer is required")
	}
	if cfg.Password == "" {
		return nil, errors.New("password is required")
	}
	s := &Server{cfg: cfg, log: log}

	sshd := &ssh.ServerConfig{ServerVersion: "SSH-2.0-rssh-agent"}
	sshd.AddHostKey(hostSigner)
	sshd.PasswordCallback = func(meta ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
		userOK := cfg.Username == "" || meta.User() == cfg.Username
		passOK := subtle.ConstantTimeCompare(pass, []byte(cfg.Password)) == 1
		if userOK && passOK {
			log.Info("password auth ok", "user", meta.User(), "remote", meta.RemoteAddr().String())
			return &ssh.Permissions{}, nil
		}
		log.Warn("password auth failed", "user", meta.User(), "remote", meta.RemoteAddr().String())
		return nil, fmt.Errorf("password rejected for %q", meta.User())
	}
	sshd.KeyboardInteractiveCallback = func(meta ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
		if cfg.Username != "" && meta.User() != cfg.Username {
			log.Warn("keyboard-interactive auth failed", "user", meta.User(), "remote", meta.RemoteAddr().String())
			return nil, fmt.Errorf("password rejected for %q", meta.User())
		}
		answers, err := client("", "", []string{"Password: "}, []bool{false})
		if err != nil {
			log.Warn("keyboard-interactive auth failed", "user", meta.User(), "remote", meta.RemoteAddr().String(), "err", err)
			return nil, err
		}
		if len(answers) == 1 && subtle.ConstantTimeCompare([]byte(answers[0]), []byte(cfg.Password)) == 1 {
			log.Info("keyboard-interactive auth ok", "user", meta.User(), "remote", meta.RemoteAddr().String())
			return &ssh.Permissions{}, nil
		}
		// Log failures here too: otherwise a rejected keyboard-interactive
		// attempt is invisible, and the client's fallback to password
		// auth just looks like a mysterious second password prompt.
		log.Warn("keyboard-interactive auth failed", "user", meta.User(), "remote", meta.RemoteAddr().String())
		return nil, fmt.Errorf("password rejected for %q", meta.User())
	}

	s.sshd = sshd
	return s, nil
}

// HandleConn serves a single inbound SSH connection on nc.
func (s *Server) HandleConn(nc net.Conn) {
	defer nc.Close()
	conn, chans, reqs, err := ssh.NewServerConn(nc, s.sshd)
	if err != nil {
		s.log.Warn("ssh handshake failed", "remote", nc.RemoteAddr().String(), "err", err)
		return
	}
	defer conn.Close()
	s.log.Info("ssh session connected", "user", conn.User(), "remote", conn.RemoteAddr().String(), "client", string(conn.ClientVersion()))

	go ssh.DiscardRequests(reqs)
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "only session channels are supported")
			continue
		}
		ch, inReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go s.handleSession(ch, inReqs)
	}
	s.log.Info("ssh session disconnected", "user", conn.User(), "remote", conn.RemoteAddr().String())
}

type ptyWin struct {
	Cols uint32
	Rows uint32
	X    uint32
	Y    uint32
}

func parsePtyReq(payload []byte) (string, ptyWin, bool) {
	if len(payload) < 4 {
		return "", ptyWin{}, false
	}
	termLen := int(binary.BigEndian.Uint32(payload))
	rest := payload[4:]
	if len(rest) < termLen+16 {
		return "", ptyWin{}, false
	}
	term := string(rest[:termLen])
	p := rest[termLen:]
	return term, ptyWin{
		Cols: binary.BigEndian.Uint32(p[0:4]),
		Rows: binary.BigEndian.Uint32(p[4:8]),
		X:    binary.BigEndian.Uint32(p[8:12]),
		Y:    binary.BigEndian.Uint32(p[12:16]),
	}, true
}

func parseWinSize(payload []byte) (ptyWin, bool) {
	if len(payload) < 16 {
		return ptyWin{}, false
	}
	return ptyWin{
		Cols: binary.BigEndian.Uint32(payload[0:4]),
		Rows: binary.BigEndian.Uint32(payload[4:8]),
		X:    binary.BigEndian.Uint32(payload[8:12]),
		Y:    binary.BigEndian.Uint32(payload[12:16]),
	}, true
}

func (s *Server) handleSession(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()

	var (
		ptyRequested bool
		termName     = "xterm-256color"
		win          = ptyWin{Cols: 80, Rows: 24}
		env          []string
		ptmx         *os.File
		started      bool
	)

	shell := s.cfg.Shell
	if shell == "" {
		shell = defaultShell()
	}

	startCommand := func(command string, hasCommand bool) error {
		if started {
			return errors.New("session already started")
		}
		started = true

		makeCmd := func() *exec.Cmd {
			c := makeShellCommand(shell, command, hasCommand)
			c.Env = append(os.Environ(), fmt.Sprintf("TERM=%s", termName))
			c.Env = append(c.Env, env...)
			c.Env = withRemotePrompt(shell, hasCommand, c.Env)
			c.Dir = workingDir()
			hideWindow(c)
			return c
		}

		// creack/pty has no Windows implementation: StartWithSize always
		// returns ErrUnsupported there. A PTY is a nice-to-have (line
		// editing, ^C, job control), not a prerequisite for a shell, so
		// never fail the session over it — fall back to plain pipes,
		// which cmd.exe/PowerShell/sh all happily run over.
		var c *exec.Cmd
		usePty := false
		if ptyRequested && runtime.GOOS != "windows" {
			c = makeCmd()
			f, err := pty.StartWithSize(c, &pty.Winsize{Cols: uint16(win.Cols), Rows: uint16(win.Rows), X: uint16(win.X), Y: uint16(win.Y)})
			if err == nil {
				ptmx = f
				usePty = true
				go func() { _, _ = io.Copy(f, ch) }()
				go func() { _, _ = io.Copy(ch, f) }()
			} else {
				s.log.Warn("start pty failed; falling back to piped shell", "err", err, "shell", shell)
				c = nil // StartWithSize may have attempted Start on c; use a fresh Cmd.
			}
		} else if ptyRequested {
			s.log.Info("pty requested but not available on this platform; using piped shell", "shell", shell)
		}

		if !usePty {
			if c == nil {
				c = makeCmd()
			}
			stdin, err := c.StdinPipe()
			if err != nil {
				return err
			}
			stdout, err := c.StdoutPipe()
			if err != nil {
				return err
			}
			stderr, err := c.StderrPipe()
			if err != nil {
				return err
			}
			if err := c.Start(); err != nil {
				return err
			}
			go func() {
				if ptyRequested {
					// Terminal client, but no PTY behind it: emulate
					// echo/line handling over the pipes (see
					// copyTerminalInput). Without this, keystrokes are
					// invisible and Enter (CR) never submits a line.
					_ = copyTerminalInput(stdin, ch, ch)
				} else {
					_, _ = io.Copy(stdin, ch)
				}
				_ = stdin.Close()
			}()
			go func() { _, _ = io.Copy(ch, stdout) }()
			go func() { _, _ = io.Copy(ch.Stderr(), stderr) }()
		}

		go func() {
			err := c.Wait()
			status := struct{ Status uint32 }{Status: 0}
			if err != nil {
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) {
					status.Status = uint32(exitErr.ExitCode())
				} else {
					status.Status = 1
				}
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&status))
			_ = ch.Close()
			if ptmx != nil {
				_ = ptmx.Close()
			}
		}()
		return nil
	}

	for req := range reqs {
		switch req.Type {
		case "pty-req":
			term, w, ok := parsePtyReq(req.Payload)
			if ok {
				ptyRequested = true
				termName = term
				if w.Cols > 0 {
					win.Cols = w.Cols
				}
				if w.Rows > 0 {
					win.Rows = w.Rows
				}
			}
			if req.WantReply {
				_ = req.Reply(ok, nil)
			}
		case "window-change":
			w, ok := parseWinSize(req.Payload)
			if ok && ptmx != nil {
				_ = pty.Setsize(ptmx, &pty.Winsize{Cols: uint16(w.Cols), Rows: uint16(w.Rows), X: uint16(w.X), Y: uint16(w.Y)})
			}
		case "env":
			var kv struct{ Name, Value string }
			if err := ssh.Unmarshal(req.Payload, &kv); err == nil && isSafeEnvName(kv.Name) {
				env = append(env, kv.Name+"="+kv.Value)
			}
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
		case "shell":
			err := startCommand("", false)
			if req.WantReply {
				_ = req.Reply(err == nil, nil)
			}
			if err != nil {
				s.log.Warn("start shell failed", "err", err)
				return
			}
		case "exec":
			var payload struct{ Command string }
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				continue
			}
			err := startCommand(payload.Command, true)
			if req.WantReply {
				_ = req.Reply(err == nil, nil)
			}
			if err != nil {
				s.log.Warn("start exec failed", "err", err)
				return
			}
		case "subsystem":
			var payload struct{ Name string }
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				continue
			}
			if payload.Name != "sftp" {
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				continue
			}
			err := s.startSFTP(ch)
			if req.WantReply {
				_ = req.Reply(err == nil, nil)
			}
			if err != nil {
				s.log.Warn("start sftp failed", "err", err)
				return
			}
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
}

func (s *Server) startSFTP(ch ssh.Channel) error {
	// Run the system sftp-server if available (most compatible with standard sftp clients).
	candidates := []string{
		"/usr/lib/openssh/sftp-server",
		"/usr/libexec/openssh/sftp-server",
		"/usr/lib/ssh/sftp-server",
		"/usr/libexec/sftp-server",
	}
	if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
		candidates = append(candidates,
			filepath.Join(sysRoot, "System32", "OpenSSH", "sftp-server.exe"))
	}
	for _, bin := range candidates {
		if _, err := os.Stat(bin); err == nil {
			cmd := exec.Command(bin)
			hideWindow(cmd)
			cmd.Stdin = ch
			cmd.Stdout = ch
			cmd.Stderr = ch.Stderr()
			cmd.Dir = sftpWorkingDir()
			if err := cmd.Start(); err != nil {
				return err
			}
			go func() {
				_ = cmd.Wait()
				_ = ch.Close()
			}()
			return nil
		}
	}
	// Fallback: try "sftp-server" from PATH.
	if bin, err := exec.LookPath("sftp-server"); err == nil {
		cmd := exec.Command(bin)
		hideWindow(cmd)
		cmd.Stdin = ch
		cmd.Stdout = ch
		cmd.Stderr = ch.Stderr()
		cmd.Dir = sftpWorkingDir()
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() {
			_ = cmd.Wait()
			_ = ch.Close()
		}()
		return nil
	}
	// No sftp-server binary anywhere (typical on Windows, where only the
	// OpenSSH client is installed). Serve the subsystem in-process
	// instead of failing the session: clients then work on any OS with
	// nothing extra installed on the remote machine.
	return s.startEmbeddedSFTP(ch)
}

// startEmbeddedSFTP starts the embedded (pure Go) SFTP server on ch.
func (s *Server) startEmbeddedSFTP(ch ssh.Channel) error {
	srv, err := psftp.NewServer(ch, psftp.WithServerWorkingDirectory(sftpWorkingDir()))
	if err != nil {
		return fmt.Errorf("embedded sftp server: %w", err)
	}
	go func() {
		if err := srv.Serve(); err != nil && !errors.Is(err, io.EOF) {
			s.log.Warn("embedded sftp server exited", "err", err)
		}
		_ = ch.Close()
	}()
	return nil
}

func isSafeEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '=' || c == 0 || c == '\n' || c == '\r' {
			return false
		}
	}
	return true
}

var _ = strings.TrimSpace
