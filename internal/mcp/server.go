package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"android-agent/internal/backend"
	"android-agent/internal/cdp"
	"android-agent/internal/config"
	"android-agent/internal/guard"
	"android-agent/internal/imgutil"
)

const (
	ServerName          = "android-scaffold"
	ServerVersion       = "1.4.2"
	DefaultProtoVersion = "2025-03-26"
	mcpSessionTTL       = 2 * time.Hour

	mcpServerInstructions = `Headless Android remote-control scaffold (31 low-level primitives, zero on-device AI).
Follow this tiered strategy for maximum speed and lowest risk:
1. Check phone_status first (includes zero-fork sysfs battery/screen/orientation state, virtual_display state, and guard status). If guard.state != "active", stop immediately and do not force-stop or bypass guarded apps.
2. Zero-disturbance background execution: call phone_vdisplay_create() to spin up a hidden offscreen VirtualDisplay (returns display_id), then pass display_id to phone_launch_app / phone_open_deeplink / phone_screenshot / phone_tap / phone_swipe / phone_input_text / phone_keyevent so the user's main screen (display 0) stays untouched (even when locked/off). Call phone_vdisplay_destroy() when finished.
3. Browser/WebView pages (Edge, Bing, JD, etc.): prefer cdp_list_sockets -> cdp_list_targets -> cdp_command (~20ms direct DOM control, zero screenshots).
4. Native Android UI on main screen: prefer phone_ui_tree (<50ms) + phone_tap_node / phone_scroll_node / phone_tap_and_type. Use phone_screenshot(annotate=true) when visual layout or unlabeled icons are needed (numbered [id] boxes map directly to phone_tap_node), and crop=[x1,y1,x2,y2] for fine details.
5. Synchronization & API inspection: use phone_wait_for(text/gone_text/package/ui_changed) instead of blind sleeps; use phone_net_capture(package, duration_sec, launch_on_display) for on-demand, zero-CA eBPF BoringSSL plaintext HTTP inspection (auth headers/tokens are redacted by default).
6. Safety & privacy: phone_notifications_list and phone_net_capture redact sensitive credentials/OTPs by default. Never attempt to bypass CAPTCHAs, biometric prompts, or security verifications—hand back to the user.`
)

type Server struct {
	cfg     *config.Config
	backend backend.DeviceBackend
	guard   *guard.Guard
	cdp     *cdp.Client
	started time.Time
	logger  func(format string, args ...any)

	handler http.Handler

	cfgMu    sync.RWMutex
	sessMu   sync.RWMutex
	sessions map[string]time.Time

	shotMu   sync.RWMutex
	lastShot map[int]screenshotMeta

	srvMu      sync.Mutex
	listener   net.Listener
	httpServer *http.Server
	listening  bool
	actualAddr string
	closed     bool

	sseMu      sync.Mutex
	sseCancels map[int]context.CancelFunc
	nextSSEID  int
}

type screenshotMeta struct {
	origWidth  int
	origHeight int
	cropX      int
	cropY      int
	cropWidth  int
	cropHeight int
	width      int
	height     int
	capturedAt time.Time
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func NewServer(cfg *config.Config, be backend.DeviceBackend, g *guard.Guard, cdpClient *cdp.Client, logger func(string, ...any)) *Server {
	if logger == nil {
		logger = func(string, ...any) {}
	}
	s := &Server{
		cfg:        cfg,
		backend:    be,
		guard:      g,
		cdp:        cdpClient,
		started:    time.Now(),
		logger:     logger,
		sessions:   make(map[string]time.Time),
		lastShot:   make(map[int]screenshotMeta),
		sseCancels: make(map[int]context.CancelFunc),
	}

	apiMux := http.NewServeMux()
	apiMux.HandleFunc("/mcp", s.handleMCP)
	apiMux.HandleFunc("/health", s.handleStatus)
	apiMux.HandleFunc("/api/v1/status", s.handleStatus)
	apiMux.HandleFunc("/api/v1/pause", s.handlePause)
	apiMux.HandleFunc("/api/v1/resume", s.handleResume)

	s.handler = s.originHostMiddleware(s.authMiddleware(apiMux))
	return s
}

// Start binds the TCP listener and begins serving HTTP requests.
func (s *Server) Start() error {
	s.srvMu.Lock()
	defer s.srvMu.Unlock()
	if s.closed {
		return errors.New("server is permanently closed")
	}
	if s.listening {
		return nil
	}
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.cfg.ListenAddr, err)
	}
	hs := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	s.listener = ln
	s.httpServer = hs
	s.listening = true
	s.actualAddr = ln.Addr().String()

	go func(h *http.Server, l net.Listener) {
		if err := h.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger("http serve ended: %v", err)
		}
	}(hs, ln)

	s.logger("mcp scaffold listening on %s", s.actualAddr)
	return nil
}

