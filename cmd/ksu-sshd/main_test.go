package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestAllowListParsingAndMatching(t *testing.T) {
	al, err := parseAllowList("127.0.0.1/8, ::1/128, 192.168.100.0/24, 100.64.0.0/10, fd7a:115c:a1e0::/48")
	if err != nil {
		t.Fatalf("parseAllowList failed: %v", err)
	}

	allowed := []string{
		"127.0.0.1:43210",
		"[::1]:55555",
		"192.168.100.2:50000",
		"100.120.244.115:2222",
		"[fd7a:115c:a1e0::1]:1234",
	}
	for _, a := range allowed {
		if !al.contains(&net.TCPAddr{IP: net.ParseIP(strings.Trim(mustHost(t, a), "[]")), Port: 1234}) {
			t.Fatalf("expected %s to be allowed", a)
		}
	}

	denied := []string{
		"192.168.1.10:1234",
		"10.0.0.1:1234",
		"8.8.8.8:1234",
		"[2001:db8::1]:1234",
	}
	for _, d := range denied {
		if al.contains(&net.TCPAddr{IP: net.ParseIP(strings.Trim(mustHost(t, d), "[]")), Port: 1234}) {
			t.Fatalf("expected %s to be denied", d)
		}
	}

	if _, err := parseAllowList(""); err == nil {
		t.Fatal("expected error for empty allow list")
	}
	if _, err := parseAllowList("not-a-cidr"); err == nil {
		t.Fatal("expected error for invalid CIDR")
	}
}

func mustHost(t *testing.T, addr string) string {
	t.Helper()
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split %s: %v", addr, err)
	}
	return h
}

func TestDirectTCPIPLoopbackPolicy(t *testing.T) {
	for _, okCase := range []struct {
		host string
		port uint32
	}{
		{"127.0.0.1", 8765},
		{"localhost", 8765},
		{"::1", 8765},
		{"[::1]", 8765},
	} {
		if err := validateDirectTCPIPTarget(okCase.host, okCase.port); err != nil {
			t.Fatalf("expected %s:%d allowed, got %v", okCase.host, okCase.port, err)
		}
	}

	for _, badCase := range []struct {
		host string
		port uint32
	}{
		{"192.168.100.1", 80},
		{"100.64.0.1", 22},
		{"0.0.0.0", 8765},
		{"8.8.8.8", 443},
		{"127.0.0.1", 0},
		{"127.0.0.1", 70000},
	} {
		if err := validateDirectTCPIPTarget(badCase.host, badCase.port); err == nil {
			t.Fatalf("expected %s:%d rejected", badCase.host, badCase.port)
		}
	}
}

func TestSSHEndToEndAuthExecAndLoopbackForward(t *testing.T) {
	dir := t.TempDir()
	hostSigner, err := loadOrCreateHostKey(filepath.Join(dir, "ssh_host_ed25519_key"))
	if err != nil {
		t.Fatalf("loadOrCreateHostKey: %v", err)
	}
	// Reloading must yield the exact same host key
	hostSigner2, err := loadOrCreateHostKey(filepath.Join(dir, "ssh_host_ed25519_key"))
	if err != nil {
		t.Fatalf("reload host key: %v", err)
	}
	if ssh.FingerprintSHA256(hostSigner.PublicKey()) != ssh.FingerprintSHA256(hostSigner2.PublicKey()) {
		t.Fatal("host key fingerprint changed on reload")
	}

	// Generate authorized and unauthorized client keys
	pubOK, privOK, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen ok key: %v", err)
	}
	signerOK, _ := ssh.NewSignerFromKey(privOK)
	sshPubOK, _ := ssh.NewPublicKey(pubOK)

	_, privBad, _ := ed25519.GenerateKey(rand.Reader)
	signerBad, _ := ssh.NewSignerFromKey(privBad)

	authKeysPath := filepath.Join(dir, "authorized_keys")
	authContent := "# comment line\n\n" + string(ssh.MarshalAuthorizedKey(sshPubOK))
	if err := os.WriteFile(authKeysPath, []byte(authContent), 0o600); err != nil {
		t.Fatalf("write authorized_keys: %v", err)
	}

	sshCfg := buildServerConfig(hostSigner, authKeysPath)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveConn(c, sshCfg, "/bin/sh")
		}
	}()

	// 1. Unauthorized key must fail
	if _, err := ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{
		User:            "root",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signerBad)},
		HostKeyCallback: ssh.FixedHostKey(hostSigner.PublicKey()),
	}); err == nil {
		t.Fatal("expected unauthorized key to be rejected")
	}

	// 2. Non-root user with valid key must fail
	if _, err := ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{
		User:            "shell",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signerOK)},
		HostKeyCallback: ssh.FixedHostKey(hostSigner.PublicKey()),
	}); err == nil {
		t.Fatal("expected non-root user to be rejected")
	}

	// 3. Valid root + authorized key succeeds and executes command
	cli, err := ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{
		User:            "root",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signerOK)},
		HostKeyCallback: ssh.FixedHostKey(hostSigner.PublicKey()),
	})
	if err != nil {
		t.Fatalf("authorized ssh.Dial failed: %v", err)
	}
	defer cli.Close()

	sess, err := cli.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	out, err := sess.CombinedOutput("echo hello-scaffold")
	_ = sess.Close()
	if err != nil || strings.TrimSpace(string(out)) != "hello-scaffold" {
		t.Fatalf("exec failed: err=%v out=%q", err, string(out))
	}

	// 4. Loopback direct-tcpip forwarding works, non-loopback is rejected
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	defer echoLn.Close()
	go func() {
		c, err := echoLn.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = io.WriteString(c, "pong")
	}()

	fwdConn, err := cli.Dial("tcp", echoLn.Addr().String())
	if err != nil {
		t.Fatalf("loopback direct-tcpip dial failed: %v", err)
	}
	got, _ := io.ReadAll(fwdConn)
	_ = fwdConn.Close()
	if string(got) != "pong" {
		t.Fatalf("expected forwarded payload 'pong', got %q", string(got))
	}

	if _, err := cli.Dial("tcp", "8.8.8.8:53"); err == nil {
		t.Fatal("expected non-loopback forwarding to be prohibited")
	}
}
