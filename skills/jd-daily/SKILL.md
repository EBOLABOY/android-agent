---
name: jd-daily
description: >-
  小米 13 京东（JD）极速日常任务与自动优质评价技能（隐藏虚拟屏静默执行 + WebView CDP 20ms DOM 直控 + 原生评价页联动）。
  当用户要求“刷京东农场”、“做京东每日任务”、“浇一下东东农场”、“领京豆签到”、“京东自动评价”、“把待评价商品自动好评领京豆”时激活此技能。
  通过手机端 android-agent MCP Server（127.0.0.1:8765，经 SSH 隧道直连）在隐藏虚拟屏（默认 balanced 720×1600@300dpi，可选 eco 540×1200@220dpi，零打扰主屏、息屏/锁屏可跑）直连京东 WebView DevTools 抽象 Socket
  （@webview_devtools_remote_<pid>，依赖极薄 LSPosed 模块 Agent Tweak & WebView Debug v2.0.0），
  单次会话自动完成东东农场每日签到、收树上水滴、6 秒安全浏览任务、阶梯浇水任务、领京豆签到，以及评价中心待评价订单的定制化百字 5 星优质文字好评（不含盗图/私图）。
---

# 京东每日极速任务技能（小米 13 · 虚拟屏 + WebView CDP）

通过小米 13 上运行的 KernelSU Go Daemon（本机隧道 `http://127.0.0.1:8765/mcp`，Token 自动读取 `/root/.config/android-scaffold/token`）在**隐藏离屏虚拟屏（VirtualDisplay）**内直连京东 WebView CDP（`@webview_devtools_remote_<pid>`），实现零打扰主屏、零截图、20ms 级 DOM 直控。核心执行脚本：[jd_runner.py](./scripts/jd_runner.py)。

## 前置依赖与安全红线

1. **前置模块**：手机已安装极薄零权限 LSPosed 模块 `Agent Tweak & WebView Debug`（`com.agent.webviewdebug v2.0.0`，勾选 `京东`，不碰 `system_server`），京东打开 H5 页面后自动暴露 `@webview_devtools_remote_<pid>`。
2. **默认隐藏虚拟屏执行（零打扰）**：
   - `daily`、`farm-all`、`farm-water`、`bean-signin` **默认自动创建并销毁隐藏虚拟屏**（`balanced`：`720×1600 @ 300dpi`），通过 `phone_open_deeplink` 将 `openapp.jdmobile://` 深链直接路由到虚拟屏 `display_id`，绝不抢占主屏（Display #0），息屏/锁屏可跑。
   - 可传 `--vd-preset eco`（`540×1200 @ 220dpi`，省 75% 显存/带宽，脚本自动等比换算触控坐标）或 `--physical-display` 切回主屏。
   - `review-list` / `review-all` 因依赖原生 `CommentFloorActivity` 的 `uiautomator` 节点解析，默认仍在主屏（Display #0）执行。
3. **安全白名单（严格防黑号 / 防误操作）**：
   - **只做**免费且低风险的常规项：东东农场每日签到、树上水滴收集、纯 6 秒安全浏览任务（如 `精选活动推荐`、`限时领京豆浏览`）、每日浇水阶梯任务及领奖、领京豆每日签到。
   - **绝不做**：下单/支付/开通会员/金融借贷、下载第三方 App（如快手极速版）、添加桌面小组件、关注陌生店铺/频道、拉新邀请。
4. **风控与验证码红线**：
   - 若 `phone_status` 显示 `guard.state != "active"`（如王者荣耀/农行等受保护应用活跃或手动暂停），**立即中止**。
   - 遇到任何滑块验证、人机验证或登录弹窗，**立即中止**并交由用户亲自处理。
   - 绝不执行 `reboot` 或重启 `system_server`。

---

## 标准执行流程

### Step 0：检查服务与京东 WebView 状态（只读，不创建虚拟屏）

```bash
python3 /root/.agents/skills/jd-daily/scripts/jd_runner.py status
```

- 确认 `guard.state == "active"`；若未检测到 `@webview_devtools_remote_<pid>`，`daily` / `farm-all` 会在虚拟屏内自动冷启动京东并通过 `phone_open_deeplink` 直达东东农场唤醒 WebView。

