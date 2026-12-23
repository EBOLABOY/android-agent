package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	defaultConscryptLibSSL = "/apex/com.android.conscrypt/lib64/libssl.so"
	defaultECaptureBin     = "/data/adb/modules/android_agent/bin/ecapture"
)

// NetCaptureOptions configures an on-demand, time-bounded eBPF TLS plaintext capture.
type NetCaptureOptions struct {
	Package         string
	DurationSec     int
	LibSSL          string
	MaxEvents       int
	Redact          bool
	LaunchOnDisplay int // -1 = do not launch; >=0 = launch Package on this display after probes attach
}

// CapturedHTTPEvent is a compact, AI-friendly parsed HTTP/HTTPS request or response summary.
type CapturedHTTPEvent struct {
	Timestamp   string            `json:"timestamp,omitempty"`
	PID         int               `json:"pid,omitempty"`
	Comm        string            `json:"comm,omitempty"`
	Direction   string            `json:"direction"` // "REQ" or "RESP"
	Method      string            `json:"method,omitempty"`
	Host        string            `json:"host,omitempty"`
	Path        string            `json:"path,omitempty"`
	Status      string            `json:"status,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	BodyPreview string            `json:"body_preview,omitempty"`
	Bytes       int               `json:"bytes,omitempty"`
}

// NetCaptureResult summarizes one on-demand eBPF capture window.
type NetCaptureResult struct {
	Package    string              `json:"package,omitempty"`
	UID        int                 `json:"uid,omitempty"`
	LibSSL     string              `json:"libssl"`
	DurationMs int64               `json:"duration_ms"`
	Redacted   bool                `json:"redacted"`
	EventCount int                 `json:"event_count"`
	Events     []CapturedHTTPEvent `json:"events"`
	Notice     string              `json:"notice,omitempty"`
}

var deniedNetCapPackages = map[string]bool{
	"com.android.bankabc":                true,
	"com.tencent.tmgp.sgame":             true,
	"com.eg.android.AlipayGphone":        true,
	"com.unionpay":                       true,
	"com.chinamworld.main":               true,
	"com.icbc":                           true,
	"com.cmbchina.ccd.pluto.cmbActivity": true,
}

func isDeniedNetCapPackage(pkg string) bool {
	return deniedNetCapPackages[strings.ToLower(strings.TrimSpace(pkg))] || deniedNetCapPackages[strings.TrimSpace(pkg)]
}

func parsePackageUIDFromList(listContent, pkg string) (int, bool) {
	for _, line := range strings.Split(listContent, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == pkg {
			if uid, err := strconv.Atoi(fields[1]); err == nil && uid > 0 {
				return uid, true
			}
		}
	}
	return 0, false
}

var dumpsysUIDRe = regexp.MustCompile(`(?:userId|appId)=(\d+)`)

func (b *ShellBackend) resolvePackageUID(ctx context.Context, pkg string) (int, error) {
	if raw, err := os.ReadFile("/data/system/packages.list"); err == nil {
		if uid, ok := parsePackageUIDFromList(string(raw), pkg); ok {
			return uid, nil
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "/system/bin/dumpsys", "package", pkg).Output()
	if err != nil {
		return 0, fmt.Errorf("resolve uid for %s: %w", pkg, err)
	}
	if m := dumpsysUIDRe.FindSubmatch(out); len(m) == 2 {
		if uid, err := strconv.Atoi(string(m[1])); err == nil && uid > 0 {
			return uid, nil
		}
	}
	return 0, fmt.Errorf("package %q UID not found", pkg)
}

func findECaptureBinary() string {
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "ecapture")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	if st, err := os.Stat(defaultECaptureBin); err == nil && !st.IsDir() {
		return defaultECaptureBin
	}
	return ""
}

var (
	ecEventHdrRe   = regexp.MustCompile(`\[log_type=event[^\]]*\]\s+\[([^\]]+)\]\s+PID:(\d+)\s+TID:\d+\s+Comm:(\S+)\s+FD:\d+\s+(WRITE|READ)\s+\((\d+)\s+bytes\):`)
	httpReqLineRe  = regexp.MustCompile(`^(GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\s+(\S+)\s+HTTP/\d`)
	httpRespLineRe = regexp.MustCompile(`^HTTP/\d(?:\.\d)?\s+(\d{3}[^\r\n]*)`)
	sensitiveQuery = regexp.MustCompile(`(?i)([?&](?:token|access_token|refresh_token|auth|api_?key|key|secret|password|passwd|pwd|cookie|session|sid|sig|sign)=)([^&\s]+)`)
)

func isSensitiveHeader(name string) bool {
	h := strings.ToLower(strings.TrimSpace(name))
	switch h {
	case "authorization", "proxy-authorization", "cookie", "set-cookie",
		"x-api-key", "x-auth-token", "x-access-token", "x-csrf-token", "x-xsrf-token",
		"x-token", "token", "session", "session-id", "x-session-id", "sec-websocket-key":
		return true
	}
	return strings.Contains(h, "token") || strings.Contains(h, "auth") || strings.Contains(h, "cookie") || strings.Contains(h, "secret")
}

func redactURLPath(p string) string {
	return sensitiveQuery.ReplaceAllString(p, "${1}[REDACTED]")
}

func isBinaryContentType(ct string) bool {
	l := strings.ToLower(ct)
	for _, prefix := range []string{"image/", "audio/", "video/", "font/", "application/octet-stream", "application/zip", "application/gzip", "application/protobuf"} {
		if strings.Contains(l, prefix) {
			return true
		}
	}
	return false
}

func parseECaptureTextEvents(raw string, maxEvents int, redact bool) []CapturedHTTPEvent {
	if maxEvents <= 0 {
		maxEvents = 40
	}

	type rawBlock struct {
		ts        string
		pid       int
		comm      string
		direction string
		bytes     int
		lines     []string
	}

	var blocks []rawBlock
	var cur *rawBlock
	const eventPrefix = "[log_type=event "

	for _, line := range strings.Split(raw, "\n") {
		if m := ecEventHdrRe.FindStringSubmatch(line); len(m) == 6 {
			if cur != nil {
				blocks = append(blocks, *cur)
			}
			pid, _ := strconv.Atoi(m[2])
			sz, _ := strconv.Atoi(m[5])
			cur = &rawBlock{
				ts:        m[1],
				pid:       pid,
				comm:      m[3],
				direction: m[4],
				bytes:     sz,
			}
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(line, "[log_type=log ") {
			blocks = append(blocks, *cur)
			cur = nil
			continue
		}
		if strings.HasPrefix(line, eventPrefix) {
			if idx := strings.Index(line, "] "); idx >= 0 {
				content := line[idx+2:]
				content = strings.TrimSuffix(content, `\x0d`)
				content = strings.TrimSuffix(content, "\r")
				cur.lines = append(cur.lines, content)
			}
		}
	}
	if cur != nil {
		blocks = append(blocks, *cur)
	}

	var events []CapturedHTTPEvent
	for _, blk := range blocks {
		if len(events) >= maxEvents {
			break
		}
		if len(blk.lines) == 0 {
			continue
		}
		first := strings.TrimSpace(blk.lines[0])
		ev := CapturedHTTPEvent{
			Timestamp: blk.ts,
			PID:       blk.pid,
			Comm:      blk.comm,
			Bytes:     blk.bytes,
		}
		if m := httpReqLineRe.FindStringSubmatch(first); len(m) == 3 {
			ev.Direction = "REQ"
			ev.Method = m[1]
			ev.Path = m[2]
			if redact {
				ev.Path = redactURLPath(ev.Path)
			}
		} else if m := httpRespLineRe.FindStringSubmatch(first); len(m) == 2 {
			ev.Direction = "RESP"
			ev.Status = strings.TrimSpace(m[1])
		} else {
			// Skip HTTP/2 binary frames or continuation chunks without an HTTP start line
			continue
		}

		headers := make(map[string]string)
		bodyStart := len(blk.lines)
		for i := 1; i < len(blk.lines); i++ {
			l := blk.lines[i]
			if strings.TrimSpace(l) == "" {
				bodyStart = i + 1
				break
			}
			colon := strings.IndexByte(l, ':')
			if colon <= 0 {
				continue
			}
			hk := strings.TrimSpace(l[:colon])
			hv := strings.TrimSpace(l[colon+1:])
			lk := strings.ToLower(hk)
			if lk == "host" {
				ev.Host = hv
				continue
			}
			if lk == "content-type" {
				ev.ContentType = hv
				continue
			}
			if redact && isSensitiveHeader(hk) {
				headers[hk] = "[REDACTED]"
				continue
			}
			// Keep key diagnostic headers without exploding token count
			switch lk {
			case "user-agent", "accept", "origin", "referer", "location", "content-encoding", "server", "x-request-id":
				if redact && lk == "referer" {
					hv = redactURLPath(hv)
				}
				headers[hk] = truncateRunes(hv, 120)
			default:
				if strings.HasPrefix(lk, "x-") && len(headers) < 12 {
					headers[hk] = truncateRunes(hv, 80)
				}
			}
		}
		if len(headers) > 0 {
			ev.Headers = headers
		}
		if bodyStart < len(blk.lines) {
			if isBinaryContentType(ev.ContentType) {
				ev.BodyPreview = "[binary body omitted]"
			} else {
				body := strings.TrimSpace(strings.Join(blk.lines[bodyStart:], "\n"))
				if body != "" {
					if redact {
						body = RedactSensitiveText(body)
					}
					ev.BodyPreview = truncateRunes(body, 600)
				}
			}
		}
		events = append(events, ev)
	}
	return events
}

// NetCapture runs a time-bounded, on-demand eCapture eBPF BoringSSL plaintext capture
// filtered to a single target package UID (zero CA certificate, zero MITM proxy).
func (b *ShellBackend) NetCapture(ctx context.Context, opts NetCaptureOptions, isBlocked func() (bool, string)) (*NetCaptureResult, error) {
	pkg := strings.TrimSpace(opts.Package)
	if pkg != "" {
		if !stopPkgRe.MatchString(pkg) {
			return nil, fmt.Errorf("invalid package name %q", pkg)
		}
		if isDeniedNetCapPackage(pkg) {
			return nil, fmt.Errorf("refusing to capture protected banking/anti-cheat package %q", pkg)
		}
	}

	bin := findECaptureBinary()
	if bin == "" {
		return nil, errors.New("ecapture binary not installed at /data/adb/modules/android_agent/bin/ecapture")
	}

	durSec := opts.DurationSec
	if durSec <= 0 {
		durSec = 8
	} else if durSec > 30 {
		durSec = 30
	}
	libssl := strings.TrimSpace(opts.LibSSL)
	if libssl == "" {
		libssl = defaultConscryptLibSSL
	}
	maxEvents := opts.MaxEvents
	if maxEvents <= 0 {
		maxEvents = 40
	} else if maxEvents > 120 {
		maxEvents = 120
	}

	var uid int
	if pkg != "" {
		resolved, err := b.resolvePackageUID(ctx, pkg)
		if err != nil {
			return nil, err
		}
		uid = resolved
	}

	args := []string{"tls", "-m", "text", "--text-source", "hook", "-b", "2", "--libssl", libssl}
	if uid > 0 {
		args = append(args, "-u", strconv.Itoa(uid))
	}

	start := time.Now()
	capCtx, cancel := context.WithTimeout(ctx, time.Duration(durSec+4)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(capCtx, bin, args...)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start ecapture: %w", err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	stopECapture := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGINT)
		}
		select {
		case <-waitDone:
		case <-time.After(1500 * time.Millisecond):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-waitDone
		}
	}

	// Wait briefly for eBPF uprobes to attach (~1.5s), then optionally launch target app
	launched := false
	deadline := time.Now().Add(time.Duration(durSec) * time.Second)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	var guardErr error
	for time.Now().Before(deadline) {
		if isBlocked != nil {
			if blocked, reason := isBlocked(); blocked {
				guardErr = errors.New(reason)
				break
			}
		}
		if !launched && pkg != "" && opts.LaunchOnDisplay >= 0 && time.Since(start) >= 1500*time.Millisecond {
			launched = true
			_ = b.LaunchAppOnDisplay(ctx, pkg, opts.LaunchOnDisplay)
		}
		select {
		case <-ctx.Done():
			stopECapture()
			return nil, ctx.Err()
		case <-waitDone:
			// Exited early
			goto finished
		case <-ticker.C:
		}
	}
	stopECapture()

finished:
	if guardErr != nil {
		return nil, guardErr
	}

	rawOut := outBuf.String()
	events := parseECaptureTextEvents(rawOut, maxEvents, opts.Redact)
	if events == nil {
		events = []CapturedHTTPEvent{}
	}
	notice := ""
	if len(events) == 0 {
		notice = "no HTTP/1.x plaintext events captured on " + libssl + " (app may use HTTP/2, QUIC/Cronet, or a bundled libssl; try specifying custom libssl path or using CDP for WebViews)"
	}

	return &NetCaptureResult{
		Package:    pkg,
		UID:        uid,
		LibSSL:     libssl,
		DurationMs: time.Since(start).Milliseconds(),
		Redacted:   opts.Redact,
		EventCount: len(events),
		Events:     events,
		Notice:     notice,
	}, nil
}
