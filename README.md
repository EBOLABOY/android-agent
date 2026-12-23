# Android Control Scaffold (`v1.5.0`)

Headless KernelSU remote-control scaffold for Android (tested on Xiaomi 13 / HyperOS / Android 16).

**Design philosophy**: Keep the **brain on the remote host** (AI agents, MCP clients, Python skill runners) and keep the **phone side ultra-minimal**: zero on-device LLM, zero chat WebUI, zero local memory/workflows, zero outbound internet requests.

---

## Architecture (Single Module, Isolated Dual-Daemon)

One KernelSU module (`/data/adb/modules/android_agent`) supervises two isolated static ARM64 Go daemons with independent watchdogs:

| Daemon | Role | Bind | Dependencies | Fault Domain |
| :--- | :--- | :--- | :--- | :--- |
| `bin/agentd` | **Control Scaffold (MCP Server)** — UI Tree, evdev touch, JPEG screenshots, clipboard, DeepLinks, CDP, Guard | `127.0.0.1:8765` (loopback only) | Go stdlib only | Pauses listener & microkernel automatically when a guarded app (game/bank) is active |
| `bin/ksu-sshd` | **Out-of-Band Transport** — Public-key-only SSH, SFTP, and loopback-only `direct-tcpip` port forwarding | `:2222` (CIDR allowlisted) | `x/crypto/ssh`, `pkg/sftp` | Completely isolated from `agentd` restarts and Guard pauses — never locks you out |
| `bin/ecapture` | **On-Demand Kernel eBPF TLS Capture** (`v2.12.0`) — Zero-CA BoringSSL plaintext capture (`--text-source hook -b 2`) | None (on-demand CLI only, 0 idle RAM) | Prebuilt ARM64 binary | Runs only during bounded `phone_net_capture` window (≤30s), immediately killed on Guard or timeout |

### Runtime Data Layout on Device (`/data/adb/android_agent/`)
```text
/data/adb/android_agent/
├── config.json              # Scaffold config (Bearer token, guard_packages, screenshot defaults)
├── agentd.log               # Auto-rotated (2 MB)
├── run/                     # PID files (agentd, sshd, and their independent watchdogs)
└── ssh/
    ├── ssh_host_ed25519_key # Auto-generated once, preserved across upgrades
    ├── authorized_keys      # Authorized root Ed25519/RSA public keys
    ├── sshd.conf            # Optional LISTEN_ADDR / ALLOW_CIDRS overrides
    └── sshd.log             # Auto-trimmed (512 KB)
```

---

## MCP Scaffold Primitives (`POST /mcp`)

All endpoints require `Authorization: Bearer <token>` and enforce Host/Origin DNS-rebinding checks.

### v1.5.0 interaction upgrades

