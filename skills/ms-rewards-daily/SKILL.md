---
name: ms-rewards-daily
description: >-
  小米 13 微软积分（Microsoft Rewards）每日全自动离屏任务执行技能。
  当用户要求“刷微软积分”、“做今日 Rewards 任务”、“跑一下 Edge 和 Bing 积分”、“执行每日积分任务”时激活此技能。
  通过手机端 android-agent MCP Server（127.0.0.1:8765，经 SSH 隧道直连）在隐藏虚拟屏（默认 balanced 720×1600@300dpi，零打扰主屏、息屏/锁屏可跑）内联动 Edge CDP 与 Bing App WebView CDP，
  单次会话自动完成 Dashboard Daily Set 每日三件套、Keep earning 额外积分卡（点击卡 + 拼图卡识别）、在必应上浏览、月度积分打孔卡（+50）与 Dashboard Ready to claim 奖励领取、Bing App 每日签入及按需补齐阅读以赚取（30/30）。
---

# Microsoft Rewards 每日积分自动化技能（小米 13 · 虚拟屏静默版）

通过小米 13 上运行的 KernelSU Go Daemon（本机隧道 `http://127.0.0.1:8765/mcp`，Token 自动读取 `/root/.config/android-scaffold/token`）在**隐藏离屏虚拟屏（VirtualDisplay）**内完成每日全部微软积分任务，全程不抢占主屏（Display #0），息屏或锁屏状态也可运行。核心自动化脚本位于：[rewards_runner.py](./scripts/rewards_runner.py)。

## 安全红线与积分规则

1. **人机验证 / 登录拦截即停**：脚本在每次页面加载后会检测 CAPTCHA /「Verify you are human」/「人机验证」；一旦触发或要求登录，**立即中止**并交由用户在手机上亲自完成，绝不尝试绕过。
2. **尊重风控守护（Guard）**：若 `phone_status` 显示 `guard.state != "active"`（如王者荣耀/农行等受保护应用活跃或手动暂停），**立即中止**，绝不强杀或绕过。
3. **默认隐藏虚拟屏执行（零打扰）**：
   - 除只读 `status` 外，所有任务子命令**默认自动创建并销毁隐藏虚拟屏**（`balanced` 档位：`720×1600 @ 300dpi`，与截图宽度 1:1 免缩放、GPU/内存省 56%）。
   - 可传 `--vd-preset eco`（`540×1200 @ 220dpi`，省 75%，脚本自动按比例换算全部触控坐标）或 `--vd-preset hd`（`1080×2400 @ 440dpi`）。
   - 如需在主屏执行排障（例如需要用户肉眼观察），显式传入 `--physical-display`。
   - 虚拟屏模式下绝不调用面向主屏的 `phone_ui_tree` / `phone_tap_node`，彻底杜绝误触 Display #0。
4. **不同问答类型的计分规则（重要）**：
   - **每日投票（Daily Poll, +10）**：无对错，任选一项即得 10 分（脚本自动完成）。
   - **极速问答（Supersonic / Warpspeed / Lightspeed Quiz, +30）**：答错不扣分，但需点中正确选项过关拿满 30 分（脚本自动检测并点击“下一题”推进，拿满即止）。
   - **二选一测验（This or That, +50）**：**每答对 1 题 +5 分，答错 0 分且不可重选！** 脚本检测到 `This or That` 时绝不盲点，会列入 `interactive_tasks`，由 Agent 审题后使用 `edge-quiz-inspect` / `edge-quiz-click` 精准点击正确答案。
