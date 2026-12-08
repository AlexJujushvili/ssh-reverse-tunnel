// Package auth builds SSH client authentication and host key verification.
package auth

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"rssh/internal/config"
)

// Methods returns the ordered list of SSH authentication methods.
func Methods(cfg *config.Auth) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod

	pemData := cfg.PrivateKeyPEM
	if cfg.PrivateKeyFile != "" {
		data, err := os.ReadFile(cfg.PrivateKeyFile)
		if err != nil {
			return nil, fmt.Errorf("read private key: %w", err)
		}
		pemData = string(data)
	}
	if pemData != "" {
		passphrase := cfg.PrivateKeyPassphrase
		if cfg.PrivateKeyPassphraseFile != "" {
			data, err := os.ReadFile(cfg.PrivateKeyPassphraseFile)
			if err != nil {
				return nil, fmt.Errorf("read passphrase file: %w", err)
			}
			passphrase = strings.TrimRight(string(data), "\r\n")
		}
		signer, err := parseKey([]byte(pemData), passphrase)
		if err != nil {
			return nil, fmt.Errorf("parse private key: %w", err)
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}

	if cfg.Agent {
		method, err := agentMethod()
		if err != nil {
			if len(methods) == 0 {
				return nil, err
			}
		} else {
			methods = append(methods, method)
		}
	}

	if cfg.Password != "" {
		methods = append(methods, ssh.Password(cfg.Password))
	}
	if len(methods) == 0 {
		return nil, errors.New("no SSH authentication method configured: set password, private_key_file, or enable the SSH agent")
	}
	return methods, nil
}

func parseKey(pemData []byte, passphrase string) (ssh.Signer, error) {
	if passphrase != "" {
		return ssh.ParsePrivateKeyWithPassphrase(pemData, []byte(passphrase))
	}
	signer, err := ssh.ParsePrivateKey(pemData)
	if err != nil {
		var missing *ssh.PassphraseMissingError
		if errors.As(err, &missing) {
			return nil, errors.New("private key is encrypted but no passphrase was provided")
		}
		return nil, err
	}
	return signer, nil
}

func agentMethod() (ssh.AuthMethod, error) {
	socket := os.Getenv("SSH_AUTH_SOCK")
	if socket == "" {
		return nil, errors.New("SSH_AUTH_SOCK is not set")
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("connect to ssh-agent: %w", err)
	}
	client := agent.NewClient(conn)
	return ssh.PublicKeysCallback(client.Signers), nil
}

// HostKeyCallback builds a host key verification callback from the server config.
func HostKeyCallback(cfg *config.Server) (ssh.HostKeyCallback, error) {
	if cfg.InsecureIgnoreHostKey {
		return ssh.InsecureIgnoreHostKey(), nil
	}
	if cfg.KnownHostsFile != "" {
		callback, err := knownhosts.New(cfg.KnownHostsFile)
		if err != nil {
			return nil, fmt.Errorf("load known_hosts %s: %w", cfg.KnownHostsFile, err)
		}
		return callback, nil
	}
	if cfg.HostKeyFingerprint != "" {
		want := strings.TrimSpace(cfg.HostKeyFingerprint)
		return func(hostname string, _ net.Addr, key ssh.PublicKey) error {
			got := ssh.FingerprintSHA256(key)
			if subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
				return nil
			}
			return fmt.Errorf("host key mismatch for %s: got %s, want %s", hostname, got, want)
		}, nil
	}
	return nil, errors.New("host key verification is not configured: set server.known_hosts_file or server.host_key_fingerprint (or explicitly set server.insecure_ignore_host_key)")
}
