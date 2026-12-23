//go:build windows

package agentssh

import (
	gopty "github.com/aymanbagabas/go-pty"
)

// windowsShellPTY uses the Windows Pseudoconsole (ConPTY) API, so full-screen
// and raw-mode TUI programs work over SSH instead of running on plain pipes.
type windowsShellPTY struct {
	p gopty.Pty
	c *gopty.Cmd
}

func (p *windowsShellPTY) Read(b []byte) (int, error)  { return p.p.Read(b) }
func (p *windowsShellPTY) Write(b []byte) (int, error) { return p.p.Write(b) }
func (p *windowsShellPTY) Wait() error                 { return p.c.Wait() }

func (p *windowsShellPTY) Close() error {
	err := p.p.Close()
	if p.c.Process != nil {
		_ = p.c.Process.Kill()
	}
	return err
}

func (p *windowsShellPTY) Resize(cols, rows uint16) error {
	return p.p.Resize(int(cols), int(rows))
}

func startShellPTY(shell, command string, hasCommand bool, env []string, dir string, win ptyWin) (shellPTY, error) {
	p, err := gopty.New()
	if err != nil {
		return nil, err
	}
	name, args := shellArgs(shell, command, hasCommand)
	c := p.Command(name, args...)
	c.Env = env
	c.Dir = dir
	if err := c.Start(); err != nil {
		_ = p.Close()
		return nil, err
	}
	if win.Cols > 0 && win.Rows > 0 {
		_ = p.Resize(int(win.Cols), int(win.Rows))
	}
	return &windowsShellPTY{p: p, c: c}, nil
}
