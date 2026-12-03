package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	sshdVersion = "1.1.0"
	defaultPath = "/data/adb/ksu/bin:/data/adb/magisk:/system/bin:/system/xbin:/vendor/bin"
)

type allowList struct {
	nets []*net.IPNet
}

func parseAllowList(raw string) (*allowList, error) {
	al := &allowList{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(part)
		if err != nil {
			return nil, fmt.Errorf("invalid allow CIDR %q: %w", part, err)
		}
		al.nets = append(al.nets, ipNet)
	}
	if len(al.nets) == 0 {
		return nil, errors.New("allow list cannot be empty")
	}
	return al, nil
}

func (a *allowList) contains(remoteAddr net.Addr) bool {
	if remoteAddr == nil {
		return false
	}
	host, _, err := net.SplitHostPort(remoteAddr.String())
	if err != nil {
		host = remoteAddr.String()
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	for _, n := range a.nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func loadOrCreateHostKey(path string) (ssh.Signer, error) {
	if data, err := os.ReadFile(path); err == nil {
		return ssh.ParsePrivateKey(data)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, "ksu-sshd")
	if err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(block)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, pemBytes, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return nil, err
	}
	return ssh.NewSignerFromKey(priv)
}

func loadAuthorizedKeys(path string) ([]ssh.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var keys []ssh.PublicKey
	for len(data) > 0 {
		pub, _, _, rest, err := ssh.ParseAuthorizedKey(data)
		if err != nil {
			idx := bytes.IndexByte(data, '\n')
			if idx < 0 {
				break
			}
			data = data[idx+1:]
			continue
		}
		keys = append(keys, pub)
		data = rest
	}
	return keys, nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func validateDirectTCPIPTarget(destAddr string, destPort uint32) error {
	if !isLoopbackHost(destAddr) || destPort == 0 || destPort > 65535 {
		return errors.New("forwarding restricted to loopback")
	}
	return nil
}

type directTCPIPReq struct {
	DestAddr   string
	DestPort   uint32
	OriginAddr string
	OriginPort uint32
}

func handleDirectTCPIP(newChannel ssh.NewChannel) {
	var req directTCPIPReq
	if err := ssh.Unmarshal(newChannel.ExtraData(), &req); err != nil {
		_ = newChannel.Reject(ssh.Prohibited, "invalid direct-tcpip payload")
		return
	}
	if err := validateDirectTCPIPTarget(req.DestAddr, req.DestPort); err != nil {
		_ = newChannel.Reject(ssh.Prohibited, err.Error())
		return
	}
	target := net.JoinHostPort(req.DestAddr, fmt.Sprintf("%d", req.DestPort))
	dst, err := net.DialTimeout("tcp", target, 5*time.Second)
	if err != nil {
		_ = newChannel.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	ch, reqs, err := newChannel.Accept()
	if err != nil {
		_ = dst.Close()
		return
	}
	go ssh.DiscardRequests(reqs)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(dst, ch)
		if tc, ok := dst.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(ch, dst)
		_ = ch.CloseWrite()
	}()
	wg.Wait()
	_ = dst.Close()
	_ = ch.Close()
}

func sendExitStatus(ch ssh.Channel, code int) {
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(code))
	_, _ = ch.SendRequest("exit-status", false, buf[:])
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 1
}

func baseEnv(extra []string) []string {
	env := []string{
		"PATH=" + defaultPath,
		"HOME=/data/adb",
		"USER=root",
		"LOGNAME=root",
		"TERM=xterm-256color",
		"TZ=Asia/Shanghai",
	}
	for _, kv := range extra {
		if strings.HasPrefix(kv, "LANG=") || strings.HasPrefix(kv, "LC_") || strings.HasPrefix(kv, "TERM=") {
			env = append(env, kv)
		}
	}
	return env
}

func runCommand(ch ssh.Channel, shell string, command string, extraEnv []string) {
	defer ch.Close()
	var cmd *exec.Cmd
	if command == "" {
		cmd = exec.Command(shell)
	} else {
		cmd = exec.Command(shell, "-c", command)
	}
	if st, err := os.Stat("/data/adb"); err == nil && st.IsDir() {
		cmd.Dir = "/data/adb"
	}
	cmd.Env = baseEnv(extraEnv)
	cmd.Stdout = ch
	cmd.Stderr = ch.Stderr()

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		_, _ = fmt.Fprintf(ch.Stderr(), "stdin pipe error: %v\n", err)
		sendExitStatus(ch, 1)
		return
	}
	if err := cmd.Start(); err != nil {
		_, _ = fmt.Fprintf(ch.Stderr(), "start error: %v\n", err)
		sendExitStatus(ch, 127)
		return
	}

	go func() {
		_, _ = io.Copy(stdinPipe, ch)
		_ = stdinPipe.Close()
	}()

	err = cmd.Wait()
	sendExitStatus(ch, exitCodeOf(err))
}