// StopForGuard completely closes the TCP listener and terminates active SSE streams
// while a guarded app is active.
func (s *Server) StopForGuard(reason string) {
	if s.backend != nil {
		s.backend.StopMicroKernel(reason)
	}
	s.cancelAllSSE()
	s.srvMu.Lock()
	hs := s.httpServer
	ln := s.listener
	wasListening := s.listening
	s.listening = false
	s.httpServer = nil
	s.listener = nil
	s.srvMu.Unlock()

	if !wasListening {
		return
	}
	s.logger("mcp scaffold stopping listener for guard (%s)", reason)
	if hs != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = hs.Shutdown(ctx)
		cancel()
		_ = hs.Close()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

// StartAfterGuard re-binds the TCP listener after the guarded app leaves.
func (s *Server) StartAfterGuard() {
	if err := s.Start(); err != nil {
		s.logger("mcp scaffold failed to restart after guard: %v", err)
	}
}

func (s *Server) IsListening() bool {
	s.srvMu.Lock()
	defer s.srvMu.Unlock()
	return s.listening
}

func (s *Server) Addr() string {
	s.srvMu.Lock()
	defer s.srvMu.Unlock()
	return s.actualAddr
}

// Close permanently shuts down the server.
func (s *Server) Close() {
	if s.backend != nil {
		s.backend.StopMicroKernel("server shutdown")
	}
	s.cancelAllSSE()
	s.srvMu.Lock()
	s.closed = true
	hs := s.httpServer
	ln := s.listener
	s.listening = false
	s.httpServer = nil
	s.listener = nil
	s.srvMu.Unlock()

	if hs != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = hs.Shutdown(ctx)
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

func (s *Server) cancelAllSSE() {
	s.sseMu.Lock()
	cancels := s.sseCancels
	s.sseCancels = make(map[int]context.CancelFunc)
	s.sseMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func stripHostPort(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if hostport == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.ToLower(strings.Trim(h, "[]"))
	}
	return strings.ToLower(strings.Trim(hostport, "[]"))
}

func isLoopbackHost(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func normalizeAuthority(scheme, hostport string) (string, bool) {
	hostport = strings.TrimSpace(hostport)
	if hostport == "" {
		return "", false
	}
	var host, port string
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		host = strings.ToLower(strings.Trim(h, "[]"))
		port = strings.TrimSpace(p)
	} else {
		if strings.HasPrefix(hostport, "[") {
			if !strings.HasSuffix(hostport, "]") {
				return "", false
			}
			host = strings.ToLower(strings.Trim(hostport, "[]"))
		} else if strings.Contains(hostport, ":") {
			return "", false
		} else {
			host = strings.ToLower(hostport)
		}
	}
	if host == "" {
		return "", false
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return net.JoinHostPort(host, port), true
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]", true
	}
	return host, true
}

func (s *Server) boundHost() string {
	s.srvMu.Lock()
	actual := s.actualAddr
	s.srvMu.Unlock()
	if h := stripHostPort(actual); h != "" && h != "0.0.0.0" && h != "::" {
		return h
	}
	s.cfgMu.RLock()
	listenAddr := ""
	if s.cfg != nil {
		listenAddr = s.cfg.ListenAddr
	}
	s.cfgMu.RUnlock()
	if h := stripHostPort(listenAddr); h != "" && h != "0.0.0.0" && h != "::" {
		return h
	}
	return ""
}

func isAllowedHostHeader(hostHeader, boundHost string) bool {
	if strings.TrimSpace(hostHeader) == "" {
		return false
	}
	h := stripHostPort(hostHeader)
	if h == "" {
		return false
	}
	if isLoopbackHost(h) {
		return true
	}
	if boundHost != "" && strings.EqualFold(h, boundHost) {
		return true
	}
	return false
}

func isAllowedOriginHeader(originHeader, reqHostHeader string, isTLS bool) bool {
	originHeader = strings.TrimSpace(originHeader)
	if originHeader == "" {
		return true
	}
	reqHostHeader = strings.TrimSpace(reqHostHeader)
	if reqHostHeader == "" {
		return false
	}
	u, err := url.Parse(originHeader)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	expectedScheme := "http"
	if isTLS {
		expectedScheme = "https"
	}
	if !strings.EqualFold(u.Scheme, expectedScheme) {
		return false
	}
	originAuth, ok1 := normalizeAuthority(expectedScheme, u.Host)
	reqAuth, ok2 := normalizeAuthority(expectedScheme, reqHostHeader)
	if !ok1 || !ok2 {
		return false
	}
	return strings.EqualFold(originAuth, reqAuth)
}

// originHostMiddleware mitigates DNS Rebinding and cross-origin browser requests.
func (s *Server) originHostMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isAllowedHostHeader(r.Host, s.boundHost()) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden Host header (DNS rebinding protection)",
			})
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !isAllowedOriginHeader(origin, r.Host, r.TLS != nil) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "forbidden Origin header",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) getBearerToken() string {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	if s.cfg == nil {
		return ""
	}
	return s.cfg.BearerToken
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error": "missing or malformed Authorization Bearer token",
			})
			return
		}
		got := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		expected := s.getBearerToken()
		gotDigest := sha256.Sum256([]byte(got))
		expDigest := sha256.Sum256([]byte(expected))
		if expected == "" || subtle.ConstantTimeCompare(gotDigest[:], expDigest[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error": "invalid Authorization Bearer token",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) buildStatus(ctx context.Context) map[string]any {
	resp := map[string]any{
		"server":              ServerName,
		"version":             ServerVersion,
		"mode":                "headless_scaffold",
		"backend":             s.backend.Name(),
		"microkernel_running": s.backend.MicroKernelRunning(),
		"touch":               s.backend.TouchStatus(),
		"uptime_sec":          int64(time.Since(s.started).Seconds()),
		"listen_addr":         s.cfg.ListenAddr,
		"device":              s.backend.DeviceState(ctx),
		"virtual_display":     s.backend.VirtualDisplayStatus(),
		"guard":               s.guard.Status(),
		"cdp":                 s.cdp.Probe(ctx),
		"default_shot":        map[string]int{"width": s.cfg.ScreenshotWidth, "jpeg_quality": s.cfg.ScreenshotJPEGQuality},
	}
	if blocked, _ := s.guard.IsActionBlocked(); !blocked {
		if scr, err := s.backend.ScreenInfo(ctx); err == nil {
			resp["screen"] = scr
		}
	}
	return resp
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.buildStatus(r.Context()))
}

func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body)
	st := s.guard.PauseManual(body.Reason)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "guard": st})
}

func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	st := s.guard.ResumeManual()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "guard": st})
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.handleMCPPost(w, r)
	case http.MethodGet:
		s.handleMCPGetSSE(w, r)
	case http.MethodDelete:
		sid := r.Header.Get("Mcp-Session-Id")
		if sid != "" {
			s.sessMu.Lock()
			delete(s.sessions, sid)
			s.sessMu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "POST, GET, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) evictExpiredSessionsLocked(now time.Time) {
	cutoff := now.Add(-mcpSessionTTL)
	for sid, lastSeen := range s.sessions {
		if lastSeen.Before(cutoff) {
			delete(s.sessions, sid)
		}
	}
}

func (s *Server) validateSession(sid string) bool {
	now := time.Now()
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	s.evictExpiredSessionsLocked(now)
	lastSeen, exists := s.sessions[sid]
	if !exists || now.Sub(lastSeen) > mcpSessionTTL {
		delete(s.sessions, sid)
		return false
	}
	s.sessions[sid] = now
	return true
}

