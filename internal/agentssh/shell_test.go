package agentssh

import (
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// Regression tests for "shell request failed on channel 0" on Windows:
// the embedded server used to start $SHELL//bin/sh with sh-style flags
// (-l/-c) and a creack/pty PTY, both of which fail for cmd.exe.
func TestMakeShellCommand(t *testing.T) {
	tests := []struct {
		name       string
		shell      string
		command    string
		hasCommand bool
		wantArgs   []string
	}{
		{"cmd interactive", `C:\Windows\system32\cmd.exe`, "", false,
			[]string{`C:\Windows\system32\cmd.exe`}},
		{"cmd exec", `C:\Windows\system32\cmd.exe`, "dir", true,
			[]string{`C:\Windows\system32\cmd.exe`, "/c", "dir"}},
		{"powershell interactive", "powershell.exe", "", false,
			[]string{"powershell.exe"}},
		{"powershell exec", "powershell.exe", "Get-Date", true,
			[]string{"powershell.exe", "-Command", "Get-Date"}},
		{"pwsh exec", "/usr/bin/pwsh", "Get-Date", true,
			[]string{"/usr/bin/pwsh", "-Command", "Get-Date"}},
		{"sh interactive", "/bin/sh", "", false,
			[]string{"/bin/sh", "-l"}},
		{"bash exec", "/bin/bash", "echo hi", true,
			[]string{"/bin/bash", "-c", "echo hi"}},
		{"git bash on windows exec", `C:\Program Files\Git\bin\bash.exe`, "echo hi", true,
			[]string{`C:\Program Files\Git\bin\bash.exe`, "-c", "echo hi"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := makeShellCommand(tt.shell, tt.command, tt.hasCommand).Args
			if !reflect.DeepEqual(got, tt.wantArgs) {
				t.Fatalf("makeShellCommand(%q, %q, %v).Args = %v, want %v",
					tt.shell, tt.command, tt.hasCommand, got, tt.wantArgs)
			}
		})
	}
}

func TestWithRemotePrompt(t *testing.T) {
	// Interactive cmd.exe gets the distinctive [rssh] prompt.
	got := withRemotePrompt(`C:\Windows\system32\cmd.exe`, false, []string{"A=1"})
	if len(got) != 2 || !strings.HasPrefix(got[1], "PROMPT=$E[1;32m[rssh]$E[0m") {
		t.Fatalf("cmd interactive env = %v, want PROMPT with [rssh] marker appended", got)
	}
	// Exec sessions show no prompt anyway.
	if got := withRemotePrompt("cmd.exe", true, []string{"A=1"}); len(got) != 1 {
		t.Fatalf("cmd exec env = %v, want unchanged", got)
	}
	// Other shells do not use the cmd PROMPT convention.
	if got := withRemotePrompt("/bin/sh", false, []string{"A=1"}); len(got) != 1 {
		t.Fatalf("sh env = %v, want unchanged", got)
	}
	// An explicit PROMPT from the agent's environment wins.
	env := []string{"PROMPT=$P$G"}
	if got := withRemotePrompt("cmd.exe", false, env); len(got) != 1 || got[0] != "PROMPT=$P$G" {
		t.Fatalf("custom PROMPT env = %v, want unchanged", got)
	}
}

func TestDefaultShell(t *testing.T) {
	shell := defaultShell()
	if shell == "" {
		t.Fatal("defaultShell() returned empty")
	}
	switch runtime.GOOS {
	case "windows":
		if base := shellBase(shell); base != "cmd" {
			t.Fatalf("defaultShell() on Windows = %q (base %q), want cmd.exe/ComSpec", shell, base)
		}
		if shell == "/bin/sh" {
			t.Fatal("defaultShell() on Windows returned /bin/sh, which does not exist there")
		}
	default:
		want := os.Getenv("SHELL")
		if want == "" {
			want = "/bin/sh"
		}
		if shell != want {
			t.Fatalf("defaultShell() = %q, want %q", shell, want)
		}
	}
}

func TestSFTPWorkingDir(t *testing.T) {
	dir := sftpWorkingDir()
	if runtime.GOOS == "windows" {
		want := os.Getenv("SystemDrive")
		if want == "" {
			want = "C:"
		}
		if dir != want+`\` {
			t.Fatalf("sftpWorkingDir() on Windows = %q, want %q", dir, want+`\`)
		}
	} else if dir != workingDir() {
		t.Fatalf("sftpWorkingDir() = %q, want home %q", dir, workingDir())
	}
}

func TestWorkingDir(t *testing.T) {
	dir := workingDir()
	if dir == "" || dir == "/" {
		t.Fatalf("workingDir() = %q, want a real home directory", dir)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("workingDir() = %q does not exist: %v", dir, err)
	}
	if runtime.GOOS == "windows" && strings.Contains(dir, "/") && !strings.Contains(dir, `\`) {
		// e.g. a Unix-style HOME leaked onto Windows is still valid for
		// exec only if it exists (checked above); just ensure no panic.
		t.Logf("workingDir() = %q (unix-style on windows)", dir)
	}
}