- **Coordinate default**: `coord_space` now defaults to `norm1000` (`0..1000` mapped to the target display's current logical width/height, including rotation and `display_id`). `image` and `physical` remain supported; pass `physical` explicitly for legacy physical coordinates.
- **Post-action state (fast by default)**: `phone_tap`, `phone_swipe`, `phone_tap_and_type`, `phone_keyevent` and `phone_key` accept `return_state` (`auto|none|diff|tree|screenshot`, default `auto`) and `settle_ms`. `auto` adaptively polls: returns early once a changed tree is stable (small updates like calculator keys), waits through slow page transitions until a usable tree exists instead of degrading at 350ms, confirms no-change after ~350ms, and uses an 800ms maximum window. `none` is the fastest inject-only path (`settle_ms` default 0) for callers doing their own CDP/screenshot verification; explicit `diff`/`tree`/`screenshot` keep the fixed 350ms settle. The state arrives in the same response, avoiding an extra sensing round-trip.
- **Tap marker**: `phone_screenshot` accepts `mark_last_tap` (default `true`) and draws a light-red crosshair at the latest tap location.
- **Incremental ScreenDiff**: `phone_ui_tree` returns a full tree on the first frame, package/activity change, or when >50% of nodes changed; otherwise it emits only `+`/`~`/`-` lines. Pass `full=true` to force a full tree. Node IDs always reference the current tree.
- **LoopGuard**: three identical/ineffective/failed calls in a row inject a corrective warning; six trip a loop-guard error.
- **Protected screens**: screenshots returning an all-black 32×32 grid or a secure-window error surface `protected_screen: true` / `need_user_takeover: true` and ask the caller to stop.
- **Profiles**: `agentd --profile=gui|full` (default `full`). `gui` exposes 12 high-frequency GUI/virtual-display/app tools and hides capture/CDP/clipboard/notification/low-level tools.
- **Tool annotations**: every MCP tool carries `annotations.readOnlyHint`; read-only calls inside a JSON-RPC batch execute concurrently while state-changing calls are serialized. The stdio bridge supports concurrent requests and batch arrays with a 60s default HTTP timeout.
- **Virtual displays**: in-memory JPEG capture (default quality 78, no `vd_frame.raw`), per-display UI trees/wait/annotation/`node_id` actions, reflective `InputManager` touch/key injection with `cmd input` fallback, appops audio muting + crash recovery, and overflow pull-back to the virtual display.
- **Chinese input safety**: clipboard paste saves/restores the previous clipboard; `phone_tap_and_type` with `node_id` reads the node back after ~150ms and reports `verified: true/false`.

- **Status & Guard**: `phone_status` (includes zero-fork sysfs battery/screen/rotation/Wi-Fi state + `virtual_display` status), `agent_pause`, `agent_resume`
- **Offscreen VirtualDisplay (Zero-Disturbance Background Execution)**: `phone_vdisplay_create(preset="balanced"|"eco"|"hd")`, `phone_vdisplay_destroy` — creates a hidden `OWN_DISPLAY_GROUP + ALWAYS_UNLOCKED + DESTROY_CONTENT_ON_REMOVAL` VirtualDisplay backed by `ImageReader` (zero main-screen disruption even when physical screen is off/locked; auto-recreates cleanly when switching presets):
  - `balanced` (**default**): `720×1600 @ 300dpi` (`384×853 dp`, 1:1 with `screenshot_width=720`, -56% RGBA RAM, ~42ms on-device capture, ~59 KB JPEG)
  - `eco`: `540×1200 @ 220dpi` (`393×873 dp`, 1:1 no-resize, -75% RGBA RAM, ~18ms on-device capture, ~38 KB JPEG)
  - `hd`: `1080×2400 @ 440dpi` (on-demand full resolution)
  Pass `display_id` to `phone_launch_app`, `phone_open_deeplink`, `phone_screenshot`, `phone_tap`, `phone_double_tap`, `phone_long_press`, `phone_swipe`, `phone_keyevent`, `phone_input_text`, `phone_tap_and_type`, `phone_foreground_app`.
- **Observation & Sync**: `phone_ui_tree` (`<50ms` in-memory UiAutomation), `phone_screenshot` (supports `annotate=true` Set-of-Mark `[id]` boxes and `crop=[x1,y1,x2,y2]`), `phone_wait_for` (on-device ~180ms UI polling), `phone_foreground_app`, `phone_notifications_list` (with local OTP/card PII redaction)
- **Interaction (4-Rotation Evdev)**: `phone_tap`, `phone_double_tap`, `phone_tap_node`, `phone_scroll_node`, `phone_long_press`, `phone_swipe`, `phone_keyevent`, `phone_input_text`, `phone_tap_and_type`
- **Clipboard & App Lifecycle**: `phone_clipboard_set`, `phone_clipboard_get` (optional PII redaction), `phone_list_apps`, `phone_launch_app`, `phone_stop_app`, `phone_open_deeplink`, `post_notification`
- **Browser / WebView CDP & Network Capture**: `cdp_list_sockets`, `cdp_status`, `cdp_list_targets`, `cdp_command`, `phone_net_capture` (on-demand zero-CA eBPF BoringSSL capture by package UID, optional `launch_on_display` offscreen cold-start capture, redacts auth headers/tokens/OTPs by default)

Minimal HTTP health/guard endpoints: `GET /health`, `GET /api/v1/status`, `POST /api/v1/pause`, `POST /api/v1/resume`.

---

## Build & Package

```bash
./scripts/build.sh
```

This runs:
1. Single-`classes.dex` assembly of `cliphelper.jar` (`AgentClip` + `AgentKernel` + `VDisplayHelper`; no `classes2.dex`)
2. Full host unit & race tests (`go test -v -race ./...`, including `agentd` MCP/backend/guard/CDP and `ksu-sshd` auth/CIDR/loopback-forward tests)
3. Static `linux/arm64` cross-compilation of `ksu-module/bin/agentd` and `ksu-module/bin/ksu-sshd`
4. ELF static linkage verification
5. Flashable KernelSU module packaging (`dist/android-scaffold-v1.5.0.zip`)

---

## Remote Access Pattern (Zero-ADB)

Forward the phone's loopback MCP port over the encrypted SSH tunnel (works over LAN or Tailscale):

```bash
ssh -N -L 127.0.0.1:8765:127.0.0.1:8765 root@<phone-ip> -p 2222
```

Remote automation skills (`skills/ms-rewards-daily`, `skills/jd-daily`, `skills/xiaomi13-android-ops`) or any remote MCP client (Antigravity, Codex CLI, Claude Code, Cursor via `scripts/xiaomi13-mcp-bridge`) then talk directly to `http://127.0.0.1:8765/mcp` (defaulting to hidden VirtualDisplay `balanced` mode for daily tasks).

---

## Declarative LSPosed Tweak & Debug Kit (`lsposed-webview-debug`, `v2.0.0`)

A lightweight (`~17 KB`) pure-Java LSPosed module built with `javac` + Google `D8` + `aapt2` (zero Gradle):

- **SELinux-native sandbox rules**: reads `<dataDir>/files/.ag_tweak.json` (`0600`, app-UID owned) and writes trace output to `<dataDir>/files/.ag_trace.log` (auto-rotated at 512 KB).
- **Backward-compatible**: if `.ag_tweak.json` is absent, defaults to `webview_debug: true`.
- **Supported declarative rules**:
  - `webview_debug`: force-enable WebView DevTools debugging
  - `hide_views`: hide views by `id/<entry_name>` or View class substring (`View.GONE`)
  - `suppress_dialogs`: suppress exact `Dialog` subclasses on `show()`
  - `trace_methods`: trace method arguments, return values, duration, and optional stack frames
  - `override_return`: replace return values of local getter/flag methods
- **Host workflow (`scripts/tweakctl.py` / `tweakctl`)**:
  ```bash
  tweakctl pull-apk <pkg> --decompile   # Pull APK over SSH and decompile with jadx
  tweakctl set <pkg> rules.json         # Push rules with matching UID & SELinux context
  tweakctl restart <pkg>                # Force-stop and relaunch to apply (~2s)
  tweakctl trace <pkg> --tail 80        # Inspect method trace output
  tweakctl clear <pkg>                  # Clean rules and trace logs
  ```