func (s *Server) handleMCPGetSSE(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if reqSessionID := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); reqSessionID != "" && !s.validateSession(reqSessionID) {
		writeJSON(w, http.StatusNotFound, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32001, Message: "unknown or expired Mcp-Session-Id"},
		})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, ": connected\n\n")
	flusher.Flush()

	ctx, cancel := context.WithCancel(r.Context())
	s.sseMu.Lock()
	s.nextSSEID++
	id := s.nextSSEID
	s.sseCancels[id] = cancel
	s.sseMu.Unlock()
	defer func() {
		cancel()
		s.sseMu.Lock()
		delete(s.sseCancels, id)
		s.sseMu.Unlock()
	}()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleMCPPost(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "failed to read request body"},
		})
		return
	}
	trimmed := bytesTrimSpace(body)
	if len(trimmed) == 0 {
		writeJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "empty body"},
		})
		return
	}

	reqSessionID := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))

	if trimmed[0] == '[' {
		var batch []rpcRequest
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			writeJSON(w, http.StatusBadRequest, rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "invalid JSON batch"},
			})
			return
		}
		if len(batch) == 0 {
			writeJSON(w, http.StatusBadRequest, rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32600, Message: "empty JSON-RPC batch"},
			})
			return
		}
		if reqSessionID != "" {
			needsSession := false
			for _, req := range batch {
				if req.Method != "initialize" {
					needsSession = true
					break
				}
			}
			if needsSession && !s.validateSession(reqSessionID) {
				writeJSON(w, http.StatusNotFound, rpcResponse{
					JSONRPC: "2.0",
					Error:   &rpcError{Code: -32001, Message: "unknown or expired Mcp-Session-Id"},
				})
				return
			}
		}
		var responses []rpcResponse
		var newSessionID string
		for _, req := range batch {
			resp, sid := s.dispatchRPC(r.Context(), req)
			if sid != "" {
				newSessionID = sid
			}
			if resp != nil {
				responses = append(responses, *resp)
			}
		}
		if newSessionID != "" {
			w.Header().Set("Mcp-Session-Id", newSessionID)
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("MCP-Protocol-Version", DefaultProtoVersion)
		writeJSON(w, http.StatusOK, responses)
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "invalid JSON-RPC request"},
		})
		return
	}

	if req.Method != "initialize" && reqSessionID != "" {
		if !s.validateSession(reqSessionID) {
			writeJSON(w, http.StatusNotFound, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32001, Message: "unknown or expired Mcp-Session-Id"},
			})
			return
		}
	}

	resp, newSessionID := s.dispatchRPC(r.Context(), req)
	if newSessionID != "" {
		w.Header().Set("Mcp-Session-Id", newSessionID)
	}
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("MCP-Protocol-Version", DefaultProtoVersion)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) dispatchRPC(ctx context.Context, req rpcRequest) (*rpcResponse, string) {
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		protoVer := DefaultProtoVersion
		if params.ProtocolVersion != "" {
			protoVer = params.ProtocolVersion
		}
		sid := newSessionID()
		now := time.Now()
		s.sessMu.Lock()
		s.evictExpiredSessionsLocked(now)
		s.sessions[sid] = now
		s.sessMu.Unlock()
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": protoVer,
				"capabilities": map[string]any{
					"tools": map[string]any{"listChanged": false},
				},
				"serverInfo": map[string]any{
					"name":    ServerName,
					"version": ServerVersion,
				},
				"instructions": mcpServerInstructions,
			},
		}, sid

	case "notifications/initialized", "notifications/cancelled":
		return nil, ""

	case "ping":
		if isNotification {
			return nil, ""
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}, ""

	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": toolDefinitions(),
			},
		}, ""

	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid tools/call params"},
			}, ""
		}
		result := s.callTool(ctx, params.Name, params.Arguments)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  result,
		}, ""

	default:
		if isNotification {
			return nil, ""
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}, ""
	}
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) map[string]any {
	if args == nil {
		args = map[string]any{}
	}

	// Control / read-only guard tools remain accessible during manual pause
	switch name {
	case "phone_status":
		return textJSONResult(s.buildStatus(ctx), false)
	case "agent_pause":
		st := s.guard.PauseManual(getString(args, "reason", ""))
		return textJSONResult(map[string]any{"ok": true, "guard": st}, false)
	case "agent_resume":
		st := s.guard.ResumeManual()
		return textJSONResult(map[string]any{"ok": true, "guard": st}, false)
	}

	// Enforce game / manual anti-risk guard before any device or CDP action
	if blocked, reason := s.guard.IsActionBlocked(); blocked {
		return textErrorResult(reason)
	}

	switch name {
	case "phone_vdisplay_create":
		defW, defH, defDPI := 720, 1600, 300
		switch strings.ToLower(strings.TrimSpace(getString(args, "preset", ""))) {
		case "eco":
			defW, defH, defDPI = 540, 1200, 220
		case "hd":
			defW, defH, defDPI = 1080, 2400, 440
		}
		w := getInt(args, "width", defW)
		h := getInt(args, "height", defH)
		dpi := getInt(args, "dpi", defDPI)
		info, err := s.backend.CreateVirtualDisplay(ctx, w, h, dpi)
		if err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(info, false)

	case "phone_vdisplay_destroy":
		if err := s.backend.DestroyVirtualDisplay(ctx); err != nil {
			return textErrorResult(err.Error())
		}
		s.shotMu.Lock()
		for k := range s.lastShot {
			if k > 0 {
				delete(s.lastShot, k)
			}
		}
		s.shotMu.Unlock()
		return textJSONResult(map[string]any{"ok": true, "virtual_display": s.backend.VirtualDisplayStatus()}, false)

	case "phone_screenshot":
		width := getInt(args, "width", s.cfg.ScreenshotWidth)
		quality := getInt(args, "quality", s.cfg.ScreenshotJPEGQuality)
		annotate := getBool(args, "annotate", false)
		displayID := getInt(args, "display_id", 0)
		crop, err := parseCropRect(args["crop"])
		if err != nil {
			return textErrorResult(err.Error())
		}
		res, err := s.backend.ScreenshotWithOptions(ctx, backend.ScreenshotOptions{
			TargetWidth: width,
			Quality:     quality,
			Crop:        crop,
			Annotate:    annotate,
			DisplayID:   displayID,
		})
		if err != nil {
			return textErrorResult(err.Error())
		}
		cropW, cropH := res.CropWidth, res.CropHeight
		if cropW <= 0 {
			cropW = res.OrigWidth
		}
		if cropH <= 0 {
			cropH = res.OrigHeight
		}
		if res.OrigWidth > 0 && res.OrigHeight > 0 && res.Width > 0 && res.Height > 0 {
			s.shotMu.Lock()
			s.lastShot[displayID] = screenshotMeta{
				origWidth:  res.OrigWidth,
				origHeight: res.OrigHeight,
				cropX:      res.CropX,
				cropY:      res.CropY,
				cropWidth:  cropW,
				cropHeight: cropH,
				width:      res.Width,
				height:     res.Height,
				capturedAt: time.Now(),
			}
			s.shotMu.Unlock()
		}
		scaleX, scaleY := 1.0, 1.0
		if res.Width > 0 && cropW > 0 {
			scaleX = float64(cropW) / float64(res.Width)
		}
		if res.Height > 0 && cropH > 0 {
			scaleY = float64(cropH) / float64(res.Height)
		}
		metaObj := map[string]any{
			"display_id":      displayID,
			"screen_width":    res.OrigWidth,
			"screen_height":   res.OrigHeight,
			"image_width":     res.Width,
			"image_height":    res.Height,
			"jpeg_bytes":      len(res.JPEG),
			"quality":         quality,
			"capture_method":  res.CaptureMethod,
			"elapsed_ms":      res.ElapsedMs,
			"scale_x":         scaleX,
			"scale_y":         scaleY,
			"annotated":       annotate,
			"annotated_count": res.AnnotatedCount,
		}
		if crop != nil {
			metaObj["crop"] = [4]int{res.CropX, res.CropY, res.CropX + cropW, res.CropY + cropH}
		}
		meta, _ := json.Marshal(metaObj)
		content := []map[string]any{
			{
				"type":     "image",
				"data":     base64.StdEncoding.EncodeToString(res.JPEG),
				"mimeType": "image/jpeg",
			},
			{
				"type": "text",
				"text": string(meta),
			},
		}
		if annotate && strings.TrimSpace(res.UITreeText) != "" {
			content = append(content, map[string]any{
				"type": "text",
				"text": "UI Nodes (matched to numbered boxes on image):\n" + res.UITreeText,
			})
		}
		return map[string]any{
			"content": content,
			"isError": false,
		}

	case "phone_double_tap":
		x, okX := getIntStrict(args, "x")
		y, okY := getIntStrict(args, "y")
		if !okX || !okY {
			return textErrorResult("x and y integer coordinates are required")
		}
		displayID := getInt(args, "display_id", 0)
		px, py, err := s.resolveCoords(ctx, displayID, x, y, getString(args, "coord_space", "physical"), getInt(args, "image_width", 0))
		if err != nil {
			return textErrorResult(err.Error())
		}
		if err := s.backend.DoubleTapOnDisplay(ctx, displayID, px, py); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "display_id": displayID, "x": px, "y": py}, false)

	case "phone_wait_for":
		res, err := s.backend.WaitFor(ctx, backend.WaitOptions{
			Text:      getString(args, "text", ""),
			GoneText:  getString(args, "gone_text", ""),
			Package:   getString(args, "package", ""),
			UIChanged: getBool(args, "ui_changed", false),
			TimeoutMs: getInt(args, "timeout_ms", 5000),
			PollMs:    getInt(args, "poll_ms", 180),
		}, s.guard.IsActionBlocked)
		if err != nil {
			return textErrorResult(err.Error())
		}
		summary, _ := json.Marshal(res)
		outText := string(summary)
		if res.UITree != nil && strings.TrimSpace(res.UITree.Text) != "" {
			outText += "\n" + res.UITree.Text
		}
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": outText}},
			"isError": false,
		}

	case "phone_tap":
		x, okX := getIntStrict(args, "x")
		y, okY := getIntStrict(args, "y")
		if !okX || !okY {
			return textErrorResult("x and y integer coordinates are required")
		}
		displayID := getInt(args, "display_id", 0)
		px, py, err := s.resolveCoords(ctx, displayID, x, y, getString(args, "coord_space", "physical"), getInt(args, "image_width", 0))
		if err != nil {
			return textErrorResult(err.Error())
		}
		if err := s.backend.TapOnDisplay(ctx, displayID, px, py); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "display_id": displayID, "x": px, "y": py}, false)

	case "phone_ui_tree":
		opts := backend.UITreeOptions{
			MaxDepth:  getInt(args, "max_depth", 0),
			MaxNodes:  getInt(args, "max_nodes", 0),
			MaxTokens: getInt(args, "max_tokens", 0),
		}
		res, err := s.backend.UITree(ctx, opts)
		if err != nil {
			return textErrorResult(fmt.Sprintf("ui_tree unavailable (%v); fall back to phone_screenshot or cdp_*", err))
		}
		outText := fmt.Sprintf("Timing: %dms | raw=%d | truncated=%v\n%s", res.ElapsedMs, res.RawCount, res.Truncated, res.Text)
		if res.Empty && res.FallbackHint != "" {
			outText += "\nHint: " + res.FallbackHint
		}
		return map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": outText},
			},
			"isError": false,
		}

	case "phone_tap_node":
		id, ok := getIntStrict(args, "id")
		if !ok || id <= 0 {
			return textErrorResult("positive integer node id is required")
		}
		node, x, y, err := s.backend.TapNode(ctx, id)
		if err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{
			"ok":    true,
			"id":    id,
			"label": node.Label,
			"type":  node.Type,
			"x":     x,
			"y":     y,
		}, false)

	case "phone_scroll_node":
		id := getInt(args, "id", 0)
		dir := getString(args, "direction", "down")
		dur := getInt(args, "duration_ms", 340)
		dist := 0.65
		if v, ok := args["distance"].(float64); ok && v > 0 {
			dist = v
		}
		bounds, swipe, err := s.backend.ScrollNode(ctx, id, dir, dist, dur)
		if err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{
			"ok":          true,
			"id":          id,
			"direction":   dir,
			"bounds":      bounds,
			"swipe":       swipe,
			"duration_ms": dur,
		}, false)

	case "phone_long_press":
		x, okX := getIntStrict(args, "x")
		y, okY := getIntStrict(args, "y")
		if !okX || !okY {
			return textErrorResult("x and y integer coordinates are required")
		}
		dur := getInt(args, "duration_ms", 800)
		displayID := getInt(args, "display_id", 0)
		px, py, err := s.resolveCoords(ctx, displayID, x, y, getString(args, "coord_space", "physical"), getInt(args, "image_width", 0))
		if err != nil {
			return textErrorResult(err.Error())
		}
		if err := s.backend.LongPressOnDisplay(ctx, displayID, px, py, dur); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "display_id": displayID, "x": px, "y": py, "duration_ms": dur}, false)

	case "phone_swipe":
		x1, ok1 := getIntStrict(args, "x1")
		y1, ok2 := getIntStrict(args, "y1")
		x2, ok3 := getIntStrict(args, "x2")
		y2, ok4 := getIntStrict(args, "y2")
		if !ok1 || !ok2 || !ok3 || !ok4 {
			return textErrorResult("x1, y1, x2, y2 integer coordinates are required")
		}
		dur := getInt(args, "duration_ms", 300)
		displayID := getInt(args, "display_id", 0)
		space := getString(args, "coord_space", "physical")
		imgW := getInt(args, "image_width", 0)
		px1, py1, err := s.resolveCoords(ctx, displayID, x1, y1, space, imgW)
		if err != nil {
			return textErrorResult(err.Error())
		}
		px2, py2, err := s.resolveCoords(ctx, displayID, x2, y2, space, imgW)
		if err != nil {
			return textErrorResult(err.Error())
		}
		if err := s.backend.SwipeOnDisplay(ctx, displayID, px1, py1, px2, py2, dur); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "display_id": displayID, "x1": px1, "y1": py1, "x2": px2, "y2": py2, "duration_ms": dur}, false)

	case "phone_keyevent":
		key := getString(args, "keycode", "")
		displayID := getInt(args, "display_id", 0)
		if err := s.backend.KeyEventOnDisplay(ctx, displayID, key); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "display_id": displayID, "keycode": key}, false)

	case "phone_input_text":
		text := getString(args, "text", "")
		method := getString(args, "method", "auto")
		submit := getBool(args, "submit", false)
		displayID := getInt(args, "display_id", 0)
		used, err := s.backend.InputTextOnDisplay(ctx, displayID, text, method, submit)
		if err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "display_id": displayID, "method": used, "length": len([]rune(text)), "submitted": submit}, false)

	case "phone_clipboard_set":
		text := getString(args, "text", "")
		if err := s.backend.SetClipboard(ctx, text); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "length": len([]rune(text))}, false)

	case "phone_clipboard_get":
		text, err := s.backend.GetClipboard(ctx)
		if err != nil {
			return textErrorResult(err.Error())
		}
		if getBool(args, "redact", false) {
			text = backend.RedactSensitiveText(text)
		}
		return textJSONResult(map[string]any{"ok": true, "text": text}, false)

	case "phone_list_apps":
		query := getString(args, "query", "")
		thirdParty := getBool(args, "third_party_only", true)
		limit := getInt(args, "limit", 80)
		pkgs, err := s.backend.ListApps(ctx, query, thirdParty, limit)
		if err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"count": len(pkgs), "packages": pkgs}, false)

	case "phone_stop_app":
		pkg := getString(args, "package", "")
		if s.isGuardedPackage(pkg) {
			return textErrorResult(fmt.Sprintf("package %q is restricted by game-guard", pkg))
		}
		if err := s.backend.StopApp(ctx, pkg); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "package": pkg}, false)

	case "phone_notifications_list":
		limit := getInt(args, "limit", 20)
		includeOngoing := getBool(args, "include_ongoing", false)
		redact := true
		if _, exists := args["redact"]; exists {
			redact = getBool(args, "redact", true)
		}
		items, err := s.backend.ListNotifications(ctx, limit, includeOngoing, redact)
		if err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"count": len(items), "redacted": redact, "notifications": items}, false)

	case "phone_net_capture":
		pkg := strings.TrimSpace(getString(args, "package", ""))
		if s.isGuardedPackage(pkg) {
			return textErrorResult(fmt.Sprintf("package %q is restricted by game-guard", pkg))
		}
		redact := true
		if _, exists := args["redact"]; exists {
			redact = getBool(args, "redact", true)
		}
		launchDisp := -1
		if v, ok := getIntStrict(args, "launch_on_display"); ok {
			launchDisp = v
		}
		res, err := s.backend.NetCapture(ctx, backend.NetCaptureOptions{
			Package:         pkg,
			DurationSec:     getInt(args, "duration_sec", 8),
			LibSSL:          getString(args, "libssl", ""),
			MaxEvents:       getInt(args, "max_events", 40),
			Redact:          redact,
			LaunchOnDisplay: launchDisp,
		}, s.guard.IsActionBlocked)
		if err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(res, false)

	case "phone_foreground_app":
		displayID := getInt(args, "display_id", 0)
		info, err := s.backend.ForegroundAppOnDisplay(ctx, displayID)
		if err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(info, false)

	case "phone_launch_app":
		pkg := getString(args, "package", "")
		displayID := getInt(args, "display_id", 0)
		if s.isGuardedPackage(pkg) {
			return textErrorResult(fmt.Sprintf("package %q is restricted by game-guard", pkg))
		}
		if err := s.backend.LaunchAppOnDisplay(ctx, pkg, displayID); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "package": pkg, "display_id": displayID}, false)

	case "phone_open_deeplink":
		uriStr := strings.TrimSpace(getString(args, "uri", ""))
		if uriStr == "" {
			return textErrorResult("uri is required")
		}
		pkg := strings.TrimSpace(getString(args, "package", ""))
		displayID := getInt(args, "display_id", 0)
		if s.isGuardedPackage(pkg) {
			return textErrorResult(fmt.Sprintf("package %q is restricted by game-guard", pkg))
		}
		if err := s.backend.OpenDeepLinkOnDisplay(ctx, uriStr, pkg, displayID); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true, "uri": uriStr, "package": pkg, "display_id": displayID}, false)

	case "phone_tap_and_type":
		text := getString(args, "text", "")
		if text == "" {
			return textErrorResult("text is required")
		}
		method := getString(args, "method", "auto")
		submit := getBool(args, "submit", false)
		displayID := getInt(args, "display_id", 0)
		waitMs := getInt(args, "wait_ms", 350)
		if waitMs < 0 {
			waitMs = 0
		} else if waitMs > 2000 {
			waitMs = 2000
		}

		nodeID := getInt(args, "node_id", 0)
		if nodeID <= 0 {
			nodeID = getInt(args, "id", 0)
		}

		var px, py int
		if nodeID > 0 && displayID <= 0 {
			_, tx, ty, err := s.backend.TapNode(ctx, nodeID)
			if err != nil {
				return textErrorResult(err.Error())
			}
			px, py = tx, ty
		} else {
			x, okX := getIntStrict(args, "x")
			y, okY := getIntStrict(args, "y")
			if !okX || !okY {
				return textErrorResult("either node_id > 0 (on display 0) or (x, y) integer coordinates are required")
			}
			tx, ty, err := s.resolveCoords(ctx, displayID, x, y, getString(args, "coord_space", "physical"), getInt(args, "image_width", 0))
			if err != nil {
				return textErrorResult(err.Error())
			}
			if err := s.backend.TapOnDisplay(ctx, displayID, tx, ty); err != nil {
				return textErrorResult(err.Error())
			}
			px, py = tx, ty
		}

		if waitMs > 0 {
			timer := time.NewTimer(time.Duration(waitMs) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return textErrorResult(ctx.Err().Error())
			case <-timer.C:
			}
		}
		if blocked, reason := s.guard.IsActionBlocked(); blocked {
			return textErrorResult(reason)
		}
		used, err := s.backend.InputTextOnDisplay(ctx, displayID, text, method, submit)
		if err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{
			"ok":         true,
			"display_id": displayID,
			"node_id":    nodeID,
			"x":          px,
			"y":          py,
			"method":     used,
			"length":     len([]rune(text)),
			"submitted":  submit,
		}, false)

	case "post_notification":
		tag := getString(args, "tag", "android_scaffold")
		title := getString(args, "title", "Android Control")
		text := getString(args, "text", "")
		if err := s.backend.PostNotification(ctx, tag, title, text); err != nil {
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{"ok": true}, false)

	case "cdp_list_sockets":
		return textJSONResult(map[string]any{
			"sockets": cdp.ListSockets(),
		}, false)

	case "cdp_status":
		client, err := s.cdp.ForSocket(getString(args, "socket", ""))
		if err != nil {
			return textJSONResult(map[string]any{
				"available": false,
				"socket":    getString(args, "socket", s.cdp.SocketDisplay()),
				"message":   err.Error(),
			}, false)
		}
		return textJSONResult(client.Probe(ctx), false)

	case "cdp_list_targets":
		selector := getString(args, "socket", "")
		client, targets, err := s.cdpListTargetsWithVDThaw(ctx, selector)
		if err != nil {
			sockDisp := selector
			if client != nil {
				sockDisp = client.SocketDisplay()
			} else if sockDisp == "" {
				sockDisp = s.cdp.SocketDisplay()
			}
			if errors.Is(err, cdp.ErrUnavailable) || errors.Is(err, cdp.ErrTargetFrozen) {
				return textJSONResult(map[string]any{
					"available": false,
					"socket":    sockDisp,
					"targets":   []any{},
					"message":   err.Error(),
				}, false)
			}
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{
			"available": true,
			"socket":    client.SocketDisplay(),
			"targets":   targets,
		}, false)

	case "cdp_command":
		selector := getString(args, "socket", "")
		targetID := getString(args, "target_id", "")
		method := getString(args, "method", "")
		var params map[string]any
		if rawParams, ok := args["params"].(map[string]any); ok {
			params = rawParams
		}
		client, res, err := s.cdpSendCommandWithVDThaw(ctx, selector, targetID, method, params)
		if err != nil {
			sockDisp := selector
			if client != nil {
				sockDisp = client.SocketDisplay()
			} else if sockDisp == "" {
				sockDisp = s.cdp.SocketDisplay()
			}
			if errors.Is(err, cdp.ErrUnavailable) || errors.Is(err, cdp.ErrTargetFrozen) {
				return textJSONResult(map[string]any{
					"available": false,
					"socket":    sockDisp,
					"message":   err.Error(),
				}, true)
			}
			return textErrorResult(err.Error())
		}
		return textJSONResult(map[string]any{
			"ok":     true,
			"socket": client.SocketDisplay(),
			"method": method,
			"result": json.RawMessage(res),
		}, false)

	default:
		return textErrorResult(fmt.Sprintf("unknown tool: %s", name))
	}
}

