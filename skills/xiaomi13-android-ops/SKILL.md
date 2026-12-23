---
name: xiaomi13-android-ops
description: >-
  小米 13 无头 Android 远程控制脚手架（v1.5.0）：norm1000 坐标、ScreenDiff、return_state、Guard、eCapture 与 LSPosed 调优。
  当用户要求操控小米 13、虚拟屏静默任务、抓普通 App 联网 API、反编译 APK 或调试 WebView / LSPosed 规则时激活。
  整合 xiaomi13 MCP Server（full 33 / gui 12 工具，127.0.0.1:8765）、VirtualDisplay（balanced/eco/hd）、eCapture v2.12.0 与 tweakctl + jadx + D8。
---

# 小米 13 Android 控制、离屏虚拟屏与抓包技能（`v1.5.0`）

本技能操作小米 13（`fuxi`，HyperOS 3 / Android 16 / KernelSU 3.3.1，单模块 `/data/adb/modules/android_agent`），遵循**远程大脑 + 手机端极简原语**架构。

## 架构与连接信息

- **MCP Server**：`xiaomi13`，桥接脚本 `/usr/local/bin/xiaomi13-mcp-bridge`（仓库 `scripts/xiaomi13-mcp-bridge`），经 `phone-agent-tunnel.service` 隧道连手机 `127.0.0.1:8765/mcp`。Bearer Token 在 pve `/root/.config/android-scaffold/token`（`0600`，严禁打印）。桥接支持并发请求、JSON-RPC Batch 与默认 60s 超时。
- **独立双守护进程**：`bin/agentd`（仅回环 `:8765`，受 Guard 自动暂停）；`bin/ksu-sshd`（`:2222`，仅公钥 SSH/SFTP + loopback 转发，与 agentd 故障隔离）；`bin/ecapture` 按需启动，空闲 0 内存。
- **工具 Profile**：`agentd --profile=full`（默认，33 工具）与 `--profile=gui`（12 个高频 GUI/虚拟屏/App 工具，隐藏 ecapture/CDP/剪贴板/通知等低层工具）。
- **核心仓库**：`/root/android-agent`（同步至 `EBOLABOY/android-agent`）。

## 安全与风控红线

1. **先查状态，尊重 Guard**：操作前先调 `phone_status`；若 `guard.state != "active"`（如 `com.tencent.tmgp.sgame`、`com.android.bankabc` 活跃），**立即停止**，绝不强杀受保护应用或绕过 Guard。
2. **禁止触碰高敏应用**：绝不对银行、支付、反作弊游戏执行 Hook、抓包、自动化或 `tweakctl`。
3. **禁止绕过验证**：遇 CAPTCHA / 滑块 / 人机验证 / 生物识别 / 登录弹窗立即中止并交回用户。
4. **绝不重启手机**：热更 agentd 仅替换二进制并重启单进程；绝不 `reboot` 或重启 `system_server`。
5. **默认脱敏**：`phone_notifications_list` 与 `phone_net_capture` 默认脱敏，严禁输出完整 Token/Cookie/密码/OTP。
6. **受保护页面交接**：截图返回 `protected_screen: true` / `need_user_takeover: true`（全黑网格或安全窗口错误）时立即停止自动化并交回用户。

## 能力一：分层操控（低开销、零打扰）

1. **隐藏离屏虚拟屏（后台任务首选）**
   - `phone_vdisplay_create(preset=...)` 创建 `OWN_DISPLAY_GROUP | ALWAYS_UNLOCKED | DESTROY_CONTENT_ON_REMOVAL | TRUSTED` 虚拟屏，结束必须 `phone_vdisplay_destroy()`。
   - 三档预设：`balanced` 默认 `720×1600@300dpi`（~42ms 抓帧、~59KB）；`eco` `540×1200@220dpi`（最省 GPU，~18ms）；`hd` `1080×2400@440dpi`（精细小字按需）。
   - 将 `display_id` 透传至 `phone_launch_app`、`phone_open_deeplink`、`phone_screenshot`、`phone_tap`、`phone_double_tap`、`phone_long_press`、`phone_swipe`、`phone_keyevent`、`phone_input_text`、`phone_tap_and_type`、`phone_foreground_app`、`phone_ui_tree`、`phone_wait_for`、`phone_tap_node`、`phone_scroll_node`。
   - 虚拟屏现已支持 **UI 树 / 等待 / 标注截图 / node_id 点击输入**（AgentKernel 用 `getWindowsOnAllDisplays` 按 display_id 取窗口；Go 端按 display 维护节点缓存与编号）。若目标 App 已在 Display #0 活跃，仍建议先停止再冷启动以绑定到虚拟屏。
   - `screenshot(annotate=true)` 的编号来自目标屏 UI 树；`vdisplay` 帧由 `VDisplayHelper` 在内存压缩为 JPEG（默认质量 78）经管道返回，不落盘 `vd_frame.raw`。虚拟屏触控优先走 `InputManager.injectInputEvent`（设置 displayId），失败自动回退 `/system/bin/cmd input -d`。
   - 虚拟屏启动 App 时按包名记录托管状态并静音（appops `PLAY_AUDIO` / `TAKE_AUDIO_FOCUS`）；`phone_vdisplay_destroy`、Guard 暂停或 daemon 异常重启后自动恢复原 appops 模式。若任务溢出到 Display #0，自动 `am task move-root-task-to-display` 拉回。