### Step 1：一键离屏执行京东全套日常（`daily` 推荐 / `farm-all` / `bean-signin`）

```bash
# 推荐：单次隐藏虚拟屏会话一键完成 东东农场全套 + 天天刮京豆（默认 balanced 720x1600@300dpi）
python3 /root/.agents/skills/jd-daily/scripts/jd_runner.py daily

# 极省资源模式（eco 540x1200@220dpi，自动换算坐标）
python3 /root/.agents/skills/jd-daily/scripts/jd_runner.py --vd-preset eco daily

# 也可分步调用（均默认虚拟屏静默执行，加 --physical-display 切主屏）：
python3 /root/.agents/skills/jd-daily/scripts/jd_runner.py farm-all
python3 /root/.agents/skills/jd-daily/scripts/jd_runner.py bean-signin
python3 /root/.agents/skills/jd-daily/scripts/jd_runner.py farm-water --mode all

# 若需一键跑完 微软积分 + 京东全套（均默认虚拟屏）：
python3 /root/android-agent/scripts/daily_all.py
```

脚本自动完成（全程 WebView CDP DOM 直控，零大模型看图等待）：
1. 在隐藏虚拟屏内拉起京东并通过 `phone_open_deeplink`（`openapp.jdmobile://`）直达「东东农场」WebView Target（不依赖底栏 Tab 位置，不打扰主屏）。
2. 自动等待 React DOM 水合完成（`wait_farm_ready`）后再关闭进场弹窗、点击树上 `10水滴` 气泡与左侧 `10水滴` 入口。
3. 进入「签到」页完成每日签到（`+20g`）。
4. 打开「领水滴」任务抽屉，按安全白名单完成所有纯 6 秒浏览任务（上限 `24` 次，支持多阶任务逐次推进并实时领奖 + `8.1~10.5s` 随机停留区间与 `±20px / ±40ms` 类人随机手势抖动）。
5. **只完成所有「每日累计浇水」水滴任务、不盲目耗光余水、临近收获留给用户**：默认 `--water-mode tasks`，自动检测任务抽屉中的 `每日累计浇水X次(cur/target)`，精准浇够对应次数并领取全部水滴奖励后立即停手；若监测到距离最终收获 `<= 5%`（`nearHarvest`），自动暂停并把**最后一次收获浇水留给用户亲自操作**（如明确想浇光余水，传 `--water-mode all`）。
6. 结束农场后在同一虚拟屏直接通过深链跳转「天天刮京豆」并点击 `立即刮卡`，规避旧 `bean.m.jd.com` 跳错 `JFE 52`，结束后自动销毁虚拟屏。

### Step 1B：一键自动完成待评价商品优质 5 星文字好评（`review-list` / `review-all`，主屏执行）

```bash
# 查看评价中心当前待评价商品列表与已获京豆统计
python3 /root/.agents/skills/jd-daily/scripts/jd_runner.py review-list

# 批量提交优质 5 星文字好评（每条 90~130 字贴合品类特征 + 自动勾选正面标签/尺码印象，默认绝不盗图、不自动上传相册私图）
python3 /root/.agents/skills/jd-daily/scripts/jd_runner.py review-all --max-count 30 --delay 2.5
```

- 可选传入 `--reviews-json <path>` 为特定商品提供逐条定制评语映射（`{"商品名关键字": "定制百字评语"}`），未命中时按商品大类生成差异化真实口吻评语。
- 主屏模式下自动规避手机右上角 SSH 悬浮窗触摸区域，遇滑块/人机验证立即中止。

### Step 2：汇报战果

整理精简战报返回给用户：
- **执行模式**：隐藏虚拟屏（`balanced` / `eco`，`display_id`）及耗时
- 东东农场当前阶段（发芽 / 开花 / 结果进度）与最新水滴余额
- 完成的签到、浏览任务次数、浇水次数及领到的无门槛红包/升级水滴
- 领京豆签到结果（如执行了 `daily` 或 `bean-signin`）
- 自动评价提交条数、跳过条数及「已写评价 / 已获京豆」前后对比（如执行了 `review-all`）