func (s *Server) isGuardedPackage(pkg string) bool {
	pkg = strings.ToLower(strings.TrimSpace(pkg))
	if pkg == "" {
		return false
	}
	s.cfgMu.RLock()
	var pkgs []string
	if s.cfg != nil {
		pkgs = s.cfg.GuardPackages
	}
	s.cfgMu.RUnlock()
	for _, gp := range pkgs {
		if strings.EqualFold(strings.TrimSpace(gp), pkg) {
			return true
		}
	}
	return false
}

func (s *Server) resolveFrozenCDPPackage(selector string, pid int) string {
	if pid > 0 {
		if proc := strings.TrimSpace(cdp.ProcessNameForPID(pid)); proc != "" {
			if idx := strings.IndexByte(proc, ':'); idx > 0 {
				proc = proc[:idx]
			}
			if strings.Contains(proc, ".") {
				return proc
			}
		}
	}
	sel := strings.TrimPrefix(strings.TrimSpace(selector), "@")
	if sel != "" && strings.Contains(sel, ".") && !strings.Contains(sel, "devtools_remote") {
		return sel
	}
	return ""
}

// tryThawCDPOnVirtualDisplay wakes a cgroup-frozen target app strictly via
// `am start --display <vd>` when an offscreen VirtualDisplay is active.
// It never writes cgroup.freeze directly so HyperOS GreezeManager state stays consistent.
func (s *Server) tryThawCDPOnVirtualDisplay(ctx context.Context, selector string, err error) bool {
	if err == nil || !errors.Is(err, cdp.ErrTargetFrozen) {
		return false
	}
	if blocked, _ := s.guard.IsActionBlocked(); blocked {
		return false
	}
	vd := s.backend.VirtualDisplayStatus()
	if !vd.Active || vd.DisplayID <= 0 {
		return false
	}
	pid := cdp.ExtractFrozenPID(err)
	pkg := s.resolveFrozenCDPPackage(selector, pid)
	if pkg == "" || s.isGuardedPackage(pkg) {
		return false
	}
	if launchErr := s.backend.LaunchAppOnDisplay(ctx, pkg, vd.DisplayID); launchErr != nil {
		s.logger("cdp: virtual display auto-thaw failed for %s (pid=%d, d=%d): %v", pkg, pid, vd.DisplayID, launchErr)
		return false
	}
	if pid > 0 {
		for i := 0; i < 10; i++ {
			if !cdp.IsPIDFrozen(pid) {
				break
			}
			select {
			case <-ctx.Done():
				return false
			case <-time.After(150 * time.Millisecond):
			}
		}
	} else {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(350 * time.Millisecond):
		}
	}
	s.logger("cdp: auto-thawed %s (pid=%d) on virtual display %d via am start", pkg, pid, vd.DisplayID)
	return true
}

