package agentssh

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// defaultShell returns the shell to use when none is configured.
//
// On Windows there is no $SHELL and no /bin/sh, so use %ComSpec%
// (cmd.exe). On Unix-like systems use $SHELL, falling back to /bin/sh.
func defaultShell() string {
	if runtime.GOOS == "windows" {
		if comspec := os.Getenv("ComSpec"); comspec != "" {
			return comspec
		}
		if comspec := os.Getenv("COMSPEC"); comspec != "" {
			return comspec
		}
		return "cmd.exe"
	}
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	return "/bin/sh"
}

// sftpWorkingDir returns the directory SFTP sessions start in. On
// Windows that is the root of the system drive (C:\ by default) rather
// than the user's home, so clients opening a session land at a familiar
// place and reach user folders by absolute path (e.g. /C:/Users/me).
// Elsewhere it is the home directory, as before.
func sftpWorkingDir() string {
	if runtime.GOOS == "windows" {
		drive := os.Getenv("SystemDrive")
		if drive == "" {
			drive = "C:"
		}
		return drive + `\`
	}
	return workingDir()
}

// workingDir returns the directory sessions start in.
func workingDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	if home := os.Getenv("HOME"); home != "" {
		return home
	}
	return "."
}

// shellBase returns the lowercase base name of shell without a .exe suffix,
// e.g. `C:\Windows\System32\cmd.exe` -> "cmd", "/bin/bash" -> "bash".
func shellBase(shell string) string {
	base := strings.ToLower(filepath.Base(shell))
	return strings.TrimSuffix(base, ".exe")
}

// withRemotePrompt gives interactive cmd.exe sessions a distinctive
// prompt, so a remote shell is not confused with a local terminal (the
// default prompt is identical, e.g. `C:\Users\Alex751>` on both sides):
//
//	$E[1;32m[rssh]$E[0m $P$G
//
// i.e. a bold green "[rssh]", then the current path. The ANSI escapes
// ride the SSH channel like any other output, so the client's terminal
// renders the colour. A PROMPT already present in the agent's
// environment is respected and left untouched.
func withRemotePrompt(shell string, hasCommand bool, env []string) []string {
	if hasCommand || shellBase(shell) != "cmd" {
		return env
	}
	for _, kv := range env {
		if strings.HasPrefix(strings.ToUpper(kv), "PROMPT=") {
			return env
		}
	}
	return append(env, `PROMPT=$E[1;32m[rssh]$E[0m $P$G `)
}

// makeShellCommand builds the command for an interactive shell (hasCommand
// == false) or for a one-off command (hasCommand == true).
//
// Argument conventions differ per shell and are not interchangeable:
//
//   - cmd.exe:        interactive: (none)   exec: /c <command>
//   - powershell/pwsh: interactive: (none)  exec: -Command <command>
//   - sh-like shells (sh/bash/zsh, incl. Git Bash on Windows):
//     interactive: -l   exec: -c <command>
//
// Passing sh-style flags (-l/-c) to cmd.exe or PowerShell makes them exit
// immediately, which surfaces to SSH clients as "shell request failed".
func makeShellCommand(shell, command string, hasCommand bool) *exec.Cmd {
	name, args := shellArgs(shell, command, hasCommand)
	return exec.Command(name, args...)
}

// shellArgs returns the executable and arguments for shell, following the
// argument conventions documented in makeShellCommand.
func shellArgs(shell, command string, hasCommand bool) (string, []string) {
	switch shellBase(shell) {
	case "cmd":
		if hasCommand {
			return shell, []string{"/c", command}
		}
		return shell, nil
	case "powershell", "pwsh":
		if hasCommand {
			return shell, []string{"-Command", command}
		}
		return shell, nil
	default:
		if hasCommand {
			return shell, []string{"-c", command}
		}
		return shell, []string{"-l"}
	}
}
