package backend

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestParseForegroundForDisplay(t *testing.T) {
	dump := `
  Display #0 (activities from top to bottom):
    * Task{111 #5459 type=standard mode=freeform}
      topResumedActivity=ActivityRecord{555 u0 com.server.auditor.ssh.client/.ssh.terminal.TerminalActivity t5459}
    * Task{222 #5472 type=standard mode=fullscreen}
      topResumedActivity=ActivityRecord{222 u0 ai.x.grok/.main.GrokActivity t99}
    Resumed: ActivityRecord{555 u0 com.server.auditor.ssh.client/.ssh.terminal.TerminalActivity t5459}
  Display #3 (activities from top to bottom):
    mResumedActivity: ActivityRecord{111 u0 com.android.settings/.Settings t12}
  Display #8 (activities from top to bottom):
  ResumedActivity: ActivityRecord{555 u0 com.server.auditor.ssh.client/.ssh.terminal.TerminalActivity t5459}
`
	d3, ok := parseForegroundForDisplay(dump, 3)
	if !ok || d3.Package != "com.android.settings" || d3.Activity != ".Settings" {
		t.Fatalf("unexpected display 3 fg: ok=%v info=%+v", ok, d3)
	}
	d0, ok := parseForegroundForDisplay(dump, 0)
	if !ok || d0.Package != "ai.x.grok" || d0.Activity != ".main.GrokActivity" {
		t.Fatalf("unexpected display 0 fg: ok=%v info=%+v", ok, d0)
	}
	if d8, ok := parseForegroundForDisplay(dump, 8); ok {
		t.Fatalf("expected empty display 8 not to inherit global ResumedActivity, got %+v", d8)
	}
	if _, ok := parseForegroundForDisplay(dump, 9); ok {
		t.Fatal("expected display 9 not found")
	}
}

func TestVDisplayManagerCreateCaptureDestroy(t *testing.T) {
	tmpDir := t.TempDir()
	fakeJar := filepath.Join(tmpDir, "helper.jar")
	if err := os.WriteFile(fakeJar, []byte("jar"), 0o600); err != nil {
		t.Fatalf("write fake jar: %v", err)
	}

	// Build a valid 4x4 raw RGBA screencap file inside the fake helper script
	framePayload := make([]byte, 16+4*4*4)
	binary.LittleEndian.PutUint32(framePayload[0:4], 4)
	binary.LittleEndian.PutUint32(framePayload[4:8], 4)
	binary.LittleEndian.PutUint32(framePayload[8:12], 1)
	for i := 16; i < len(framePayload); i += 4 {
		framePayload[i] = 100
		framePayload[i+1] = 150
		framePayload[i+2] = 200
		framePayload[i+3] = 255
	}
	srcFrame := filepath.Join(tmpDir, "fixture.raw")
	if err := os.WriteFile(srcFrame, framePayload, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	mgr := newVDisplayManager(func() (string, error) { return fakeJar, nil })
	mgr.cmdFactory = func(_ string) *exec.Cmd {
		script := `
while IFS= read -r line; do
  case "$line" in
    *'"cmd":"create"'*)
      printf '{"ok":true,"display_id":7,"w":720,"h":1600,"dpi":320}\n'
      ;;
    *'"cmd":"ping"'*)
      printf '{"ok":true,"display_id":7,"w":720,"h":1600,"dpi":320}\n'
      ;;
    *'"cmd":"capture"'*)
      p=$(printf '%s' "$line" | sed -n 's/.*"path":"\([^"]*\)".*/\1/p')
      cp "` + srcFrame + `" "$p"
      printf '{"ok":true,"display_id":7,"w":4,"h":4,"bytes":80}\n'
      ;;
    *'"cmd":"destroy"'*)
      printf '{"ok":true}\n'
      exit 0
      ;;
  esac
done
`
		return exec.Command("/bin/sh", "-c", script)
	}
	defer mgr.Stop()

	ctx := context.Background()
	info, err := mgr.Create(ctx, 720, 1600, 320)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if !info.Active || info.DisplayID != 7 || info.Width != 720 || info.Height != 1600 {
		t.Fatalf("unexpected info: %+v", info)
	}

	raw, err := mgr.CaptureRaw(ctx, 7)
	if err != nil {
		t.Fatalf("CaptureRaw failed: %v", err)
	}
	if len(raw) != len(framePayload) {
		t.Fatalf("expected %d raw bytes, got %d", len(framePayload), len(raw))
	}
	if _, err := mgr.CaptureRaw(ctx, 99); err == nil {
		t.Fatal("expected error for mismatched display_id")
	}

	if err := mgr.Destroy(ctx); err != nil {
		t.Fatalf("Destroy failed: %v", err)
	}
	if mgr.Status().Active {
		t.Fatal("expected virtual display inactive after Destroy")
	}
}