func (s *Server) cdpListTargetsWithVDThaw(ctx context.Context, selector string) (*cdp.Client, []cdp.Target, error) {
	for attempt := 0; attempt < 2; attempt++ {
		client, err := s.cdp.ForSocket(selector)
		if err != nil {
			if attempt == 0 && s.tryThawCDPOnVirtualDisplay(ctx, selector, err) {
				continue
			}
			return nil, nil, err
		}
		targets, err := client.ListTargets(ctx)
		if err != nil {
			if attempt == 0 && s.tryThawCDPOnVirtualDisplay(ctx, selector, err) {
				continue
			}
			return client, nil, err
		}
		return client, targets, nil
	}
	return nil, nil, cdp.ErrTargetFrozen
}

func (s *Server) cdpSendCommandWithVDThaw(ctx context.Context, selector, targetID, method string, params map[string]any) (*cdp.Client, json.RawMessage, error) {
	for attempt := 0; attempt < 2; attempt++ {
		client, err := s.cdp.ForSocket(selector)
		if err != nil {
			if attempt == 0 && s.tryThawCDPOnVirtualDisplay(ctx, selector, err) {
				continue
			}
			return nil, nil, err
		}
		res, err := client.SendCommand(ctx, targetID, method, params)
		if err != nil {
			if attempt == 0 && s.tryThawCDPOnVirtualDisplay(ctx, selector, err) {
				continue
			}
			return client, nil, err
		}
		return client, res, nil
	}
	return nil, nil, cdp.ErrTargetFrozen
}

