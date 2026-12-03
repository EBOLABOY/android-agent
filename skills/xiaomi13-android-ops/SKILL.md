---
name: xiaomi13-android-ops
description: >-
  小米 13 无头 Android 远程控制脚手架（v1.4.4）、隐藏离屏虚拟屏、内核 eBPF TLS 明文抓包与 LSPosed 声明式逆向/调优操作技能。
  当用户要求操控小米 13 手机、在虚拟屏后台静默跑任务、抓包分析某 App 联网 API 接口、反编译 APK 或用 LSPosed 隐藏广告/追踪方法/开启 WebView 调试时激活此技能。
  整合 xiaomi13 MCP Server（31 个原子原语，127.0.0.1:8765）、VirtualDisplay（balanced/eco/hd 三档）、eCapture v2.12.0 零证书内核抓包（phone_net_capture）与 tweakctl + jadx + D8 逆向套件。
---

# 小米 13 Android 控制、离屏虚拟屏、eBPF 抓包与逆向技能（`v1.4.4`）

本技能定义操作小米 13（`fuxi`，HyperOS 3 / Android 16 / KernelSU 3.3.1，单模块 `/data/adb/modules/android_agent`）的标准工程工作流，遵循**远程大脑 + 手机端极简原子原语**架构。

## 架构与连接信息

- **MCP Server**：`xiaomi13`（已全局注册至 Antigravity / Codex CLI / Claude Code，桥接脚本 `/usr/local/bin/xiaomi13-mcp-bridge`），底层经 `phone-agent-tunnel.service` 隧道连接手机 `127.0.0.1:8765/mcp`（Bearer Token 存于 `/root/.config/android-scaffold/token`，`0600`，严禁打印）。`v1.4.2` 起在活跃虚拟屏上遇 HyperOS Greezer 冻结 CDP 目标时，自动通过 `am start --display <vd>` 触发系统正常解冻并重试（不直接改写 `cgroup.freeze`，不触碰主屏与受保护应用）。
- **独立双守护进程**：
  - `bin/agentd`（`127.0.0.1:8765`）：MCP 控制脚手架，受 Guard 风控自动暂停保护。
  - `bin/ksu-sshd`（`:2222`）：仅公钥认证 SSH/SFTP + loopback 转发，与 `agentd` 完全故障隔离；通过 `ssh phone`（局域网）或 `ssh phone-ts`（Tailscale）访问。
  - `bin/ecapture`（`v2.12.0`）：按需启动的内核 eBPF BoringSSL 抓包器，空闲 0 内存占用。
- **核心仓库**：`/root/android-agent`（同步推送至 `EBOLABOY/android-agent`）。

## 安全与风控红线

1. **先查状态，尊重 Guard**：操作前先调用 `phone_status`；若 `guard.state != "active"`（例如 `com.tencent.tmgp.sgame`、`com.android.bankabc` 等受保护应用活跃），**立即停止**，绝不强杀受保护应用或绕过 Guard。
2. **禁止触碰高敏应用**：绝不对银行、支付（农行、支付宝、微信支付、云闪付等）或反作弊游戏执行 Hook、抓包、自动化或 `tweakctl`。
3. **禁止绕过验证**：遇 CAPTCHA / 滑块 / 人机验证 / 生物识别 / 登录弹窗立即中止并交回用户。
4. **绝不重启手机**：热更 `agentd` 仅替换二进制并重启单进程；更新 LSPosed APK 用 `pm install -r`；**绝不执行 `reboot` 或重启 `system_server`**。
5. **默认脱敏**：保持 `phone_notifications_list` 与 `phone_net_capture` 默认脱敏开启，严禁输出完整 Token/Cookie/密码/OTP。

---

## 能力一：分层操控策略（优先低开销、零打扰）

按以下优先级选择手段：
1. **隐藏离屏虚拟屏（推荐，后台任务首选）**：
   - 调用 `phone_vdisplay_create(preset=...)` 创建隐藏虚拟屏（`OWN_DISPLAY_GROUP | ALWAYS_UNLOCKED | DESTROY_CONTENT_ON_REMOVAL | TRUSTED`），获得 `display_id`；结束务必调用 `phone_vdisplay_destroy()`。
   - **三档平衡预设（Xiaomi 13 真机实测）**：
     | `preset` | 分辨率 & DPI | 显存/带宽 | 抓帧耗时 | JPEG 体积 | 适用场景 |
     | :--- | :--- | :---: | :---: | :---: | :--- |
     | **`balanced`（默认）** | `720×1600 @ 300dpi` | -56% | **42 ms** | ~59 KB | 通用 AI 视觉 + 触控（与默认 `screenshot_width=720` 1:1 免缩放） |
     | **`eco`** | `540×1200 @ 220dpi` | -75% | **18 ms** | ~38 KB | 纯 CDP / 轻量巡检（最省 GPU 与流量） |
     | `hd` | `1080×2400 @ 440dpi` | 基准 | — | — | 仅精细小字排障时按需使用 |
   - **虚拟屏注意事项**：
     - 将 `display_id` 透传给 `phone_launch_app`、`phone_open_deeplink`、`phone_screenshot`、`phone_tap`、`phone_double_tap`、`phone_long_press`、`phone_swipe`、`phone_keyevent`、`phone_input_text`、`phone_tap_and_type`、`phone_foreground_app`。
     - **切勿在虚拟屏任务中调用 `phone_ui_tree` / `phone_tap_node` / `uiautomator dump`**（它们面向 Display #0，可能误触用户主屏）。
     - 若 App 已在 Display #0 有活跃任务栈，需先 `phone_stop_app` 再在 `display_id` 冷启动，才能绑定到虚拟屏。
     - `eco` 模式下 `coord_space="image"` 画布为 `540×1200`（不放大到 720），所有硬编码参考坐标需按 `(coord_w/720, coord_h/1600)` 缩放。
