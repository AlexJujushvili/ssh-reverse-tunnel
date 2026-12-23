//go:build !windows

package agentssh

import (
	"os"
	"os/exec"

	"github.com/creack/pty"
)

type unixShellPTY struct {
	cmd *exec.Cmd
	f   *os.File
}

func (p *unixShellPTY) Read(b []byte) (int, error)  { return p.f.Read(b) }
func (p *unixShellPTY) Write(b []byte) (int, error) { return p.f.Write(b) }
func (p *unixShellPTY) Close() error                { return p.f.Close() }
func (p *unixShellPTY) Wait() error                 { return p.cmd.Wait() }

func (p *unixShellPTY) Resize(cols, rows uint16) error {
	return pty.Setsize(p.f, &pty.Winsize{Cols: cols, Rows: rows})
}

func startShellPTY(shell, command string, hasCommand bool, env []string, dir string, win ptyWin) (shellPTY, error) {
	c := makeShellCommand(shell, command, hasCommand)
	c.Env = env
	c.Dir = dir
	f, err := pty.StartWithSize(c, &pty.Winsize{
		Cols: uint16(win.Cols),
		Rows: uint16(win.Rows),
		X:    uint16(win.X),
		Y:    uint16(win.Y),
	})
	if err != nil {
		return nil, err
	}
	return &unixShellPTY{cmd: c, f: f}, nil
}