func (s *Server) resolveCoords(ctx context.Context, displayID, x, y int, space string, imageWidth int) (int, int, error) {
	if strings.ToLower(strings.TrimSpace(space)) != "image" {
		return x, y, nil
	}
	s.shotMu.RLock()
	shot := s.lastShot[displayID]
	s.shotMu.RUnlock()

	if shot.origWidth > 0 && shot.origHeight > 0 && shot.width > 0 && shot.height > 0 {
		refW, refH := shot.cropWidth, shot.cropHeight
		if refW <= 0 {
			refW = shot.origWidth
		}
		if refH <= 0 {
			refH = shot.origHeight
		}
		if imageWidth <= 0 || imageWidth == shot.width {
			scaleX := float64(refW) / float64(shot.width)
			scaleY := float64(refH) / float64(shot.height)
			return shot.cropX + int(math.Round(float64(x)*scaleX)), shot.cropY + int(math.Round(float64(y)*scaleY)), nil
		}
		if refW <= imageWidth {
			return shot.cropX + x, shot.cropY + y, nil
		}
		scale := float64(refW) / float64(imageWidth)
		return shot.cropX + int(math.Round(float64(x)*scale)), shot.cropY + int(math.Round(float64(y)*scale)), nil
	}

	if imageWidth <= 0 {
		imageWidth = s.cfg.ScreenshotWidth
	}
	if displayID > 0 {
		vd := s.backend.VirtualDisplayStatus()
		if vd.Active && vd.DisplayID == displayID && vd.Width > 0 {
			if vd.Width <= imageWidth {
				return x, y, nil
			}
			scale := float64(vd.Width) / float64(imageWidth)
			return int(math.Round(float64(x) * scale)), int(math.Round(float64(y) * scale)), nil
		}
	}
	scr, err := s.backend.ScreenInfo(ctx)
	if err != nil || scr.Width <= 0 || scr.Height <= 0 {
		return 0, 0, fmt.Errorf("cannot scale image coordinates without screen size: %v", err)
	}
	if scr.Width <= imageWidth {
		return x, y, nil
	}
	scale := float64(scr.Width) / float64(imageWidth)
	return int(math.Round(float64(x) * scale)), int(math.Round(float64(y) * scale)), nil
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "phone_status",
			"description": "Get device scaffold status: screen resolution, backend/microkernel/touch mode, guard state, and CDP socket availability.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "phone_ui_tree",
			"description": "Read current screen's in-memory UI hierarchy via UiAutomation (<50ms, no screenshot), purify invisible/redundant nodes, cache ID->bounds mapping, and return a numbered plain-text node list.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"max_depth":  map[string]any{"type": "integer", "description": "Max traversal depth (default 36)"},
					"max_nodes":  map[string]any{"type": "integer", "description": "Max raw accessibility nodes visited (default 1200)"},
					"max_tokens": map[string]any{"type": "integer", "description": "Approximate token budget for compressed output (default 450)"},
				},
			},
		},
		{
			"name":        "phone_tap_node",
			"description": "Tap a UI element by its [id] from the latest phone_ui_tree output.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "integer", "description": "Node ID from phone_ui_tree"},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "phone_scroll_node",
			"description": "Scroll inside a scrollable UI container [id] (or largest scrollable list if id is omitted/0) cached from phone_ui_tree.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":          map[string]any{"type": "integer", "description": "Optional scrollable container ID from phone_ui_tree (0 = auto-pick main list)"},
					"direction":   map[string]any{"type": "string", "enum": []string{"down", "up", "left", "right"}, "description": "Content scroll direction (default down)"},
					"distance":    map[string]any{"type": "number", "description": "Fraction of container span to drag (default 0.65)"},
					"duration_ms": map[string]any{"type": "integer", "description": "Swipe duration in ms (default 340)"},
				},
			},
		},
		{
			"name":        "phone_vdisplay_create",
			"description": "Create a hidden offscreen VirtualDisplay (OWN_DISPLAY_GROUP + ALWAYS_UNLOCKED + DESTROY_CONTENT_ON_REMOVAL) so apps can run silently in the background without disturbing Display #0. Defaults to balanced 720x1600 @ 300dpi (1:1 with screenshot_width, 56% less GPU/RAM than 1080p); supports preset='eco' (540x1200 @ 220dpi) or 'hd' (1080x2400 @ 440dpi).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"preset": map[string]any{"type": "string", "enum": []string{"balanced", "eco", "hd"}, "description": "Resolution preset: balanced (720x1600@300, default), eco (540x1200@220, ultra-light), hd (1080x2400@440)"},
					"width":  map[string]any{"type": "integer", "description": "Optional custom width override"},
					"height": map[string]any{"type": "integer", "description": "Optional custom height override"},
					"dpi":    map[string]any{"type": "integer", "description": "Optional custom density DPI override"},
				},
			},
		},
		{
			"name":        "phone_vdisplay_destroy",
			"description": "Destroy the active hidden offscreen VirtualDisplay and release all offscreen resources cleanly without moving apps to Display #0.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "phone_screenshot",
			"description": "Capture the phone screen (Display #0 or offscreen virtual display via display_id), optionally crop [x1,y1,x2,y2] and draw Set-of-Mark [id] UI node boxes (annotate=true on display 0), resize proportionally, and return JPEG + coordinate metadata.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"display_id": map[string]any{"type": "integer", "description": "Target display ID (0 = main physical screen; >0 = active virtual display)"},
					"width":      map[string]any{"type": "integer", "description": "Target image width in pixels (default 720)"},
					"quality":    map[string]any{"type": "integer", "description": "JPEG quality 1-100 (default 70)"},
					"annotate":   map[string]any{"type": "boolean", "description": "Overlay numbered Set-of-Mark [id] boxes from live phone_ui_tree onto the screenshot (default false)"},
					"crop":       map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "minItems": 4, "maxItems": 4, "description": "Optional physical-coordinate crop rect [x1, y1, x2, y2]"},
				},
			},
		},
		{
			"name":        "phone_double_tap",
			"description": "Double-tap on screen coordinates (supports physical or screenshot image coordinates, and optional display_id for offscreen virtual display).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x":           map[string]any{"type": "integer"},
					"y":           map[string]any{"type": "integer"},
					"display_id":  map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
					"coord_space": map[string]any{"type": "string", "enum": []string{"physical", "image"}, "description": "Coordinate space (default physical)"},
					"image_width": map[string]any{"type": "integer", "description": "Reference screenshot width when coord_space='image'"},
				},
				"required": []string{"x", "y"},
			},
		},
		{
			"name":        "phone_wait_for",
			"description": "Fast on-device polling (~180ms intervals via in-memory UI tree) until text appears, disappears, foreground package matches, or UI content changes. Returns matched status + fresh UI tree immediately.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text":       map[string]any{"type": "string", "description": "Case-insensitive substring expected to appear in UI tree"},
					"gone_text":  map[string]any{"type": "string", "description": "Case-insensitive substring expected to disappear from UI tree"},
					"package":    map[string]any{"type": "string", "description": "Foreground package substring to wait for"},
					"ui_changed": map[string]any{"type": "boolean", "description": "Wait until UI tree text changes from initial snapshot"},
					"timeout_ms": map[string]any{"type": "integer", "description": "Max wait duration in ms (default 5000, max 15000)"},
					"poll_ms":    map[string]any{"type": "integer", "description": "Polling interval in ms (default 180, min 100)"},
				},
			},
		},
		{
			"name":        "phone_tap",
			"description": "Tap on screen coordinates. Supports physical screen coordinates (default), screenshot image coordinates (coord_space='image'), and optional display_id for offscreen virtual display.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x":           map[string]any{"type": "integer"},
					"y":           map[string]any{"type": "integer"},
					"display_id":  map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
					"coord_space": map[string]any{"type": "string", "enum": []string{"physical", "image"}, "description": "Coordinate space (default physical)"},
					"image_width": map[string]any{"type": "integer", "description": "Reference screenshot width when coord_space='image' (default 720)"},
				},
				"required": []string{"x", "y"},
			},
		},
		{
			"name":        "phone_long_press",
			"description": "Long press on screen coordinates for duration_ms milliseconds (supports optional display_id).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x":           map[string]any{"type": "integer"},
					"y":           map[string]any{"type": "integer"},
					"display_id":  map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
					"duration_ms": map[string]any{"type": "integer", "description": "Press duration in ms (default 800)"},
					"coord_space": map[string]any{"type": "string", "enum": []string{"physical", "image"}},
					"image_width": map[string]any{"type": "integer"},
				},
				"required": []string{"x", "y"},
			},
		},
		{
			"name":        "phone_swipe",
			"description": "Swipe from (x1, y1) to (x2, y2) over duration_ms milliseconds (supports optional display_id).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x1":          map[string]any{"type": "integer"},
					"y1":          map[string]any{"type": "integer"},
					"x2":          map[string]any{"type": "integer"},
					"y2":          map[string]any{"type": "integer"},
					"display_id":  map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
					"duration_ms": map[string]any{"type": "integer", "description": "Swipe duration in ms (default 300)"},
					"coord_space": map[string]any{"type": "string", "enum": []string{"physical", "image"}},
					"image_width": map[string]any{"type": "integer"},
				},
				"required": []string{"x1", "y1", "x2", "y2"},
			},
		},
		{
			"name":        "phone_keyevent",
			"description": "Send an Android keyevent (HOME, BACK, RECENTS, ENTER, DEL, PASTE, etc.) to display_id (default 0).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"keycode":    map[string]any{"type": "string"},
					"display_id": map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
				},
				"required": []string{"keycode"},
			},
		},
		{
			"name":        "phone_input_text",
			"description": "Input text into the currently focused field on display_id (default 0). Supports full UTF-8/Chinese via clipboard paste or fast ASCII input.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text":       map[string]any{"type": "string"},
					"display_id": map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
					"method":     map[string]any{"type": "string", "enum": []string{"auto", "clipboard", "input"}, "description": "Input strategy (default auto)"},
					"submit":     map[string]any{"type": "boolean", "description": "Send ENTER after inputting text"},
				},
				"required": []string{"text"},
			},
		},
		{
			"name":        "phone_clipboard_set",
			"description": "Write UTF-8 text directly to the Android clipboard.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text": map[string]any{"type": "string"},
				},
				"required": []string{"text"},
			},
		},
		{
			"name":        "phone_clipboard_get",
			"description": "Read current plain text from the Android clipboard (optionally redacting OTP/card numbers when redact=true).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"redact": map[string]any{"type": "boolean", "description": "Mask OTP codes and 15-19 digit numbers locally before returning (default false)"},
				},
			},
		},
		{
			"name":        "phone_list_apps",
			"description": "List installed Android package names (third-party by default) with optional substring query filter.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":            map[string]any{"type": "string", "description": "Optional case-insensitive package substring filter"},
					"third_party_only": map[string]any{"type": "boolean", "description": "Only list user-installed third-party apps (default true)"},
					"limit":            map[string]any{"type": "integer", "description": "Max packages returned (default 80, max 300)"},
				},
			},
		},
		{
			"name":        "phone_stop_app",
			"description": "Force-stop a non-critical, non-guarded Android app by package name.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"package": map[string]any{"type": "string"},
				},
				"required": []string{"package"},
			},
		},
		{
			"name":        "phone_notifications_list",
			"description": "Read active notifications from the Android notification shade (skips group summaries; redacts OTP/card numbers by default).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit":           map[string]any{"type": "integer", "description": "Max notifications returned (default 20, max 100)"},
					"include_ongoing": map[string]any{"type": "boolean", "description": "Include persistent ongoing notifications (default false)"},
					"redact":          map[string]any{"type": "boolean", "description": "Mask OTP codes and 15-19 digit card/ID numbers locally (default true)"},
				},
			},
		},
		{
			"name":        "phone_net_capture",
			"description": "On-demand kernel eBPF TLS plaintext capture via eCapture (zero CA cert, zero MITM proxy, works alongside sing-box). Filters to a single package UID, optionally launches the app on a hidden VirtualDisplay (launch_on_display), and returns redacted HTTP request/response summaries.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"package":           map[string]any{"type": "string", "description": "Target Android package name to filter by UID (omit to capture all processes on libssl)"},
					"duration_sec":      map[string]any{"type": "integer", "description": "Capture duration in seconds (default 8, max 30)"},
					"libssl":            map[string]any{"type": "string", "description": "Optional libssl.so path (default /apex/com.android.conscrypt/lib64/libssl.so; use /system/lib64/libssl.so for system CLI tools)"},
					"max_events":        map[string]any{"type": "integer", "description": "Max parsed HTTP events returned (default 40, max 120)"},
					"redact":            map[string]any{"type": "boolean", "description": "Redact Authorization/Cookie/Token headers, query secrets, and OTPs locally (default true)"},
					"launch_on_display": map[string]any{"type": "integer", "description": "Optional display_id (>=0) on which to launch package after probes attach (~1.5s)"},
				},
			},
		},
		{
			"name":        "phone_foreground_app",
			"description": "Get the currently focused foreground package and activity name on display_id (default 0).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"display_id": map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
				},
			},
		},
		{
			"name":        "phone_launch_app",
			"description": "Launch an installed Android app by package name on display_id (default 0; pass virtual display_id to launch silently offscreen).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"package":    map[string]any{"type": "string"},
					"display_id": map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
				},
				"required": []string{"package"},
			},
		},
		{
			"name":        "phone_open_deeplink",
			"description": "Open an Android deep link or URL intent directly on display_id (default 0) with an optional target package.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"uri":        map[string]any{"type": "string", "description": "Deep link URI or URL to open"},
					"package":    map[string]any{"type": "string", "description": "Optional target Android package name"},
					"display_id": map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
				},
				"required": []string{"uri"},
			},
		},
		{
			"name":        "phone_tap_and_type",
			"description": "Tap an input field (by node_id from phone_ui_tree on display 0, or x/y coordinates on any display_id), wait briefly for focus, and type UTF-8 text.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node_id":     map[string]any{"type": "integer", "description": "Input element [id] from phone_ui_tree (preferred on display 0)"},
					"x":           map[string]any{"type": "integer", "description": "Fallback X coordinate when node_id is not used"},
					"y":           map[string]any{"type": "integer", "description": "Fallback Y coordinate when node_id is not used"},
					"display_id":  map[string]any{"type": "integer", "description": "Target display ID (default 0)"},
					"coord_space": map[string]any{"type": "string", "enum": []string{"physical", "image"}, "description": "Coordinate space for x/y (default physical)"},
					"image_width": map[string]any{"type": "integer", "description": "Reference screenshot width when coord_space='image'"},
					"text":        map[string]any{"type": "string", "description": "Text to enter into the field"},
					"method":      map[string]any{"type": "string", "enum": []string{"auto", "clipboard", "input"}, "description": "Input method (default auto)"},
					"submit":      map[string]any{"type": "boolean", "description": "Send ENTER after typing (default false)"},
					"wait_ms":     map[string]any{"type": "integer", "description": "Focus settle delay in ms between tap and typing (default 350)"},
				},
				"required": []string{"text"},
			},
		},
		{
			"name":        "post_notification",
			"description": "Post a notification to the Android system notification shade.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{"type": "string"},
					"text":  map[string]any{"type": "string"},
					"tag":   map[string]any{"type": "string"},
				},
				"required": []string{"text"},
			},
		},
		{
			"name":        "agent_pause",
			"description": "Manually pause all device interaction and CDP tools.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"reason": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "agent_resume",
			"description": "Resume device interaction tools after a manual pause.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "cdp_list_sockets",
			"description": "List all active *_devtools_remote* abstract Unix sockets (Edge/Chrome and app WebViews) with owning process names.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "cdp_status",
			"description": "Probe a DevTools abstract Unix socket (default @chrome_devtools_remote, or specify socket='webview' / package name / exact socket name).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket": map[string]any{"type": "string", "description": "Optional socket selector: '', 'webview', package substring, or exact socket name"},
				},
			},
		},
		{
			"name":        "cdp_list_targets",
			"description": "List inspectable browser/WebView targets via a DevTools abstract Unix socket.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket": map[string]any{"type": "string", "description": "Optional socket selector (default @chrome_devtools_remote)"},
				},
			},
		},
		{
			"name":        "cdp_command",
			"description": "Execute a Chrome DevTools Protocol JSON-RPC command (e.g. Page.navigate, Runtime.evaluate, Input.dispatchMouseEvent) over a DevTools abstract Unix socket.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"socket":    map[string]any{"type": "string", "description": "Optional socket selector (default @chrome_devtools_remote)"},
					"target_id": map[string]any{"type": "string", "description": "Optional target ID (defaults to first page target)"},
					"method":    map[string]any{"type": "string", "description": "CDP method name, e.g. Runtime.evaluate"},
					"params":    map[string]any{"type": "object", "description": "CDP method parameters"},
				},
				"required": []string{"method"},
			},
		},
	}
}