2. **WebView / 浏览器 CDP（~20ms DOM 直控，0 截屏）**：
   - `cdp_list_sockets` → `cdp_list_targets(socket=...)` → `cdp_command`（Edge 为 `@chrome_devtools_remote`，已加 LSPosed 作用域的 App 如 Bing/京东为 `@webview_devtools_remote_<pid>`）。
3. **主屏原生 UI 操控（仅当用户明确要求操作主屏或页面必须依赖主屏 `ui_tree` 时）**：
   - 优先 `phone_ui_tree`（`<50ms`）+ `phone_tap_node` / `phone_scroll_node` / `phone_tap_and_type`。
   - 需要视觉辅助时用 `phone_screenshot(annotate=true)`（Set-of-Mark 编号 `[id]` 直映 `phone_tap_node`）或 `crop=[x1,y1,x2,y2]` 局部放大；用 `phone_wait_for` 替代盲等 `sleep`。

---

## 能力二：按需内核 eBPF HTTPS 明文抓包（`phone_net_capture`）

无需安装用户态 CA 证书、无需配置 VPN/MITM 代理、不与 `sing-box` 冲突，直接在内核 BoringSSL uprobe 层捕获指定 App 的明文 HTTP/1.1 & HTTP/2 请求与响应：

```text
phone_net_capture(
  package="com.example.app",
  duration_sec=12,            # 默认 10s，上限 30s，超时或 Guard 触发自动 SIGKILL
  launch_on_display=true,     # 可选：自动在隐藏虚拟屏冷启动目标 App 抓首屏 API，不打扰主屏
  redact_sensitive=true       # 默认 true：自动脱敏 Authorization / Cookie / Token / 手机号 / OTP
)
```

- 底层自动按目标包名 UID 过滤并挂载 `/apex/com.android.conscrypt/lib64/libssl.so`（Android App）或 `/system/lib64/libssl.so`（系统 CLI），使用 `ecapture tls --text-source hook -b 2`（Android 13+/5.15 GKI non-CO-RE 字节码）。
- 抓包结果自动聚合为结构化 `events`（`method`、`url`、`host`、`status`、`headers`、`body_preview`），可直接用于接口分析与快速自动化方案设计。

---

## 能力三：APK 反编译与 LSPosed 声明式调优（`tweakctl` + `jadx` + `D8`）

手机端已安装 `Agent Tweak & WebView Debug v2.0.0`（`com.agent.webviewdebug`，仅 17 KB 纯 Java LSPosed 模块），读取目标 App 私有沙盒规则 `<dataDir>/files/.ag_tweak.json`（SELinux 上下文 `u:object_r:app_data_file:s0`，零 SELinux 拒绝），内置银行/游戏硬编码黑名单。

### 宿主机工具链
- `jadx 1.5.7`：`/usr/local/bin/jadx`
- Google `D8 8.9.35`：`/opt/android-d8/r8.jar`
- 规则管理 CLI：`/usr/local/bin/tweakctl`（源码：[tweakctl.py](file:///root/android-agent/scripts/tweakctl.py)）

### 标准分析与调优流程
```bash
# 1. 拉取目标 APK 并反编译（产物默认在 /tmp/apk_re/<pkg>/src）
tweakctl pull-apk <package> --decompile

# 2. 编写声明式规则 JSON（支持 webview_debug / hide_views / suppress_dialogs / trace_methods / override_return）
tweakctl set <package> rules.json

# 3. 重启目标 App 使规则生效（约 2 秒，无需重启手机）
tweakctl restart <package>

# 4. 查看方法调用追踪日志（写入 <dataDir>/files/.ag_trace.log，512KB 自动轮转）
tweakctl trace <package> --tail 80

# 5. 清理规则与追踪日志（恢复默认仅 webview_debug: true）
tweakctl clear <package>
```

> 注：通过 SSH 传输文件到 `ksu-sshd` 时使用 `tar` 或 `cat | ssh phone-ts 'cat > dst'`（`ksu-sshd` 提供 SFTP 子系统，不支持传统 `scp -O`）。