5. **阅读新闻触发积分要点（0 截屏 WebView CDP 直控）**：Bing App「阅读以赚取（30/30）」**仅支持纯文字新闻**，视频卡片（`/vi-` / 含 `▶` 图标）不计分。`必应 (com.microsoft.bing)` 已启用 `Agent Tweak & WebView Debug`，脚本自动通过 `@webview_devtools_remote_<pid>` 递归穿透 MSN Shadow DOM，只挑 `a.heading[href*="/ar-"]` 纯文字新闻点击并滑底（**0 截屏、0 视频误触**）；未开启时自动回退到本地 `PIL+numpy` 像素识图过滤。
6. **避开主屏悬浮窗 & 类人随机抖动**：Bing App 滑动统一在安全中左区域执行并附带 `±18px / ±35ms` 类人随机抖动，忽略 `com.server.auditor.ssh.client` 焦点。
7. **不擅自激活第三方促销**（Discord Nitro、盗贼之海等），**绝不执行 `reboot` 或重启 `system_server`**。

---

## 标准执行流程

### Step 0：前置健康与电量检查（只读，不创建虚拟屏）

```bash
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py status
```

- 直接从内核 `sysfs` 读取 `battery_percent`、`guard.state` 与 `virtual_display` 状态（零 ADB / SSH 开销）。
- 若 `guard.state != "active"`：向用户说明原因并停止。
- 若手机电量 `< 10%`：提醒用户留意充电。

### Step 1：一键离屏跑完今日全套微软积分（推荐）

在**单次虚拟屏生命周期**内依次完成 Edge CDP 全套任务、Bing 每日签入、按缺口自动补齐阅读以赚取（`30/30` 满则自动跳过），结束自动销毁虚拟屏：

```bash
# 推荐：默认 balanced 档位（720x1600@300dpi）隐藏虚拟屏一键完成
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py daily

# 极省资源模式（540x1200@220dpi，自动换算坐标）
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py --vd-preset eco daily

# 若需同时一键跑完 微软积分 + 京东农场/京豆（同样默认虚拟屏静默执行）：
python3 /root/android-agent/scripts/daily_all.py
```

> **架构分工说明**：每日必应搜索已交由 NAS（`192.168.100.3` `/vol1/1000/Docker/rewards-farmer`）按美西工作时间（09:00–18:00 `America/Los_Angeles`）分 10 波均匀执行，因此移动端默认**跳过必应搜索**（`skipped_handled_by_nas`），专注低风控真机任务；仅当显式传入 `--with-search` 时才在手机端执行搜索。

`daily` 自动依次完成：
1. **Edge CDP（`rewards.bing.com/dashboard` & `/earn`）**：
   - Daily Set 每日三件套：链接卡（+10）、真实 CDP 坐标穿透 Shadow DOM 完成每日投票（+10）与极速问答（+30）；遇到计对错的 `This or That (+50)` 自动中止盲点并输出到 `edge.interactive_tasks`。
   - `/earn`「Keep earning / 日常任务」额外积分卡（如 `+10` 点击卡、`+5` 拼图卡）、`在必应上浏览` 已激活卡片（短词领域词典 + 重试）、月度积分打孔卡 Quests（`+50`，跳过第三方促销/抽奖）、Dashboard `Ready to claim / 准备认领` 奖励面板领取。
2. **Bing App 每日签入（0 截屏 WebView CDP）**：
   - 自动下拉刷新消除缓存，精准限定在「签入 / Check in」`.check-in-template` 区域完成当日签入并复查状态；已签入自动跳过。
3. **Bing App 按需阅读以赚取（`30/30`）**：
   - 根据签入后 DOM 读取的 `readToEarn` 实时进度自动计算缺口篇数（例如 `21/30` 只读 3 篇，`30/30` 直接跳过），通过 Shadow DOM 只点 `/ar-` 纯文字新闻并快速滑底。

---

### Step 1.5：额外非搜索积分专项巡检与领取（`edge-extras`）

除每日搜索、Daily Set、在必应上浏览、Bing 签入与阅读外，以下 **3 类额外非搜索积分**可随时单独巡检或一键补领（以上逻辑也已完整内置于 `edge-all` 与 `daily`）：

