package backend

import (
	"context"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRotateToPortraitAllOrientations(t *testing.T) {
	const w, h = 1080, 2400

	// Rotation 0 (portrait)
	if px, py := RotateToPortrait(300, 500, w, h, 0); px != 300 || py != 500 {
		t.Fatalf("rot0: got (%d,%d), want (300,500)", px, py)
	}
	// Rotation 1 (ROTATION_90 CCW): top-left (0,0) -> (1079, 0), top-right (2399,0) -> (1079, 2399)
	if px, py := RotateToPortrait(0, 0, w, h, 1); px != 1079 || py != 0 {
		t.Fatalf("rot1 (0,0): got (%d,%d), want (1079,0)", px, py)
	}
	if px, py := RotateToPortrait(2399, 0, w, h, 1); px != 1079 || py != 2399 {
		t.Fatalf("rot1 (2399,0): got (%d,%d), want (1079,2399)", px, py)
	}
	// Rotation 2 (180°): (0,0) -> (1079, 2399)
	if px, py := RotateToPortrait(0, 0, w, h, 2); px != 1079 || py != 2399 {
		t.Fatalf("rot2 (0,0): got (%d,%d), want (1079,2399)", px, py)
	}
	// Rotation 3 (ROTATION_270 CW): top-left (0,0) -> (0, 2399), top-right (2399,0) -> (0, 0)
	if px, py := RotateToPortrait(0, 0, w, h, 3); px != 0 || py != 2399 {
		t.Fatalf("rot3 (0,0): got (%d,%d), want (0,2399)", px, py)
	}
	if px, py := RotateToPortrait(2399, 0, w, h, 3); px != 0 || py != 0 {
		t.Fatalf("rot3 (2399,0): got (%d,%d), want (0,0)", px, py)
	}
}

func TestParseNotificationDumpAndRedaction(t *testing.T) {
	sample := `
    NotificationRecord(0x111: pkg=com.bank.sms user=UserHandle{0} id=101 tag=null importance=4 key=0|com.bank.sms|101|null|10001: Notification(flags=AUTO_CANCEL))
                android.title=String (短信验证码)
                android.text=String (您的验证码为 839201，尾号卡 6228480012345678901 请勿泄露)
    NotificationRecord(0x222: pkg=com.xiaomi.smarthome user=UserHandle{0} id=102 tag=null importance=3 key=x: Notification(flags=AUTO_CANCEL|GROUP_SUMMARY))
                android.title=SpannableString (新消息 GroupSummary)
                android.text=String (summary)
    NotificationRecord(0x333: pkg=com.music.player user=UserHandle{0} id=103 tag=play importance=2 key=y: Notification(flags=ONGOING_EVENT|NO_CLEAR))
                android.title=String (正在播放)
                android.text=String (晴天 - 周杰伦)
`
	// Default: skip GROUP_SUMMARY and ONGOING_EVENT, redact OTP & card number
	items := parseNotificationDump(sample, 10, false, true)
	if len(items) != 1 {
		t.Fatalf("expected 1 notification, got %d: %+v", len(items), items)
	}
	if items[0].Package != "com.bank.sms" {
		t.Fatalf("unexpected package: %+v", items[0])
	}
	if strings.Contains(items[0].Text, "839201") || strings.Contains(items[0].Text, "6228480012345678901") {
		t.Fatalf("sensitive numbers were not redacted: %s", items[0].Text)
	}
	if !strings.Contains(items[0].Text, "[REDACTED_OTP]") || !strings.Contains(items[0].Text, "[REDACTED_NUM]") {
		t.Fatalf("missing redaction placeholders: %s", items[0].Text)
	}

	// Include ongoing & raw text
	itemsAll := parseNotificationDump(sample, 10, true, false)
	if len(itemsAll) != 2 {
		t.Fatalf("expected 2 notifications with includeOngoing=true, got %d", len(itemsAll))
	}
	if !strings.Contains(itemsAll[0].Text, "839201") || !itemsAll[1].Ongoing {
		t.Fatalf("unexpected raw/ongoing items: %+v", itemsAll)
	}
}

func TestCriticalSystemPackageProtection(t *testing.T) {
	for _, p := range []string{"android", "com.android.systemui", "com.miui.home", "com.android.providers.settings"} {
		if !isCriticalSystemPackage(p) {
			t.Fatalf("expected %s to be protected as critical system package", p)
		}
	}
	if isCriticalSystemPackage("com.microsoft.emmx") {
		t.Fatal("com.microsoft.emmx must not be critical system package")
	}
}

func TestWaitForTextAndGuardAbort(t *testing.T) {
	be := NewShellBackend("", 2*time.Second)
	defer be.StopMicroKernel("test cleanup")

	// Simulate microkernel returning Loading on poll 1 and Ready on poll 2+
	be.kernel.cmdFactory = func(_ string, _ bool) *exec.Cmd {
		return exec.Command("/bin/sh", "-c", `
			n=0
			while IFS= read -r line; do
				n=$((n+1))
				if [ "$n" -eq 1 ]; then
					printf '{"ok":true,"pkg":"com.demo.app","w":1080,"h":2400,"rot":0,"nodes":[{"cls":"android.widget.TextView","t":"Loading...","b":[0,0,500,100],"f":"V"}]}\n'
				else
					printf '{"ok":true,"pkg":"com.demo.app","w":1080,"h":2400,"rot":0,"nodes":[{"cls":"android.widget.Button","t":"Claim Reward","b":[100,200,500,320],"f":"CV"}]}\n'
				fi
			done
		`)
	}

	res, err := be.WaitFor(context.Background(), WaitOptions{
		Text:      "claim reward",
		TimeoutMs: 2000,
		PollMs:    100,
	}, nil)
	if err != nil {
		t.Fatalf("WaitFor failed: %v", err)
	}
	if !res.Matched || res.Polls < 2 || res.UITree == nil {
		t.Fatalf("expected match on poll >= 2, got %+v", res)
	}

	// Guard abort must immediately fail WaitFor
	var blocked atomic.Bool
	blocked.Store(true)
	_, err = be.WaitFor(context.Background(), WaitOptions{
		Text:      "never",
		TimeoutMs: 2000,
		PollMs:    100,
	}, func() (bool, string) {
		if blocked.Load() {
			return true, "guarded app active"
		}
		return false, ""
	})
	if err == nil || !strings.Contains(err.Error(), "guarded app active") {
		t.Fatalf("expected immediate guard error, got %v", err)
	}
}