func handleSession(newChannel ssh.NewChannel, shell string) {
	ch, requests, err := newChannel.Accept()
	if err != nil {
		return
	}
	var extraEnv []string
	started := false

	for req := range requests {
		switch req.Type {
		case "env":
			var kv struct {
				Name  string
				Value string
			}
			if ssh.Unmarshal(req.Payload, &kv) == nil && kv.Name != "" {
				extraEnv = append(extraEnv, kv.Name+"="+kv.Value)
			}
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
		case "exec":
			if started {
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				continue
			}
			var payload struct{ Command string }
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				continue
			}
			started = true
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
			go runCommand(ch, shell, payload.Command, extraEnv)
		case "shell":
			if started {
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				continue
			}
			started = true
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
			go runCommand(ch, shell, "", extraEnv)
		case "subsystem":
			var payload struct{ Name string }
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil || payload.Name != "sftp" || started {
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				continue
			}
			started = true
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
			go func() {
				defer ch.Close()
				srv, err := sftp.NewServer(ch)
				if err != nil {
					log.Printf("sftp init failed: %v", err)
					return
				}
				if err := srv.Serve(); err != nil && !errors.Is(err, io.EOF) {
					log.Printf("sftp serve ended: %v", err)
					_ = srv.Close()
					sendExitStatus(ch, 1)
					return
				}
				_ = srv.Close()
				sendExitStatus(ch, 0)
			}()
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
	if !started {
		_ = ch.Close()
	}
}

func buildServerConfig(signer ssh.Signer, authKeysPath string) *ssh.ServerConfig {
	cfg := &ssh.ServerConfig{
		MaxAuthTries: 3,
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() != "root" {
				return nil, fmt.Errorf("user %q denied", conn.User())
			}
			keys, err := loadAuthorizedKeys(authKeysPath)
			if err != nil || len(keys) == 0 {
				return nil, errors.New("no authorized keys configured")
			}
			target := key.Marshal()
			for _, k := range keys {
				if bytes.Equal(target, k.Marshal()) {
					return &ssh.Permissions{
						Extensions: map[string]string{
							"pubkey-fp": ssh.FingerprintSHA256(key),
						},
					}, nil
				}
			}
			return nil, errors.New("public key not authorized")
		},
	}
	cfg.AddHostKey(signer)
	return cfg
}

func serveConn(c net.Conn, sshCfg *ssh.ServerConfig, shellPath string) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	sConn, chans, reqs, err := ssh.NewServerConn(c, sshCfg)
	if err != nil {
		log.Printf("handshake failed from %s: %v", c.RemoteAddr(), err)
		return
	}
	_ = c.SetDeadline(time.Time{})
	defer sConn.Close()
	log.Printf("authenticated %s from %s (%s)", sConn.User(), sConn.RemoteAddr(), sConn.Permissions.Extensions["pubkey-fp"])

	go ssh.DiscardRequests(reqs)
	for newChannel := range chans {
		switch newChannel.ChannelType() {
		case "session":
			go handleSession(newChannel, shellPath)
		case "direct-tcpip":
			go handleDirectTCPIP(newChannel)
		default:
			_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported channel type")
		}
	}
}

func main() {
	listenAddr := flag.String("listen", ":2222", "listen address")
	dataDir := flag.String("data-dir", "/data/adb/android_agent/ssh", "directory for host key and authorized_keys")
	allowRaw := flag.String("allow", "127.0.0.1/8,::1/128,192.168.100.0/24,100.64.0.0/10,fd7a:115c:a1e0::/48", "comma-separated allowed client CIDRs")
	shellPath := flag.String("shell", "/system/bin/sh", "shell binary path")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("ksu-sshd %s\n", sshdVersion)
		return
	}

	allow, err := parseAllowList(*allowRaw)
	if err != nil {
		log.Fatalf("allow list error: %v", err)
	}

	hostKeyPath := filepath.Join(*dataDir, "ssh_host_ed25519_key")
	authKeysPath := filepath.Join(*dataDir, "authorized_keys")

	signer, err := loadOrCreateHostKey(hostKeyPath)
	if err != nil {
		log.Fatalf("host key error: %v", err)
	}

	sshCfg := buildServerConfig(signer, authKeysPath)

	ln, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		log.Fatalf("listen %s failed: %v", *listenAddr, err)
	}
	log.Printf("ksu-sshd %s listening on %s (shell=%s, data=%s, allow=%s)", sshdVersion, ln.Addr(), *shellPath, *dataDir, *allowRaw)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Printf("shutting down ksu-sshd")
		_ = ln.Close()
	}()

	for {
		rawConn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			log.Printf("accept error: %v", err)
			continue
		}
		if !allow.contains(rawConn.RemoteAddr()) {
			log.Printf("rejected non-allowlisted client %s", rawConn.RemoteAddr())
			_ = rawConn.Close()
			continue
		}
		go serveConn(rawConn, sshCfg, *shellPath)
	}
}