| 积分来源 | 页面路径 | 典型分值与规则 | 脚本自动处理方式 |
| --- | --- | --- | --- |
| **① Ready to claim 奖励** | `/dashboard`（或 `/earn`） | 如 `+5`（签到/活动待认领奖励） | 同时兼容英文 `Ready to claim / Claim points` 与 Edge 自动翻译 `准备认领 / 认领 / 主张 / 申报积分`；使用 React Aria 兼容的真实 CDP 坐标点击弹窗按钮，数值为 `0` 时自动跳过，领完自动复查归零。 |
| **② Keep earning 额外卡片** | `/earn` | 点击卡（如 `Kelp guardians +10`、`Mangrove magic +10`）；拼图卡（如 `Mid-week puzzle +5`，`/spotlight/imagepuzzle`） | 仅筛选未完成锚点，按精确 `href` 优先匹配（不受页面自动翻译影响），打开并停留 5.5 秒入账；拼图卡无答错惩罚，打开复查后若仍未入账则归入 `interactive_tasks`（`image_puzzle_requires_manual_solve`），提示人工滑动完成拼图。 |
| **③ 月度积分打孔卡 Quests** | `/earn/quest/...` | 如 `December trends to explore`（`+50`，共 5 步，每步间隔 24 小时解锁） | 自动识别带 `+N` 积分奖励的打孔卡，推进当日已解锁步骤并复查进度（`2/5 -> 3/5`）；自动跳过第三方促销/纯抽奖任务（`Spotify`、`Discord Nitro`、`Sea of Thieves`、`Explore with Bing` 抽奖）。 |

**推荐操作步骤（隐藏虚拟屏静默执行）**：

```bash
# 1) 只读巡检当前还剩哪些未领的非搜索积分（0 点击，不消耗任何积分）
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py edge-extras --audit-only

# 2) 一键离屏领取上述 3 类额外非搜索积分（Keep earning 点击卡 + 月度打孔卡解锁步骤 + Ready to claim）
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py edge-extras
```

> **人工介入提示**：
> - 若 `edge-extras` 输出的 `interactive_tasks` 中包含 `Mid-week puzzle (+5)`（`reason: "image_puzzle_requires_manual_solve"`），说明该拼图卡需在手机 Edge 或 Bing 中手动滑动拼图完成。
> - 月度打孔卡（`+50`）受微软 **24 小时冷却**限制（`note: "cooldown_24h_or_locked"`），每天运行一次 `daily` 或 `edge-extras` 推进 1 步，满 `5/5` 即自动到账 `+50`。

### Step 2：分步调试与交互式问答（按需）

```bash
# 单独运行各子模块（均默认在隐藏虚拟屏运行，加 --physical-display 可切主屏）
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py edge-all
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py edge-extras --audit-only
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py edge-extras
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py bing-check
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py bing-checkin
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py bing-read --count 10

# 若 interactive_tasks 出现 This or That (+50) 等计对错测验：
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py edge-quiz-inspect --url "<任务URL>"
python3 /root/.agents/skills/ms-rewards-daily/scripts/rewards_runner.py edge-quiz-click --text "<审题后的正确选项>"
```

- 若 Bing WebView Debug 未开启而回退到截图模式，可用 `read_file` 查看 `/tmp/ms-rewards-shots/` 下的复核截图，必要时通过 `bing-feed-shot --swipes 3` 与 `bing-tap-article --x <x> --y <y>` 精准补齐最后 1~2 篇。

### Step 3：向用户汇报战果

整理精简表格汇报：
- **执行模式**：隐藏虚拟屏（`balanced` / `eco`，`display_id`）及耗时
- **初始可用积分 -> 最终可用积分（净增 `+N`）**
- 分项完成状态：`Daily Set 三件套`、`日常任务`、`在必应上浏览`、`Quests/Bonus`、`必应搜索（NAS 分波 / 本机）`、`Bing 每日签入`、`Bing 阅读以赚取 (30/30)`；若有 `This or That` 或人机验证需人工介入，明确提示。