func textJSONResult(v any, isErr bool) map[string]any {
	b, _ := json.Marshal(v)
	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": string(b)},
		},
		"isError": isErr,
	}
}

func textErrorResult(msg string) map[string]any {
	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": msg},
		},
		"isError": true,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func newSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func getString(m map[string]any, key, def string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func getInt(m map[string]any, key string, def int) int {
	if v, ok := getIntStrict(m, key); ok {
		return v
	}
	return def
}

func getIntStrict(m map[string]any, key string) (int, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int(math.Round(n)), true
	case int:
		return n, true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
	}
	return 0, false
}

func parseCropRect(v any) (*imgutil.CropRect, error) {
	if v == nil {
		return nil, nil
	}
	arr, ok := v.([]any)
	if !ok || len(arr) != 4 {
		return nil, errors.New("crop must be a 4-element integer array [x1, y1, x2, y2]")
	}
	var coords [4]int
	for i, item := range arr {
		switch n := item.(type) {
		case float64:
			coords[i] = int(math.Round(n))
		case int:
			coords[i] = n
		case json.Number:
			iv, err := n.Int64()
			if err != nil {
				return nil, errors.New("crop coordinates must be integers")
			}
			coords[i] = int(iv)
		default:
			return nil, errors.New("crop coordinates must be integers")
		}
	}
	if coords[2] <= coords[0] || coords[3] <= coords[1] {
		return nil, fmt.Errorf("invalid crop rect %v: require x2>x1 and y2>y1", coords)
	}
	return &imgutil.CropRect{X1: coords[0], Y1: coords[1], X2: coords[2], Y2: coords[3]}, nil
}

func getBool(m map[string]any, key string, def bool) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}
