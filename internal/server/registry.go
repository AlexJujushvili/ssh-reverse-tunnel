package server

import (
	"bytes"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// agentRegistry tracks the currently connected agents and mirrors them
// into a text file next to the server binary (one line per agent:
// device name, source IP, exposed ports, connected-at). Under each agent
// line a commented hint line carries the ready-to-paste ssh command for
// its port, e.g. "#   ssh -p 55000 root@141.147.61.240". The file is
// rewritten on every change — connect, disconnect, port granted or
// cancelled — so watching it shows the live agent status.

// connectCommandHost is the public host used in the ssh command hint
// written under every agent line in the agents file.
const connectCommandHost = "141.147.61.240"

type agentRegistry struct {
	mu       sync.Mutex
	filePath string
	log      *slog.Logger
	agents   map[ssh.Conn]*agentEntry
}

type agentEntry struct {
	name        string
	ip          string
	ports       []string
	connectedAt time.Time
}

// sshHints returns one ready-to-paste ssh command per exposed port of
// this agent, in the order the ports were granted (duplicates and the
// unresolved port 0 are skipped).
func (e *agentEntry) sshHints() []string {
	seen := make(map[string]struct{}, len(e.ports))
	hints := make([]string, 0, len(e.ports))
	for _, addrPort := range e.ports {
		_, port, err := net.SplitHostPort(addrPort)
		if err != nil || port == "" || port == "0" {
			continue
		}
		if _, ok := seen[port]; ok {
			continue
		}
		seen[port] = struct{}{}
		hints = append(hints, fmt.Sprintf("ssh -p %s root@%s", port, connectCommandHost))
	}
	return hints
}

func newAgentRegistry(filePath string, log *slog.Logger) *agentRegistry {
	r := &agentRegistry{filePath: filePath, log: log, agents: make(map[ssh.Conn]*agentEntry)}
	r.write()
	return r
}

func connIP(conn ssh.Conn) string {
	if tcp, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		return tcp.IP.String()
	}
	host, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
	return host
}

func (r *agentRegistry) register(conn ssh.Conn) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.agents[conn] = &agentEntry{ip: connIP(conn), connectedAt: time.Now()}
	r.writeLocked()
}

func (r *agentRegistry) setName(conn ssh.Conn, name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.agents[conn]
	if !ok {
		e = &agentEntry{ip: connIP(conn), connectedAt: time.Now()}
		r.agents[conn] = e
	}
	if name != "" {
		e.name = name
	}
	r.writeLocked()
}

func (r *agentRegistry) addPort(conn ssh.Conn, addrPort string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.agents[conn]
	if !ok {
		e = &agentEntry{ip: connIP(conn), connectedAt: time.Now()}
		r.agents[conn] = e
	}
	for _, p := range e.ports {
		if p == addrPort {
			return
		}
	}
	e.ports = append(e.ports, addrPort)
	r.writeLocked()
}

func (r *agentRegistry) removePort(conn ssh.Conn, addrPort string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.agents[conn]
	if !ok {
		return
	}
	for i, p := range e.ports {
		if p == addrPort {
			e.ports = append(e.ports[:i], e.ports[i+1:]...)
			break
		}
	}
	r.writeLocked()
}

func (r *agentRegistry) remove(conn ssh.Conn) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.agents, conn)
	r.writeLocked()
}

// write rewrites the whole file from the current registry state.
// Caller must hold r.mu (or be in construction, before sharing).
func (r *agentRegistry) write() {
	if r == nil || r.filePath == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writeLocked()
}

func (r *agentRegistry) writeLocked() {
	if r.filePath == "" {
		return
	}
	entries := make([]*agentEntry, 0, len(r.agents))
	for _, e := range r.agents {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].connectedAt.Equal(entries[j].connectedAt) {
			return entries[i].connectedAt.Before(entries[j].connectedAt)
		}
		if entries[i].name != entries[j].name {
			return entries[i].name < entries[j].name
		}
		return entries[i].ip < entries[j].ip
	})

	var buf bytes.Buffer
	buf.WriteString("# active agents: name\tip\tports\tconnected\n")
	for _, e := range entries {
		name := e.name
		if name == "" {
			name = "unknown"
		}
		ports := strings.Join(e.ports, ",")
		if ports == "" {
			ports = "-"
		}
		fmt.Fprintf(&buf, "%s\t%s\t%s\t%s\n", name, e.ip, ports, e.connectedAt.Format(time.RFC3339))
		for _, hint := range e.sshHints() {
			fmt.Fprintf(&buf, "#   %s\n", hint)
		}
	}

	if dir := filepath.Dir(r.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			r.log.Warn("agents file: create dir failed", "path", r.filePath, "err", err)
			return
		}
	}
	if err := os.WriteFile(r.filePath, buf.Bytes(), 0o644); err != nil {
		r.log.Warn("agents file: write failed", "path", r.filePath, "err", err)
	}
}
