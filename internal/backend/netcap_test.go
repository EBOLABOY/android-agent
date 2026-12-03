package backend

import (
	"strings"
	"testing"
)

func TestParsePackageUIDFromList(t *testing.T) {
	sample := `com.microsoft.emmx 10312 0 /data/user/0/com.microsoft.emmx default:targetSdkVersion=35 none 0 1
com.microsoft.bing 10415 0 /data/user/0/com.microsoft.bing default:targetSdkVersion=35 none 0 1
`
	uid, ok := parsePackageUIDFromList(sample, "com.microsoft.bing")
	if !ok || uid != 10415 {
		t.Fatalf("expected uid 10415, got ok=%v uid=%d", ok, uid)
	}
	if _, ok := parsePackageUIDFromList(sample, "com.nonexistent"); ok {
		t.Fatal("expected nonexistent package not found")
	}
}

func TestParseECaptureTextEventsAndRedaction(t *testing.T) {
	raw := `[log_type=log module=tls] {"level":"info"} OpenSSL probe started successfully
[log_type=event capture_format=text module=tls] [2026-12-03 03:25:00.501] PID:30506 TID:30506 Comm:demo FD:0 WRITE (180 bytes):
[log_type=event capture_format=text module=tls] GET /api/v1/feed?page=1&token=secret123&sign=abc999 HTTP/1.1\x0d
[log_type=event capture_format=text module=tls] Host: api.example.com\x0d
[log_type=event capture_format=text module=tls] Authorization: Bearer super-secret-jwt\x0d
[log_type=event capture_format=text module=tls] Cookie: sid=xyz123\x0d
[log_type=event capture_format=text module=tls] User-Agent: DemoApp/1.0\x0d
[log_type=event capture_format=text module=tls] \x0d
[log_type=event capture_format=text module=tls] [2026-12-03 03:25:00.775] PID:30506 TID:30506 Comm:demo FD:9 READ (250 bytes):
[log_type=event capture_format=text module=tls] HTTP/1.1 200 OK\x0d
[log_type=event capture_format=text module=tls] Content-Type: application/json; charset=utf-8\x0d
[log_type=event capture_format=text module=tls] Set-Cookie: session=topsecret\x0d
[log_type=event capture_format=text module=tls] \x0d
[log_type=event capture_format=text module=tls] {"ok":true,"msg":"验证码 654321"}
[log_type=event capture_format=text module=tls] [2026-12-03 03:25:00.900] PID:30506 TID:30506 Comm:demo FD:9 READ (500 bytes):
[log_type=event capture_format=text module=tls] HTTP/1.1 200 OK\x0d
[log_type=event capture_format=text module=tls] Content-Type: image/png\x0d
[log_type=event capture_format=text module=tls] \x0d
[log_type=event capture_format=text module=tls] PNGRAWBYTES
[log_type=log module=tls] {"level":"info"} Probe stopped
`
	events := parseECaptureTextEvents(raw, 20, true)
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d: %+v", len(events), events)
	}

	req := events[0]
	if req.Direction != "REQ" || req.Method != "GET" || req.Host != "api.example.com" {
		t.Fatalf("unexpected REQ event: %+v", req)
	}
	if strings.Contains(req.Path, "secret123") || strings.Contains(req.Path, "abc999") {
		t.Fatalf("query secrets not redacted: %s", req.Path)
	}
	if req.Headers["Authorization"] != "[REDACTED]" || req.Headers["Cookie"] != "[REDACTED]" {
		t.Fatalf("headers not redacted: %+v", req.Headers)
	}

	resp := events[1]
	if resp.Direction != "RESP" || resp.Status != "200 OK" {
		t.Fatalf("unexpected RESP event: %+v", resp)
	}
	if resp.Headers["Set-Cookie"] != "[REDACTED]" {
		t.Fatalf("Set-Cookie not redacted: %+v", resp.Headers)
	}
	if strings.Contains(resp.BodyPreview, "654321") || !strings.Contains(resp.BodyPreview, "[REDACTED_OTP]") {
		t.Fatalf("body OTP not redacted: %s", resp.BodyPreview)
	}

	imgResp := events[2]
	if imgResp.BodyPreview != "[binary body omitted]" {
		t.Fatalf("expected binary body omitted, got %q", imgResp.BodyPreview)
	}
}

func TestDeniedNetCapPackages(t *testing.T) {
	for _, p := range []string{"com.android.bankabc", "com.tencent.tmgp.sgame", "com.eg.android.AlipayGphone"} {
		if !isDeniedNetCapPackage(p) {
			t.Fatalf("expected %s denied for net capture", p)
		}
	}
	if isDeniedNetCapPackage("com.microsoft.emmx") {
		t.Fatal("com.microsoft.emmx should not be denied")
	}
}