2. **WebView / 浏览器 CDP（~20ms DOM 直控）**：`cdp_list_sockets` → `cdp_list_targets` → `cdp_command`（Edge 为 `@chrome_devtools_remote`，LSPosed 作用域 App 为 `@webview_devtools_remote_<pid>`）。
3. **原生 UI 操作**：优先 `phone_ui_tree` + `phone_tap_node` / `phone_scroll_node` / `phone_tap_and_type`；视觉辅助用 `phone_screenshot(annotate=true)` 或 `crop=[x1,y1,x2,y2]`；用 `phone_wait_for` 替代盲等。

## 交互协议（v1.5.0 新增）

- **坐标系**：`coord_space` 默认 **`norm1000`**，`x,y ∈ [0,1000]` 按目标屏当前宽高映射（自动适配主屏横竖屏、虚拟屏与 `display_id`）；越界报错。`"image"`（截图相对坐标）与 `"physical"` 仍兼容。旧硬编码物理坐标须改用 `norm1000` 比例或显式 `"physical"`。
- **单次动作返回状态**：`phone_tap`、`phone_swipe`、`phone_tap_and_type`、`phone_keyevent`、`phone_key` 支持 `return_state: "none"|"diff"|"tree"|"screenshot"`（默认 `"diff"`）与 `settle_ms`（默认 350，0..5000）。动作后在**同一响应**附最新状态，无需再额外调用一次感知；若目标屏无 UI 树，`diff` 自动降级为 `none`（元数据会标明），指定 `screenshot` 时仍返回截图。`return_state="screenshot"` 会自动带最近点击准星。
- **点击准星**：`phone_screenshot(width, quality, annotate, mark_last_tap=true, display_id=...)` 默认在最近一次 tap/double_tap/long_press/tap_node/tap_and_type 位置画淡红十字准星，辅助模型纠偏；`mark_last_tap=false` 可关闭。
- **增量 ScreenDiff**：`phone_ui_tree(display_id, full=false, ...)` 首帧/页面包名或 Activity 切换/变更节点占比 >50% 时自动返回全量树；否则只返回 `+` 新增、`~` 变化、`-` 消失行；无变化返回 `ScreenDiff: no changes (N nodes)`。`full=true` 可强制全量。**节点的 `[id]` 始终对应当前最新树**，可直接用于 `phone_tap_node` / `phone_tap_and_type(node_id)`。
- **LoopGuard**：按 `tool + normalized_args + screenHash` 统计重复调用、连续无界面变化（noEffect）与连续失败；连续 3 次在结果中注入纠偏提示，6 次熔断返回错误。收到 `LoopGuard:` 时停止原调用，先看 `phone_ui_tree` / `phone_screenshot` 或换策略。
- **中文输入与验证**：文本输入走剪贴板时先暂存原剪贴板，粘贴后恢复；`phone_tap_and_type(node_id=...)` 在粘贴后约 150ms 回读目标节点文本并返回 `verified: true/false`（不能回读时会附说明）。

## 能力二：按需内核 eBPF HTTPS 抓包（`phone_net_capture`）

适用于**普通 App** 的 API 调试，不适用于 Guard 黑名单中的银行/反作弊游戏。无需用户 CA 或 MITM，按 UID 挂 BoringSSL uprobe，抓 HTTP/1.1 & HTTP/2 明文：

```text
phone_net_capture(package="com.example.app", duration_sec=12, launch_on_display=true, redact_sensitive=true)
```

`duration_sec` 默认 8、上限 30；Guard 触发或超时会 SIGKILL。结果聚合为 `events`（`method`、`url`、`host`、`status`、`headers`、`body_preview`）。对 `com.tencent.tmgp.sgame` 及银行/支付包会拒绝。

## 能力三：APK 反编译与 LSPosed 声明式调优

手机端 `Agent Tweak & WebView Debug v2.0.0` 读取 `<dataDir>/files/.ag_tweak.json`，写入 `<dataDir>/files/.ag_trace.log`，内置银行/游戏黑名单。宿主机 `tweakctl`（`/usr/local/bin/tweakctl`，配合 `jadx` 与 D8）支持 `pull-apk <pkg> --decompile`、`set <pkg> rules.json`、`restart <pkg>`、`trace <pkg> --tail 80`、`clear <pkg>`；规则类型：`webview_debug`、`hide_views`、`suppress_dialogs`、`trace_methods`、`override_return`。

> 通过 SSH 向 `ksu-sshd` 传输文件用 `tar` 或 `cat | ssh phone-ts 'cat > dst'`（SFTP 子系统，不支持 `scp -O`）。
