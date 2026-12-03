#!/usr/bin/env python3
"""
Microsoft Rewards daily automation runner for Xiaomi 13 via android-agent MCP Server.
Pure Python 3 standard library (zero external dependencies).
"""

import argparse
import base64
import datetime
import hashlib
import json
import os
import random
import re
import subprocess
import sys
import time
import urllib.error
import urllib.request
from contextlib import contextmanager
from pathlib import Path

DEFAULT_HOST = os.environ.get("AGENT_HOST", "http://127.0.0.1:8765")
DEFAULT_ADB = os.environ.get("AGENT_ADB_SERIAL", "192.168.100.100:5555")
DEFAULT_OUT = "/tmp/ms-rewards-shots"
BING_PKG = "com.microsoft.bing"

# Diverse pool of 84+ natural English & Chinese everyday queries (supplemented by live Bing News headlines)
SEARCH_QUERY_POOL = [
    "xiaomi 13 camera sensor size",
    "kyoto autumn foliage peak dates",
    "best pour over coffee water ratio",
    "how solid state batteries work",
    "tokyo ramen styles explained",
    "mechanical keyboard tactile vs linear",
    "swiss alps scenic train routes",
    "solar eclipse visibility calendar",
    "espresso extraction time and temperature",
    "japanese matcha grades guide",
    "usb4 vs thunderbolt 4 bandwidth",
    "marathon pacing strategy calculator",
    "history of porcelain tea ware",
    "home studio acoustic treatment basics",
    "oled vs mini led contrast ratio",
    "best indoor low light houseplants",
    "mediterranean diet weekly meal ideas",
    "how noise cancelling headphones work",
    "national parks in utah road trip",
    "sourdough bread hydration percentage",
    "python asyncio gather vs taskgroup",
    "linux kernel scheduler overview",
    "electric vehicle regenerative braking",
    "classical guitar nylon string tension",
    "nordic minimalist desk setup tips",
    "best hiking boots waterproofing wax",
    "how e-ink displays save power",
    "green tea brewing temperature chart",
    "hdr10 plus vs dolby vision differences",
    "wifi 7 multi link operation explained",
    "mechanical watch automatic movement",
    "best cast iron skillet seasoning oil",
    "tokyo tsukiji outer market food guide",
    "how geothermal heat pumps work",
    "camera aperture depth of field chart",
    "portable ssd sequential read speeds",
    "how heat pump dryers save electricity",
    "difference between arabica and robusta beans",
    "best ergonomic office chair lumbar support",
    "titanium vs stainless steel cookware",
    "how polarized sunglasses block glare",
    "best air purifier hepa filter rating",
    "beginners guide to astrophotography settings",
    "why airplanes fly at 35000 feet",
    "how induction cooktops heat pans",
    "minimalist capsule wardrobe essentials",
    "best marathon recovery stretching routine",
    "difference between nvme gen4 and gen5",
    "how lithium iron phosphate batteries age",
    "classic neapolitan pizza dough fermentation",
    "best waterproof trail running shoes",
    "understanding photography histogram exposure",
    "how active noise cancellation filters bass",
    "top botanical gardens to visit in spring",
    "healthy high protein breakfast recipes",
    "how optical image stabilization works",
    "home espresso grinder burr types",
    "best travel backpack carry on dimensions",
    "benefits of sleeping in a cool room",
    "how tidal energy turbines generate power",
    "手冲咖啡水温与研磨度推荐",
    "京都红叶季自由行攻略路线",
    "316L不锈钢与304材质区别对比",
    "运动跑鞋缓震中底材料科普",
    "固态电池量产进展与优势分析",
    "洗碗机软水盐与亮碟剂作用",
    "机械键盘茶轴与红轴手感区别",
    "显示器护眼低蓝光认证标准",
    "婴儿高铁米粉冲调水温建议",
    "家用空气炸锅和烤箱哪个实用",
    "Switch健身环大冒险热量消耗",
    "公路车轮胎胎压与滚阻关系",
    "单反相机光圈快门ISO入门",
    "高铁选座靠窗还是过道视野好",
    "家用全屋WiFi7路由器组网方案",
    "无线蓝牙耳机LDAC与AAC音质差异",
    "地中海饮食一周健康食谱搭配",
    "空调一级能效和三级能效耗电对比",
    "冬季室内加湿器使用注意事项",
    "如何挑选耐用的双肩通勤背包",
    "家庭储能电源功率计算方法",
    "维生素AD与D3每日补充区别",
    "跑完半马后如何科学拉伸恢复",
    "电饭煲柴火饭和快煮模式区别",
]

# Mapping from "Explore on Bing" card keywords (Chinese/English) to concise Bing search queries.
# NOTE: Bing Explore rewards short core-concept queries (1-3 words); overly long/specific queries fail to credit.
# Place specific domain rules (streaming/cruise/cars/promo/furniture/flights/plans/insurance/loans) BEFORE generic "优惠/deals"!
EXPLORE_TOPIC_RULES = [
    (r"词汇|单词|含义|词义|词典|vocabulary|meaning\s+of\s+a\s+word|definition|dictionary|synonym", "serendipity definition"),
    (r"现在几点|时区|时间区域|what\s+time|time\s*zone|world\s+clock", "Tokyo time"),
    (r"汇率|货币|兑换率|currency|exchange\s+rate|convert.*usd", "usd to jpy"),
    (r"计算器|换算|单位转换|calculator|convert\s+units", "fahrenheit to celsius"),
    (r"床垫|睡得更好|睡眠|失眠|mattress|sleep\s+better|insomnia", "memory foam mattress"),
    (r"经济|通胀|利率|economy|inflation|gdp", "us inflation rate"),
    (r"优惠码|折扣码|立即节省更多|节省更多|省钱|coupon|promo\s*code|save\s+more", "promo codes"),
    (r"流媒体|观看.*喜欢.*视频|观看.*视频|追剧|streaming|stream\s+shows?|watch\s+your\s+favorite", "streaming service"),
    (r"汽车|新车|二手车|上路吧|hit\s+the\s+road|\bcars?\b|vehicle|suv", "new car deals"),
    (r"家居|家具|升级.*空间|园艺|装修|upgrade.*space|home\s+decor|garden|furniture|kitchen", "furniture"),
    (r"附近.*活动|活动.*附近|演出|音乐会|events\s+near\s+me|concert|festival", "events near me"),
    (r"天文|太空|宇宙|行星|outer\s+space|space\s+(?:exploration|telescope|mission|station)|astronomy|planet|nasa", "space telescope"),
    (r"历史|博物馆|history|historical|museum", "silk road history"),
    (r"外语|学英语|学日语|language|learn\s+spanish|learn\s+french", "learn japanese phrases"),
    (r"video\s*games?|videogames?|gaming|电子游戏|主机游戏|电竞|游戏", "Minecraft"),
    (r"邮轮|启航|起航|cruise", "best caribbean cruise deals and destinations"),
    (r"航班|机票|短途旅行|假期|flight|travel|trip|vacation", "cheap flights"),
    (r"保险|insurance", "auto insurance"),
    (r"贷款|loan|mortgage", "personal loan rates"),
    (r"美容|护发|香氛|护肤|beauty|haircare|fragrance|skincare", "skincare products"),
    (r"手机套餐|通话|短信|cell phone|phone plan|wireless plan", "cell phone plans"),
    (r"网络套餐|宽带|internet plan|broadband|wifi plan", "home internet plans"),
    (r"餐厅|美食|做饭|晚饭|restaurant|dining|dinner|food", "restaurants near me"),
    (r"食谱|做菜|recipe|cook", "dinner recipes"),
    (r"天气|weather|forecast", "weather forecast"),
    (r"酒店|住宿|hotel", "hotels in kyoto"),
    (r"电影|影院|movie|cinema|showtime", "movies in theaters"),
    (r"体育|运动|足球|篮球|比赛|sports?|football|basketball|soccer|nba|nfl", "NBA standings"),
    (r"书籍|阅读|小说|图书|books?|reading|novel|author", "bestselling books"),
    (r"宠物|猫|狗|pets?|dog|cat|puppy", "dog food"),
    (r"电脑|数码|电子产品|laptop|tablet|headphone|camera|electronics|tech", "wireless headphones"),
    (r"工作|求职|简历|job|career|resume", "remote jobs"),
    (r"健身|锻炼|workout|fitness|exercise", "home workout"),
    (r"歌词|歌曲|音乐|lyrics|song|music", "Shape of You lyrics"),
    (r"翻译|translate", "english to japanese"),
    (r"股市|股票|finance|stock|market", "sp 500 index"),
    (r"健康|症状|health|wellness|vitamin", "stretching exercises"),
    (r"鞋|服装|fashion|shoes|sneakers", "running shoes"),
    (r"购物|清单|优惠|shopping|deals|discount", "shopping deals"),
]

EXPLORE_BOILERPLATE_RE = re.compile(
    r"在\s*(?:必应|Bing)\s*上?\s*(?:搜索|浏览|探索)|"
    r"查看|找到|寻找|比较|了解|探索|发现|预订|选购|有关|关于|最新的|最佳|最优|价格最优|最适合(?:您|你)(?:需求)?的|以找到|立即|更多|选项|"
    r"已激活|已完成|明天解锁|\+\d+|"
    r"explore\s+on\s+bing|search\s+on\s+bing|search\s+bing\s+for|find\s+out\s+about|learn\s+(?:more\s+)?about|"
    r"check\s+out|compare\s+the|find\s+the|get\s+the|see\s+the|your\s+needs|"
    r"\b(?:explore|discover|browse|activated|completed|latest|best)\b",
    re.IGNORECASE,
)

EXPLORE_FALLBACK_STOPWORDS = {
    "a", "an", "the", "and", "or", "for", "of", "to", "in", "on", "at", "by", "with", "from", "about",
    "your", "you", "our", "their", "this", "that", "these", "those", "is", "are", "be", "can", "will",
    "find", "search", "bing", "see", "get", "check", "compare", "learn", "more", "most", "top", "great",
    "right", "now", "today", "way", "ways", "options", "option", "info", "information", "guide", "tips",
    "的", "地", "得", "和", "与", "及", "或", "在", "上", "中", "为", "以", "来", "去", "吧", "您", "你", "我",
}

EXPLORE_ALT_QUERY_MAP = {
    "new car deals": "car deals",
    "promo codes": "coupon codes",
    "furniture": "home furniture",
    "streaming service": "streaming platforms",
}

CAPTCHA_RE = re.compile(
    r"安全验证|滑块验证|拖动滑块|人机验证|请完成安全验证|请完成验证|captcha|verify you are human|are you a robot|human verification",
    re.IGNORECASE,
)

INTERACTIVE_DAILY_RE = re.compile(r"问答|测验|quiz|poll|投票|选择", re.IGNORECASE)
PUZZLE_DAILY_RE = re.compile(r"puzzle|拼图|imagepuzzle", re.IGNORECASE)
QUEST_PROMO_RE = re.compile(
    r"discord|nitro|spotify|game\s*pass|sea\s*of\s*thieves|seaofthieves|盗贼之海|explore_with_bing|sweepstakes|抽奖",
    re.IGNORECASE,
)


def is_promo_quest(url: str, text: str = "") -> bool:
    """Return True for third-party promo or sweepstakes-only quests without explicit +N point rewards."""
    if re.search(r"\+\d+", text or ""):
        return False
    combined = f"{url or ''} {text or ''}"
    return bool(QUEST_PROMO_RE.search(combined))


def parse_ready_to_claim_points(text: str):
    """Extract numeric ready-to-claim points from English/Chinese/Edge Auto-Translate button text."""
    s = re.sub(r"\s+", " ", text or "").strip()
    if not s:
        return None
    m = re.search(
        r"(?:ready\s*to\s*claim|准备认领|准备领取|可领取|领取奖励|claim\s*bonus)[^\d]{0,12}(\d{1,3}(?:,\d{3})*|\d+)",
        s,
        re.IGNORECASE,
    )
    if m:
        return int(m.group(1).replace(",", ""))
    m2 = re.search(r"\b(\d{1,3}(?:,\d{3})*|\d+)\b", s)
    return int(m2.group(1).replace(",", "")) if m2 else None


def resolve_token(adb_serial: str) -> str:
    env_tok = os.environ.get("AGENT_TOKEN", "").strip()
    if env_tok:
        return env_tok

    tok_file = Path.home() / ".config" / "android-scaffold" / "token"
    if tok_file.exists():
        try:
            tok = tok_file.read_text(encoding="utf-8").strip()
            if tok:
                return tok
        except Exception:
            pass

    mcp_cfg = Path.home() / ".gemini" / "config" / "mcp_config.json"
    if mcp_cfg.exists():
        try:
            data = json.loads(mcp_cfg.read_text(encoding="utf-8"))
            for srv in (data.get("mcpServers") or {}).values():
                url = str(srv.get("url") or "")
                if "8765" in url or "192.168.100.100" in url:
                    auth = (srv.get("headers") or {}).get("Authorization", "")
                    if auth.startswith("Bearer "):
                        tok = auth.removeprefix("Bearer ").strip()
                        if tok and not tok.startswith("<"):
                            return tok
        except Exception:
            pass

    for ssh_host in ("phone", "phone-ts"):
        try:
            out = subprocess.check_output(
                ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=3", ssh_host, "cat /data/adb/android_agent/config.json"],
                text=True,
                stderr=subprocess.DEVNULL,
                timeout=10,
            )
            return json.loads(out)["bearer_token"]
        except Exception:
            pass

    out = subprocess.check_output(
        ["adb", "-s", adb_serial, "shell", "su -c 'cat /data/adb/android_agent/config.json'"],
        text=True,
        timeout=10,
    )
    return json.loads(out)["bearer_token"]


def get_battery_level(adb_serial: str, status: dict = None):
    if isinstance(status, dict):
        bat = (status.get("device") or {}).get("battery_percent")
        if isinstance(bat, (int, float)) and bat >= 0:
            return int(bat)
    for cmd in (
        ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=3", "phone", "dumpsys battery | grep level"],
        ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "phone-ts", "dumpsys battery | grep level"],
        ["adb", "-s", adb_serial, "shell", "dumpsys battery | grep level"],
    ):
        try:
            out = subprocess.check_output(cmd, text=True, stderr=subprocess.DEVNULL, timeout=8)
            m = re.search(r"level:\s*(\d+)", out)
            if m:
                return int(m.group(1))
        except Exception:
            pass
    return None


VD_PRESETS = {
    "balanced": (720, 1600, 300),
    "eco": (540, 1200, 220),
    "hd": (1080, 2400, 440),
}

DISPLAY_SCOPED_TOOLS = {
    "phone_screenshot",
    "phone_tap",
    "phone_double_tap",
    "phone_long_press",
    "phone_swipe",
    "phone_keyevent",
    "phone_input_text",
    "phone_tap_and_type",
    "phone_foreground_app",
    "phone_launch_app",
    "phone_open_deeplink",
}


class MCPClient:
    def __init__(self, base_url: str, token: str, display_id: int = 0):
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.sid = None
        self.rpc_id = 0
        self.display_id = int(display_id or 0)
        self.coord_w = 720
        self.coord_h = 1600
        self.vd_preset = None
        self._launched_on_vd: set[str] = set()
        self._target_rebind: dict[str, str] = {}
        self._last_main_fg_chk: float = 0.0
        self._active_vd_pkg: str = ""
        self._initialize()
        if self.display_id > 0:
            self._sync_coord_canvas_from_status()

    def _set_coord_canvas(self, width: int, height: int):
        w = int(width or 720)
        h = int(height or 1600)
        if w <= 720:
            self.coord_w, self.coord_h = w, h
        else:
            self.coord_w = 720
            self.coord_h = int(round(h * 720.0 / w))

    def _sync_coord_canvas_from_status(self):
        try:
            st = self.call_json("phone_status")
            vd = st.get("virtual_display") or {}
            if vd.get("active") and int(vd.get("display_id") or 0) == self.display_id:
                self._set_coord_canvas(vd.get("width", 720), vd.get("height", 1600))
        except Exception:
            pass

    def scale_ref(self, x: int, y: int) -> tuple[int, int]:
        """Scale 720x1600 reference coordinates to the active display's coord_space='image' canvas."""
        sx = int(round(x * self.coord_w / 720.0))
        sy = int(round(y * self.coord_h / 1600.0))
        return max(1, min(self.coord_w - 1, sx)), max(1, min(self.coord_h - 1, sy))

    def tap_ref(self, x: int, y: int):
        sx, sy = self.scale_ref(x, y)
        return self.call("phone_tap", {"x": sx, "y": sy, "coord_space": "image"})

    def swipe_ref(self, x1: int, y1: int, x2: int, y2: int, duration_ms: int = 220):
        sx1, sy1 = self.scale_ref(x1, y1)
        sx2, sy2 = self.scale_ref(x2, y2)
        return self.call("phone_swipe", {"x1": sx1, "y1": sy1, "x2": sx2, "y2": sy2, "duration_ms": duration_ms, "coord_space": "image"})

    @contextmanager
    def virtual_display(self, enabled: bool, preset: str = "balanced"):
        if not enabled or self.display_id > 0:
            yield self.display_id
            return
        require_guard_active(self)
        w, h, dpi = VD_PRESETS.get(preset, VD_PRESETS["balanced"])
        info = self.call_json("phone_vdisplay_create", {"preset": preset, "width": w, "height": h, "dpi": dpi})
        did = int(info["display_id"])
        self.display_id = did
        self.vd_preset = preset
        self._set_coord_canvas(info.get("width", w), info.get("height", h))
        self._launched_on_vd.clear()
        print(f"[vdisplay] created hidden display_id={did} ({info.get('width')}x{info.get('height')} @ {info.get('dpi')}dpi, preset={preset})", file=sys.stderr, flush=True)
        try:
            yield did
        finally:
            self.display_id = 0
            self.vd_preset = None
            self.coord_w, self.coord_h = 720, 1600
            self._launched_on_vd.clear()
            self._target_rebind.clear()
            self._active_vd_pkg = ""
            self._last_main_fg_chk = 0.0
            try:
                self.call_json("phone_vdisplay_destroy")
                print(f"[vdisplay] destroyed hidden display_id={did}", file=sys.stderr, flush=True)
            except Exception as e:
                print(f"[vdisplay] destroy warning: {e}", file=sys.stderr, flush=True)

    def _post(self, payload: dict, timeout: int = 25) -> dict:
        headers = {
            "Content-Type": "application/json",
            "Authorization": f"Bearer {self.token}",
        }
        if self.sid:
            headers["Mcp-Session-Id"] = self.sid
        req = urllib.request.Request(
            self.base_url + "/mcp",
            data=json.dumps(payload).encode("utf-8"),
            headers=headers,
            method="POST",
        )
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                if not self.sid:
                    self.sid = resp.headers.get("Mcp-Session-Id") or resp.headers.get("mcp-session-id")
                return json.loads(resp.read().decode("utf-8"))
        except urllib.error.URLError as e:
            if isinstance(getattr(e, "reason", None), ConnectionRefusedError) or "Connection refused" in str(e):
                raise RuntimeError(
                    f"Connection refused at {self.base_url}/mcp. "
                    "Since android-agent binds 127.0.0.1:8765 on-device, run `adb forward tcp:8765 tcp:8765` "
                    "(or `adb -s <serial> forward tcp:8765 tcp:8765`) first."
                ) from e
            raise

    def _initialize(self):
        self.rpc_id += 1
        self._post(
            {
                "jsonrpc": "2.0",
                "id": self.rpc_id,
                "method": "initialize",
                "params": {"protocolVersion": "2025-03-26"},
            }
        )

    def foreground_app(self, display_id: int = None) -> dict:
        """Query foreground app on the active (or specified) display; treat empty VirtualDisplay as benign empty."""
        args = {"display_id": display_id} if display_id is not None else {}
        try:
            return self.call_json("phone_foreground_app", args) or {}
        except RuntimeError as e:
            if "no resumed activity" in str(e).lower():
                return {"package": "", "activity": ""}
            raise

    def check_main_display_conflict(self, pkg: str, force: bool = False):
        """Yield immediately if the user manually opened the same app on Display #0 (which reparents the task)."""
        if self.display_id <= 0 or not pkg:
            return
        now = time.monotonic()
        if not force and (now - self._last_main_fg_chk) < 2.5:
            return
        self._last_main_fg_chk = now
        try:
            fg0 = self.foreground_app(display_id=0)
            if (fg0.get("package") or "").strip() == pkg:
                raise RuntimeError(
                    f"main_display_conflict: user opened {pkg} on Display #0; pausing VirtualDisplay automation to avoid interfering with main screen"
                )
        except RuntimeError as e:
            if "main_display_conflict:" in str(e):
                raise

    def call(self, name: str, args: dict = None) -> dict:
        call_args = dict(args or {})
        if self.display_id > 0 and name in DISPLAY_SCOPED_TOOLS and "display_id" not in call_args:
            if name == "phone_launch_app":
                pkg = str(call_args.get("package") or "").strip()
                if pkg:
                    self.check_main_display_conflict(pkg, force=True)
                    self._active_vd_pkg = pkg
                if pkg and pkg not in self._launched_on_vd:
                    try:
                        self.call("phone_stop_app", {"package": pkg})
                        time.sleep(0.4)
                    except Exception:
                        pass
                    self._launched_on_vd.add(pkg)
            elif name == "phone_open_deeplink":
                pkg = str(call_args.get("package") or "").strip()
                if pkg:
                    self.check_main_display_conflict(pkg, force=True)
                    self._active_vd_pkg = pkg
            elif name in ("phone_tap", "phone_swipe", "phone_keyevent", "phone_input_text") and self._active_vd_pkg:
                self.check_main_display_conflict(self._active_vd_pkg)
            call_args["display_id"] = self.display_id
        self.rpc_id += 1
        resp = self._post(
            {
                "jsonrpc": "2.0",
                "id": self.rpc_id,
                "method": "tools/call",
                "params": {"name": name, "arguments": call_args},
            }
        )
        res = resp.get("result") or {}
        if res.get("isError"):
            msg = (res.get("content") or [{}])[0].get("text", "unknown error")
            raise RuntimeError(f"MCP tool {name} failed: {msg}")
        return res

    def call_json(self, name: str, args: dict = None) -> dict:
        res = self.call(name, args)
        return json.loads(res["content"][0]["text"])

    def _cdp_owner_package(self, socket: str = None) -> str:
        sel = (socket or "").strip().lstrip("@")
        if sel and "." in sel and "devtools_remote" not in sel:
            return sel
        if not sel or "chrome_devtools_remote" in sel or "edge" in sel.lower():
            return "com.microsoft.emmx"
        return ""

    def _recover_cdp_target(self, target_id: str, socket: str = None, frozen: bool = False) -> str:
        pkg = self._cdp_owner_package(socket)
        if pkg:
            # Launch on active VirtualDisplay (already in _launched_on_vd -> skips phone_stop_app,
            # triggering clean HyperOS `am start --display <did>` thaw or relaunch if process died).
            try:
                self.call("phone_launch_app", {"package": pkg})
            except Exception:
                pass
        if frozen:
            return target_id

        # Socket refused / target lost: wait for DevTools socket to come back and rebind target_id if needed
        for _ in range(10):
            time.sleep(0.8)
            try:
                list_args = {"socket": socket} if socket else {}
                res = self.call_json("cdp_list_targets", list_args)
                if not res.get("available"):
                    continue
                targets = [t for t in (res.get("targets") or []) if t.get("type") == "page"]
                if not targets:
                    continue
                if target_id and any(t.get("id") == target_id for t in targets):
                    return target_id
                if socket == BING_PKG:
                    cand = next((t for t in targets if t.get("title") == "Rewards" or "miniapps" in (t.get("url") or "")), None)
                    if not cand:
                        cand = next((t for t in targets if "superapp.msn.com/homepagefeed" in (t.get("url") or "")), targets[0])
                else:
                    cand = next((t for t in targets if "rewards.bing.com" in (t.get("url") or "")), None)
                    if not cand:
                        cand = next((t for t in targets if (t.get("url") or "").startswith("http")), targets[0])
                new_tid = cand["id"]
                if target_id and new_tid != target_id:
                    self._target_rebind[target_id] = new_tid
                    print(f"[cdp] rebound target {target_id} -> {new_tid} ({cand.get('url', '')[:60]})", file=sys.stderr, flush=True)
                return new_tid
            except Exception:
                continue
        return target_id

    def cdp(self, target_id: str, method: str, params: dict = None, socket: str = None) -> dict:
        owner_pkg = self._cdp_owner_package(socket)
        if owner_pkg:
            self.check_main_display_conflict(owner_pkg)
        cur_tid = self._target_rebind.get(target_id, target_id) if target_id else target_id
        backoffs = (0.6, 1.2, 2.0)
        last_err = None
        for attempt in range(len(backoffs) + 1):
            args = {"method": method}
            if socket:
                args["socket"] = socket
            if cur_tid:
                args["target_id"] = cur_tid
            if params is not None:
                args["params"] = params
            try:
                return self.call_json("cdp_command", args)["result"]
            except RuntimeError as e:
                last_err = e
                low = str(e).lower()
                is_frozen = "cdp target process is frozen" in low
                is_unavail = any(
                    k in low
                    for k in (
                        "connection refused",
                        "abstract socket unavailable",
                        "no devtools socket found",
                        "no matching cdp target",
                        "cdp websocket closed",
                        "cdp read frame",
                        "eof",
                    )
                )
                if attempt >= len(backoffs) or not (is_frozen or is_unavail):
                    raise
                print(
                    f"[cdp] transient error on {method} (attempt {attempt + 1}/{len(backoffs)}, frozen={is_frozen}): {str(e)[:140]}",
                    file=sys.stderr,
                    flush=True,
                )
                cur_tid = self._recover_cdp_target(cur_tid, socket=socket, frozen=is_frozen)
                time.sleep(backoffs[attempt])
        raise last_err

    def eval_js(self, target_id: str, expr: str, await_promise: bool = False, socket: str = None):
        params = {"expression": expr, "returnByValue": True}
        if await_promise:
            params["awaitPromise"] = True
        r = self.cdp(target_id, "Runtime.evaluate", params, socket=socket)
        if "exceptionDetails" in r:
            raise RuntimeError(f"JS exception: {json.dumps(r['exceptionDetails'], ensure_ascii=False)}")
        return r.get("result", {}).get("value")

    def screenshot(self, save_path: Path) -> dict:
        res = self.call("phone_screenshot")
        save_path.parent.mkdir(parents=True, exist_ok=True)
        save_path.write_bytes(base64.b64decode(res["content"][0]["data"]))
        return json.loads(res["content"][1]["text"])


def require_guard_active(mc: MCPClient) -> dict:
    st = mc.call_json("phone_status")
    guard = st.get("guard") or {}
    if guard.get("state") != "active":
        raise RuntimeError(f"Agent guard is not active (state={guard.get('state')}, detail={guard}); aborting safely.")
    return st


def ensure_edge_target(mc: MCPClient) -> str:
    mc.call("phone_launch_app", {"package": "com.microsoft.emmx"})
    for _ in range(14):
        cdp_st = mc.call_json("cdp_status")
        if cdp_st.get("available"):
            break
        time.sleep(1.0)
    else:
        raise RuntimeError("Edge CDP (@chrome_devtools_remote) did not become available after launching Edge.")

    targets = mc.call_json("cdp_list_targets").get("targets") or []
    pages = [t for t in targets if t.get("type") == "page" and (t.get("url") or "").startswith("http")]
    if not pages:
        pages = [t for t in targets if t.get("type") == "page"]
    if not pages:
        raise RuntimeError("No Edge page target available.")

    # Prefer the first active/topmost target (index 0 in Edge DevTools is the foreground active tab!)
    # or an existing rewards.bing.com/earn tab if it's responsive.
    for cand in pages[:3]:
        if "rewards.bing.com/earn" in (cand.get("url") or ""):
            try:
                mc.eval_js(cand["id"], "location.href")
                return cand["id"]
            except Exception:
                continue

    # Fall back to active foreground page (pages[0])
    tid = pages[0]["id"]
    mc.cdp(tid, "Page.bringToFront", {})
    return tid


def parse_earn_snapshot(mc: MCPClient, tid: str, open_modal: bool = True) -> dict:
    mc.cdp(tid, "Page.navigate", {"url": "https://rewards.bing.com/earn"})
    time.sleep(1.5)
    # Wait for SPA hydration (avoid reading transient unhydrated 0/40 or partial balance)
    for _ in range(11):
        ready_chk = mc.eval_js(
            tid,
            r"""
            (() => {
              const raw = document.body ? document.body.innerText : "";
              const lines = raw.split("\n").map(s => s.trim()).filter(Boolean);
              const ptsLine = lines.find(l => /^\d{1,3}(,\d{3})+$/.test(l) || (/^\d{4,}$/.test(l)));
              const hasExplore = lines.some(l => /^(在必应上浏览|在必应上探索|Explore on Bing)$/i.test(l));
              const hasKeep = lines.some(l => /^(日常任务|Daily activities|More activities|Keep earning|继续赚取)$/i.test(l));
              return {
                ready: document.readyState,
                onEarn: location.pathname.includes("/earn"),
                hydrated: Boolean(ptsLine && (hasExplore || hasKeep)),
                len: raw.length,
              };
            })()
            """,
        ) or {}
        if not ready_chk.get("onEarn"):
            mc.cdp(tid, "Page.navigate", {"url": "https://rewards.bing.com/earn"})
            time.sleep(1.5)
            continue
        if ready_chk.get("ready") == "complete" and ready_chk.get("hydrated"):
            time.sleep(0.5)
            break
        time.sleep(0.6)

    data = mc.eval_js(
        tid,
        f"""
        (async () => {{
          const rawText = document.body ? document.body.innerText : "";
          const captcha = {json.dumps(CAPTCHA_RE.pattern)};
          const hasCaptcha = new RegExp(captcha, "i").test(rawText.slice(0, 1200));
          const needLogin = /登录|Sign in/i.test(document.title) || location.hostname.includes("login.live.com");

          const lines = rawText.split("\\n").map(s => s.trim()).filter(Boolean);
          const availIdx = lines.findIndex(l => /^\\d{{1,3}}(,\\d{{3}})+$/.test(l) || /^\\d{{4,}}$/.test(l));
          const availFallbackIdx = availIdx >= 0 ? availIdx : lines.findIndex(l => /^\\d{{1,3}}(,\\d{{3}})*$/.test(l));
          const availPts = availFallbackIdx >= 0 ? lines[availFallbackIdx] : null;
          const todayIdx = lines.findIndex(l => /^(今日积分|今天要点|Today['’]s points)$/i.test(l));
          const todayPts = (todayIdx >= 0 && todayIdx + 1 < lines.length) ? lines[todayIdx + 1] : null;

          // Strict completion matcher: matches standalone line "已完成"/"完成"/"Completed" or end-of-card "完成",
          // explicitly rejecting substrings like "未完成" or "完成任务".
          function isCardDone(el, flatText) {{
            const cardLines = (el.innerText || "").split("\\n").map(s => s.trim()).filter(Boolean);
            if (cardLines.some(l => /^(已完成|完成|Completed)$/i.test(l))) return true;
            return /(?:^|[\\s\\d])(?:已完成|Completed)(?:[\\s.,!]|$)|(?:^|[\\s\\d])完成(?:\\s*$)/i.test(flatText);
          }}

          // Extract "Explore on Bing / 在必应上浏览 / 在必应上探索" activated cards, Keep earning cards, and Quests
          const exploreCards = [];
          const dailyCards = [];
          const questCards = [];
          const seenQuests = new Set();
          const allLinks = Array.from(document.querySelectorAll("a"));
          const reAct = /已激活|Activated/i;
          const reTomorrow = /明天解锁|Unlocks tomorrow/i;
          const reQuestPromo = /discord|nitro|spotify|game\\s*pass|sea\\s*of\\s*thieves|seaofthieves|盗贼之海|explore_with_bing|sweepstakes|抽奖/i;
          for (const a of allLinks) {{
            const t = (a.innerText || "").replace(/\\s+/g, " ").trim();
            if (!t || t.length > 220) continue;
            const href = a.getAttribute("href") || "";
            const done = isCardDone(a, t);
            if (href.includes("/earn/quest/")) {{
              const fullQ = href.startsWith("/") ? ("https://rewards.bing.com" + href) : href;
              if (!seenQuests.has(fullQ)) {{
                seenQuests.add(fullQ);
                const hasPts = /\\+\\d+/.test(t);
                const isPromo = !hasPts && reQuestPromo.test(fullQ + " " + t);
                questCards.push({{text: t, href: fullQ, done, hasPoints: hasPts, isPromo}});
              }}
              continue;
            }}
            if (reAct.test(t) && !done && !reTomorrow.test(t)) {{
              exploreCards.push({{text: t, href}});
            }} else if (/\\+\\d+/.test(t) && !done && !reTomorrow.test(t) && !reAct.test(t)) {{
              if (href.includes("bing.com") || href.includes("rewards.bing.com") || href.startsWith("/")) {{
                dailyCards.push({{text: t, href}});
              }}
            }}
          }}

          let breakdownText = "";
          if ({str(open_modal).lower()}) {{
            const btns = Array.from(document.querySelectorAll("button, a, [role=button]"));
            const detailBtn = btns.find(b => b.innerText && /积分明细|积分分布|Points breakdown/i.test(b.innerText));
            if (detailBtn) {{
              detailBtn.click();
              await new Promise(r => setTimeout(r, 1200));
              const dialogs = Array.from(document.querySelectorAll("[role=dialog], [aria-modal=true]"));
              breakdownText = dialogs.map(d => d.innerText).join("\\n");
              const closeBtn = document.querySelector('[role=dialog] button[aria-label*="关闭"], [role=dialog] button[aria-label*="Close"], [role=dialog] button');
              if (closeBtn) closeBtn.click();
            }}
          }}

          const idxExplore = lines.findIndex(l => /^(在必应上浏览|在必应上探索|Explore on Bing)$/i.test(l));
          const idxDaily = lines.findIndex(l => /^(日常任务|Daily activities|More activities|Keep earning|继续赚取)$/i.test(l));
          return {{
            url: location.href,
            title: document.title,
            hasCaptcha,
            needLogin,
            availablePoints: availPts,
            todayPoints: todayPts,
            exploreProgress: (idxExplore >= 0 && idxExplore + 1 < lines.length) ? lines[idxExplore + 1] : null,
            dailyProgress: (idxDaily >= 0 && idxDaily + 1 < lines.length) ? lines[idxDaily + 1] : null,
            exploreCards,
            dailyCards,
            questCards,
            breakdownText,
          }};
        }})()
        """,
        await_promise=True,
    )
    m = re.search(r"(?:必应搜索|Bing\s+search)\s+(\d+)/(\d+)", data.get("breakdownText") or "", re.IGNORECASE)
    data["bingSearchCurrent"] = int(m.group(1)) if m else None
    data["bingSearchCap"] = int(m.group(2)) if m else None
    return data


def _extract_short_explore_fallback(card_text: str, max_terms: int = 3) -> str:
    """Strip instructional boilerplate from card_text and distill 1-3 core nouns/terms (never appending 'guide')."""
    cleaned = EXPLORE_BOILERPLATE_RE.sub(" ", card_text or "")
    # Remove standalone point badges like "10" and split on punctuation / Chinese conjunctions
    cleaned = re.sub(r"(?:^|\s)\d+(?:\s|$)", " ", cleaned)
    parts = re.split(r"[\s,，。.!！?？:：;；/、\-—–()（）\[\]【】\"'“”‘’|｜]+|(?:和|与|及|的|地|得)", cleaned)
    terms = []
    seen = set()
    for p in parts:
        tok = p.strip()
        if not tok or len(tok) < 2:
            continue
        low = tok.lower()
        if low in EXPLORE_FALLBACK_STOPWORDS or low in seen:
            continue
        # Trim overly long unsegmented CJK clauses to the leading/trailing core phrase (<=6 chars)
        if re.search(r"[\u4e00-\u9fff]", tok) and len(tok) > 6:
            tok = tok[-6:]
            low = tok.lower()
            if low in seen:
                continue
        seen.add(low)
        terms.append(tok)
        if len(terms) >= max_terms:
            break
    if not terms:
        return "travel deals"
    return " ".join(terms[:max_terms])


def map_explore_query(card_text: str) -> str:
    for pattern, query in EXPLORE_TOPIC_RULES:
        if re.search(pattern, card_text or "", re.IGNORECASE):
            return query
    return _extract_short_explore_fallback(card_text, max_terms=3)


def alt_explore_query(card_text: str) -> str:
    if re.search(r"歌词|lyrics|song", card_text or "", re.IGNORECASE):
        return "周杰伦 稻香 歌词"
    if re.search(r"video\s*games?|videogames?|gaming|电子游戏|主机游戏|电竞|游戏", card_text or "", re.IGNORECASE):
        return "Elden Ring"
    primary = map_explore_query(card_text)
    if primary in EXPLORE_ALT_QUERY_MAP:
        return EXPLORE_ALT_QUERY_MAP[primary]
    short_fb = _extract_short_explore_fallback(card_text, max_terms=2)
    if short_fb and short_fb.lower() != primary.lower():
        return short_fb
    # Drop leading modifier word if primary has >=3 words (e.g. "home internet plans" -> "internet plans")
    words = primary.split()
    if len(words) >= 3:
        return " ".join(words[1:3])
    return primary


def resolve_explore_url(href: str) -> str:
    h = (href or "").strip()
    if h.startswith("http://") or h.startswith("https://"):
        return h
    if h.startswith("/"):
        return "https://rewards.bing.com" + h
    return "https://www.bing.com/?form=ML2PCR&OCID=ML2PCR&PUBL=RewardsDO&CREA=ML2PCR&PC=ML2PCR"


def jitter_swipe(mc: MCPClient, x1: int, y1: int, x2: int, y2: int, duration_ms: int = 220):
    """Execute a swipe with human-like ±18px / ±35ms jitter in 720x1600 ref space, keeping x inside safe middle band [140..440]."""
    jx1 = max(140, min(440, x1 + random.randint(-18, 18)))
    jx2 = max(140, min(440, x2 + random.randint(-18, 18)))
    jy1 = max(180, min(1420, y1 + random.randint(-18, 18)))
    jy2 = max(150, min(1380, y2 + random.randint(-18, 18)))
    dur = max(90, duration_ms + random.randint(-35, 35))
    return mc.swipe_ref(jx1, jy1, jx2, jy2, duration_ms=dur)


def clean_headline_to_query(text: str) -> str:
    """Turn a raw news headline into a clean, natural 3-7 word search phrase (6..42 chars)."""
    s = re.sub(r"[\"'“”‘’()\[\]{}【】<>《》|｜—–·•:：;；!?！？,，.。]+", " ", text or "")
    s = re.sub(r"\s+", " ", s).strip()
    if not s:
        return ""
    if " " in s:
        words = s.split(" ")[:7]
        s = " ".join(words)
    if len(s) > 42:
        s = s[:42].rsplit(" ", 1)[0] if " " in s[:42] else s[:42]
    return s.strip() if 6 <= len(s) <= 42 else ""


def build_fresh_search_queries(mc: MCPClient, tid: str, count: int = 28) -> list:
    """Fetch today's live Bing News headlines as fresh non-repeating search queries,
    shuffled and supplemented with the expanded SEARCH_QUERY_POOL.
    """
    live_queries = []
    seen = set()
    try:
        mc.cdp(tid, "Page.navigate", {"url": "https://www.bing.com/news"})
        time.sleep(random.uniform(2.3, 3.1))
        raw = mc.eval_js(
            tid,
            """
            (() => {
              const out = [];
              for (const a of Array.from(document.querySelectorAll("a.title, .news-card a, [class*=trending] a, h2 a, h3 a"))) {
                const t = (a.innerText || "").replace(/\\s+/g, " ").trim();
                if (t.length >= 12 && t.length <= 120) out.push(t);
                if (out.length >= 40) break;
              }
              return out;
            })()
            """,
        ) or []
        for h in raw:
            q = clean_headline_to_query(h)
            if q and q.lower() not in seen:
                seen.add(q.lower())
                live_queries.append(q)
    except Exception:
        pass

    random.shuffle(live_queries)
    pool_copy = [q for q in SEARCH_QUERY_POOL if q.lower() not in seen]
    random.shuffle(pool_copy)
    combined = live_queries + pool_copy
    return combined[:count]


def do_bing_search(mc: MCPClient, tid: str, query: str, wait_sec: float = 6.0) -> dict:
    mode = mc.eval_js(
        tid,
        f"""
        (() => {{
          const q = {json.dumps(query)};
          const input = document.querySelector("#sb_form_q, input[name=q]");
          const form = document.querySelector("#sb_form, form[action*='/search']");
          if (input && form) {{
            input.focus();
            input.value = q;
            input.dispatchEvent(new Event("input", {{bubbles: true}}));
            form.submit();
            return "form";
          }}
          location.href = "https://www.bing.com/search?q=" + encodeURIComponent(q) + "&form=QBRE&pc=EMMX01";
          return "nav";
        }})()
        """,
    )
    time.sleep(random.uniform(max(5.5, wait_sec - 0.3), wait_sec + 2.6))
    chk = mc.eval_js(
        tid,
        f"""
        (() => {{
          const txt = (document.body ? document.body.innerText : "").slice(0, 1000);
          return {{
            url: location.href,
            title: document.title,
            captcha: new RegExp({json.dumps(CAPTCHA_RE.pattern)}, "i").test(txt),
          }};
        }})()
        """,
    )
    chk["mode"] = mode
    chk["query"] = query
    if chk.get("captcha"):
        raise RuntimeError(f"CAPTCHA detected on Bing search ({query}); stopping immediately per safety policy.")
    return chk


def daily_rotated_queries(count: int) -> list:
    today_key = datetime.date.today().isoformat()
    seed = int(hashlib.sha256(today_key.encode()).hexdigest()[:8], 16)
    n = len(SEARCH_QUERY_POOL)
    offset = seed % n
    ordered = SEARCH_QUERY_POOL[offset:] + SEARCH_QUERY_POOL[:offset]
    return ordered[:count]


def cmd_status(mc: MCPClient, args):
    st = mc.call_json("phone_status")
    out = {
        "battery_percent": get_battery_level(args.adb, status=st),
        "phone_status": st,
    }
    if (st.get("guard") or {}).get("state") == "active" and (st.get("cdp") or {}).get("available"):
        try:
            tid = ensure_edge_target(mc)
            out["rewards_snapshot"] = parse_earn_snapshot(mc, tid, open_modal=True)
        except Exception as e:
            out["rewards_snapshot_error"] = str(e)
    print(json.dumps(out, ensure_ascii=False, indent=2))


def cdp_click_rect(mc: MCPClient, tid: str, rect: dict):
    x = rect["x"] + rect["w"] / 2.0
    y = rect["y"] + rect["h"] / 2.0
    mc.cdp(tid, "Input.dispatchMouseEvent", {"type": "mouseMoved", "x": x, "y": y})
    mc.cdp(tid, "Input.dispatchMouseEvent", {"type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1})
    mc.cdp(tid, "Input.dispatchMouseEvent", {"type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1})


def complete_dashboard_daily_set(mc: MCPClient, tid: str) -> tuple:
    """Complete today's Daily Set cards on rewards.bing.com/dashboard.
    Returns (completed_list, interactive_manual_list).
    - Daily Poll (+10) & retryable 3-question Quiz (+30): auto-completed via real CDP clicks.
    - Accuracy-scored quizzes like 'This or That' (+50): NOT blind-clicked; returned in
      interactive_manual_list so the AI agent can answer each question accurately.
    """
    done = []
    manual = []
    mc.cdp(tid, "Page.navigate", {"url": "https://rewards.bing.com/dashboard"})
    time.sleep(3.5)
    cards = mc.eval_js(
        tid,
        """
        (() => {
          function isCardDone(el, flatText) {
            const cardLines = (el.innerText || "").split("\\n").map(s => s.trim()).filter(Boolean);
            if (cardLines.some(l => /^(已完成|完成|Completed)$/i.test(l))) return true;
            return /(?:^|[\\s\\d])(?:已完成|Completed)(?:[\\s.,!]|$)|(?:^|[\\s\\d])完成(?:\\s*$)/i.test(flatText);
          }
          function hasPoints(el, flatText) {
            const cardLines = (el.innerText || "").split("\\n").map(s => s.trim()).filter(Boolean);
            if (cardLines.some(l => /^\\+?(?:5|10|15|20|30|40|50)$/.test(l))) return true;
            return /\\+\\d+/.test(flatText);
          }

          // Prefer anchors inside the "Daily set / 每日活动" section container (supports new /rewards/checkuser? hrefs)
          let scopeLinks = [];
          const headings = Array.from(document.querySelectorAll("h1, h2, h3, h4, div, span"));
          const dsHead = headings.find(h => /^(Daily\\s*set|每日活动|每日任务集)$/i.test((h.innerText || "").trim()) && h.children.length <= 2);
          if (dsHead) {
            let box = dsHead.parentElement;
            for (let up = 0; up < 5 && box; up++) {
              const aList = Array.from(box.querySelectorAll("a[href]")).filter(a => {
                const href = a.getAttribute("href") || "";
                return href.includes("bing.com") || href.includes("rewards.bing.com");
              });
              if (aList.length >= 2 && aList.length <= 6) {
                scopeLinks = aList;
                break;
              }
              box = box.parentElement;
            }
          }
          const allLinks = scopeLinks.length ? scopeLinks : Array.from(document.querySelectorAll("a[href]"));
          const seen = new Set();
          const res = [];
          for (const a of allLinks) {
            const href = a.getAttribute("href") || "";
            if (!href || seen.has(href)) continue;
            const txt = (a.innerText || "").replace(/\\s+/g, " ").trim();
            if (!txt || isCardDone(a, txt) || !hasPoints(a, txt)) continue;
            const legacyMatch = href.includes("DailySet") || href.includes("RewardsDailyPoll") || href.includes("REWARDSQUIZ") || href.includes("PollScenario") || href.includes("/rewards/checkuser");
            if (scopeLinks.length || legacyMatch) {
              seen.add(href);
              res.push({text: txt.slice(0, 120), href});
            }
          }
          return res;
        })()
        """,
    ) or []

    for card in cards:
        txt = card["text"]
        href = card["href"]
        is_this_or_that = bool(re.search(r"this\s*or\s*that|二选一|\+50", txt, re.IGNORECASE)) or "ThisOrThat" in href
        if is_this_or_that:
            manual.append({"reason": "accuracy_scored_quiz_requires_ai_reasoning", **card})
            continue

        is_poll = "Poll" in href or "PollScenario" in href or "投票" in txt or "poll" in txt.lower()
        is_quiz = "Quiz" in href or "QUIZ" in href or "quiz" in href.lower() or "问答" in txt or "测验" in txt or "quiz" in txt.lower()

        # Always click from dashboard first so Rewards registers card activation
        mc.cdp(tid, "Page.navigate", {"url": "https://rewards.bing.com/dashboard"})
        time.sleep(2.2)
        hint = txt.split(" ")[0][:12]
        mc.eval_js(
            tid,
            f"""
            (() => {{
              const wantHref = {json.dumps(href)};
              const links = Array.from(document.querySelectorAll("a[href]"));
              let el = wantHref ? links.find(a => (a.getAttribute("href") || "") === wantHref || a.href === wantHref) : null;
              if (!el) {{
                const h = {json.dumps(hint)};
                el = links.find(a => (a.innerText || "").replace(/\\s+/g, " ").includes(h));
              }}
              if (el) {{ el.removeAttribute("target"); el.scrollIntoView({{block: "center"}}); el.click(); return true; }}
              return false;
            }})()
            """,
        )
        time.sleep(3.5)

        if is_poll:
            pick = mc.eval_js(
                tid,
                """
                (() => {
                  const opts = Array.from(document.querySelectorAll("acf-button-standard.btom_opt, .btom_opts > *, #btoption0"));
                  const el = opts[0];
                  if (!el) return null;
                  el.scrollIntoView({block: "center"});
                  const r = el.getBoundingClientRect();
                  return {text: (el.innerText || "").trim(), x: r.left, y: r.top, w: r.width, h: r.height};
                })()
                """,
            )
            if pick and pick.get("w", 0) > 0:
                cdp_click_rect(mc, tid, pick)
                time.sleep(2.0)
            done.append({"type": "poll", "card": txt[:60]})
        elif is_quiz:
            tried_by_q = {}
            for _ in range(15):
                info = mc.eval_js(
                    tid,
                    """
                    (() => {
                      const box = document.querySelector(".btom_opts")?.closest("li, div.b_ans") || document.body;
                      const t = (box.innerText || "").slice(0, 600);
                      if (/30\\/30|干得好|Great job|You've earned|你已获得|获得 30/i.test(t)) return {done: true};
                      // Check if a "Next / 下一题" button is visible and click it to advance immediately
                      const nextEl = Array.from(document.querySelectorAll("acf-button-standard, button, a")).find(e => {
                        const s = (e.innerText || "").trim();
                        return /^(下一题|下一步|下一个|Next|Next question)$/i.test(s) && e.getBoundingClientRect().width > 0;
                      });
                      if (nextEl) {
                        const r = nextEl.getBoundingClientRect();
                        return {done: false, nextBtn: {x: r.left, y: r.top, w: r.width, h: r.height}};
                      }
                      const opts = Array.from(document.querySelectorAll("acf-button-standard.btom_opt, .btom_opts > *"));
                      if (!opts.length) return {done: false, empty: true};
                      opts[0].scrollIntoView({block: "center"});
                      const items = opts.map(e => {
                        const r = e.getBoundingClientRect();
                        return {
                          text: (e.innerText || "").trim(),
                          correctAttr: e.getAttribute("iscorrectoption") || "",
                          x: r.left, y: r.top, w: r.width, h: r.height
                        };
                      });
                      const qKey = t.split("\\n").slice(0, 3).join("|");
                      return {done: false, qKey, items};
                    })()
                    """,
                )
                if info.get("done") or info.get("empty"):
                    break
                if info.get("nextBtn"):
                    cdp_click_rect(mc, tid, info["nextBtn"])
                    time.sleep(1.2)
                    continue
                items = info.get("items") or []
                tried = tried_by_q.setdefault(info.get("qKey", ""), set())
                pick = next((it for it in items if it.get("correctAttr", "").lower() == "true" and it["w"] > 0), None)
                if not pick:
                    pick = next((it for it in items if it["text"] not in tried and it["w"] > 0), items[0] if items else None)
                if not pick:
                    break
                tried.add(pick["text"])
                cdp_click_rect(mc, tid, pick)
                time.sleep(1.5)
            done.append({"type": "quiz", "card": txt[:60]})
        else:
            done.append({"type": "click", "card": txt[:60]})
    return done, manual


def wait_rewards_page_hydrated(mc: MCPClient, tid: str, url: str, path_substr: str, marker_regex: str, timeout_sec: float = 10.0) -> bool:
    """Navigate to a Microsoft Rewards SPA page and wait until hydrated (avoiding premature empty reads)."""
    mc.cdp(tid, "Page.navigate", {"url": url})
    time.sleep(1.5)
    deadline = time.monotonic() + timeout_sec
    while time.monotonic() < deadline:
        chk = mc.eval_js(
            tid,
            f"""
            (() => {{
              const raw = document.body ? document.body.innerText : "";
              const onPath = location.pathname.includes({json.dumps(path_substr)});
              const re = new RegExp({json.dumps(marker_regex)}, "i");
              return {{
                ready: document.readyState,
                onPath,
                hydrated: onPath && raw.length > 120 && re.test(raw),
              }};
            }})()
            """,
        ) or {}
        if chk.get("ready") == "complete" and chk.get("hydrated"):
            time.sleep(0.5)
            return True
        if not chk.get("onPath"):
            mc.cdp(tid, "Page.navigate", {"url": url})
            time.sleep(1.2)
            continue
        time.sleep(0.6)
    return False


def complete_earn_daily_cards(mc: MCPClient, tid: str, cards: list) -> tuple[list, list]:
    """Click uncompleted Keep earning / daily activity cards (+5/+10/+15) on /earn.

    Matches uncompleted anchors by exact href first (tie-breaking by title hint when multiple cards
    share an href, such as two /spotlight/imagepuzzle cards), resilient to Edge Auto-Translate.
    Interactive quizzes/polls are never blindly clicked; image puzzles are opened once (zero penalty)
    and flagged in interactive_tasks if still uncompleted afterwards.
    """
    clicked_done = []
    interactive_tasks = []
    puzzles_tried = []

    for card in cards or []:
        txt = card.get("text") or ""
        href = card.get("href") or ""
        if "/earn/quest/" in href:
            continue
        if INTERACTIVE_DAILY_RE.search(txt):
            interactive_tasks.append({"text": txt, "href": href, "reason": "interactive_quiz_or_poll"})
            continue

        is_puzzle = bool(PUZZLE_DAILY_RE.search(txt) or PUZZLE_DAILY_RE.search(href))
        title_hint = txt.split(" ")[0][:16] if txt else ""
        if "/earn" not in (mc.eval_js(tid, "location.href") or ""):
            wait_rewards_page_hydrated(
                mc,
                tid,
                "https://rewards.bing.com/earn",
                "/earn",
                r"Keep earning|日常任务|继续赚取|Explore on Bing|在必应上浏览|在必应上探索",
                timeout_sec=10.0,
            )

        clicked = mc.eval_js(
            tid,
            f"""
            (() => {{
              const wantHref = {json.dumps(href)};
              const hint = {json.dumps(title_hint)}.toLowerCase();
              function isDone(el, flat) {{
                const lines = (el.innerText || "").split("\\n").map(s => s.trim()).filter(Boolean);
                if (lines.some(l => /^(已完成|完成|Completed)$/i.test(l))) return true;
                return /(?:^|[\\s\\d])(?:已完成|Completed)(?:[\\s.,!]|$)|(?:^|[\\s\\d])完成(?:\\s*$)/i.test(flat);
              }}
              const candidates = [];
              for (const a of Array.from(document.querySelectorAll("a[href]"))) {{
                const flat = (a.innerText || "").replace(/\\s+/g, " ").trim();
                if (!flat || isDone(a, flat)) continue;
                const aHref = a.getAttribute("href") || "";
                const hrefMatch = Boolean(wantHref) && aHref === wantHref;
                const hintMatch = Boolean(hint) && flat.toLowerCase().includes(hint);
                if (hrefMatch && hintMatch) candidates.push({{score: 3, el: a}});
                else if (hrefMatch) candidates.push({{score: 2, el: a}});
                else if (hintMatch && /\\+\\d+/.test(flat)) candidates.push({{score: 1, el: a}});
              }}
              candidates.sort((a, b) => b.score - a.score);
              const pick = candidates[0] ? candidates[0].el : null;
              if (!pick) return false;
              pick.removeAttribute("target");
              pick.scrollIntoView({{block: "center"}});
              pick.click();
              return true;
            }})()
            """,
        )
        if not clicked and href.startswith("https://www.bing.com/"):
            mc.cdp(tid, "Page.navigate", {"url": href})
            clicked = True
        if clicked:
            time.sleep(5.5)
            clicked_done.append(txt[:80])
            if is_puzzle:
                puzzles_tried.append({"text": txt, "href": href})

    if puzzles_tried:
        post = parse_earn_snapshot(mc, tid, open_modal=False)
        still_open = post.get("dailyCards") or []
        for pcard in puzzles_tried:
            p_href = pcard.get("href") or ""
            p_head = (pcard.get("text") or "").split(" ")[0].lower()
            still_present = any(
                (c.get("href") == p_href)
                or (p_head and p_head in (c.get("text") or "").lower())
                for c in still_open
            )
            if still_present:
                interactive_tasks.append(
                    {
                        "text": pcard["text"],
                        "href": p_href,
                        "reason": "image_puzzle_requires_manual_solve",
                    }
                )
    return clicked_done, interactive_tasks


def complete_earn_quests(mc: MCPClient, tid: str) -> dict:
    """Activate and click unlocked point-bearing Bing quest/punch-card steps on mobile Edge.

    Skips third-party promo / sweepstakes-only quests (Spotify, Discord Nitro, Sea of Thieves,
    Explore with Bing raffle) unless the quest card explicitly advertises +N points.
    """
    snap = parse_earn_snapshot(mc, tid, open_modal=False)
    quest_cards = snap.get("questCards") or []
    skipped_promo = []
    target_quests = []
    for qc in quest_cards:
        q_url = qc.get("href") or ""
        q_txt = qc.get("text") or ""
        if qc.get("done"):
            continue
        if qc.get("isPromo") or is_promo_quest(q_url, q_txt):
            skipped_promo.append({"url": q_url, "title": q_txt[:80]})
            continue
        target_quests.append({"url": q_url, "title": q_txt[:100]})

    steps_done = 0
    details = []
    for q in target_quests[:6]:
        q_url = q["url"]
        clicked = set()
        q_clicks = []
        before_status = ""
        after_status = ""
        for _ in range(6):
            wait_rewards_page_hydrated(mc, tid, q_url, "/earn/quest/", r"任务|tasks?|活动|activities|状态|status", timeout_sec=8.0)
            info = mc.eval_js(
                tid,
                r"""
                (() => {
                  const scope = document.querySelector("main") || document.body;
                  if (!scope) return {status: "", candidates: []};
                  const raw = scope.innerText || "";
                  const sm = raw.match(/(\d+\s*\/\s*\d+\s*(?:任务|tasks?))/i);
                  const status = sm ? sm[1].replace(/\s+/g, " ") : "";
                  const forbid = /discord|nitro|spotify|game\s*pass|sea\s*of\s*thieves|seaofthieves|盗贼之海|购买|下单|支付|install|download|下载应用|安装/i;
                  const actRe = /activate|start|begin|激活|开始|立即开始|开启/i;
                  function isElDone(el, label) {
                    const lines = (el.innerText || "").split("\n").map(s => s.trim()).filter(Boolean);
                    if (lines.some(l => /^(已完成|完成|Completed)$/i.test(l))) return true;
                    return /(?:^|[\s\d])(?:已完成|Completed)(?:[\s.,!]|$)|(?:^|[\s\d])完成(?:\s*$)/i.test(label);
                  }
                  const out = [];
                  for (const el of Array.from(scope.querySelectorAll("a[href], button"))) {
                    const r = el.getBoundingClientRect();
                    if (r.width <= 0 || r.height <= 0) continue;
                    if (el.getAttribute("aria-disabled") === "true" || el.disabled) continue;
                    const href = el.getAttribute("href") || "";
                    const label = ((el.innerText || "") + " " + (el.getAttribute("aria-label") || "")).replace(/\s+/g, " ").trim();
                    if (!label || isElDone(el, label) || forbid.test(label) || forbid.test(href)) continue;
                    if (href.includes("rwgbopen=1") || href.includes("/apps/rewards") || href.includes("/redeem")) continue;
                    const isRewardsHost = href.includes("rewards.bing.com") || href.startsWith("/");
                    if (!href || isRewardsHost) {
                      if (actRe.test(label)) {
                        out.push({key: "quest_start", href, label: label.slice(0, 80), isAct: true});
                      }
                      continue;
                    }
                    if (href.includes("bing.com")) {
                      out.push({key: href, href, label: label.slice(0, 80), isAct: false});
                    }
                  }
                  return {status, candidates: out};
                })()
                """,
            ) or {}
            if not before_status:
                before_status = info.get("status") or ""
            after_status = info.get("status") or after_status
            candidates = info.get("candidates") or []
            chosen = next((c for c in candidates if c["key"] not in clicked), None)
            if not chosen:
                break
            clicked.add(chosen["key"])
            if chosen.get("isAct"):
                ok = mc.eval_js(
                    tid,
                    f"""
                    (() => {{
                      const scope = document.querySelector("main") || document.body;
                      const want = {json.dumps(chosen["label"])};
                      for (const el of Array.from(scope.querySelectorAll("a[href], button"))) {{
                        const lbl = ((el.innerText || "") + " " + (el.getAttribute("aria-label") || "")).replace(/\\s+/g, " ").trim().slice(0, 80);
                        if (lbl === want && el.getAttribute("aria-disabled") !== "true" && !el.disabled) {{
                          el.removeAttribute("target");
                          el.scrollIntoView({{block: "center"}});
                          el.click();
                          return true;
                        }}
                      }}
                      return false;
                    }})()
                    """,
                )
                if ok:
                    steps_done += 1
                    q_clicks.append(chosen["label"])
                    time.sleep(3.5)
            elif chosen.get("href"):
                mc.cdp(tid, "Page.navigate", {"url": chosen["href"]})
                steps_done += 1
                q_clicks.append(chosen["label"])
                time.sleep(4.5)

        if q_clicks:
            wait_rewards_page_hydrated(mc, tid, q_url, "/earn/quest/", r"任务|tasks?|活动|activities|状态|status", timeout_sec=8.0)
            after_info = mc.eval_js(
                tid,
                r"""
                (() => {
                  const raw = (document.querySelector("main") || document.body)?.innerText || "";
                  const sm = raw.match(/(\d+\s*\/\s*\d+\s*(?:任务|tasks?))/i);
                  return sm ? sm[1].replace(/\s+/g, " ") : "";
                })()
                """,
            ) or ""
            if after_info:
                after_status = after_info
        details.append(
            {
                "url": q_url,
                "title": q["title"],
                "before_status": before_status,
                "after_status": after_status,
                "clicked": q_clicks,
                "note": "advanced" if (after_status and before_status and after_status != before_status) else ("cooldown_24h_or_locked" if not q_clicks else "clicked_check_24h_cooldown"),
            }
        )
    return {
        "found": len(target_quests),
        "skipped_promo": len(skipped_promo),
        "steps_done": steps_done,
        "details": details,
    }


def read_dashboard_ready_to_claim(mc: MCPClient, tid: str, page_url: str = "https://rewards.bing.com/dashboard") -> dict:
    """Read-only inspection of the 'Ready to claim' / '准备认领' bonus button on /dashboard or /earn."""
    path_sub = "/dashboard" if "/dashboard" in page_url else "/earn"
    wait_rewards_page_hydrated(
        mc,
        tid,
        page_url,
        path_sub,
        r"Available points|可用积分|Dashboard|仪表盘|Earn|赚取|Ready to claim|准备认领|准备领取",
        timeout_sec=10.0,
    )
    info = mc.eval_js(
        tid,
        r"""
        (() => {
          const re = /ready\s*to\s*claim|可领取|准备领取|准备认领|领取奖励|claim\s*bonus/i;
          for (const el of Array.from(document.querySelectorAll("button, a, [role=button]"))) {
            const r = el.getBoundingClientRect();
            if (r.width <= 0 || r.height <= 0) continue;
            const txt = ((el.innerText || "") + " " + (el.getAttribute("aria-label") || "")).replace(/\s+/g, " ").trim();
            if (re.test(txt)) {
              return {
                found: true,
                text: txt,
                disabled: el.getAttribute("aria-disabled") === "true" || Boolean(el.disabled),
                rect: {x: r.left, y: r.top, w: r.width, h: r.height},
              };
            }
          }
          return {found: false, text: "", disabled: false, rect: null};
        })()
        """,
    ) or {"found": False, "text": "", "disabled": False, "rect": None}
    info["page_url"] = page_url
    info["ready_points"] = parse_ready_to_claim_points(info.get("text") or "") if info.get("found") else 0
    return info


def claim_dashboard_bonus(mc: MCPClient, tid: str) -> dict:
    """Open and claim any ready-to-claim bonus points panel on Dashboard or Earn.

    Supports English ('Ready to claim' / 'Claim') and Chinese / Edge Auto-Translate
    ('准备认领' / '准备领取' / '可领取' / '主张' / '认领' / '领取').
    Skips clicking when ready_points == 0, and verifies post-click state.
    """
    for page_url in ("https://rewards.bing.com/dashboard", "https://rewards.bing.com/earn"):
        before = read_dashboard_ready_to_claim(mc, tid, page_url=page_url)
        if not before.get("found"):
            continue
        ready_pts = before.get("ready_points")
        if ready_pts == 0 or before.get("disabled"):
            return {
                "status": "none_available",
                "page_url": page_url,
                "before_ready": ready_pts or 0,
                "after_ready": ready_pts or 0,
                "trigger_text": before.get("text", ""),
                "claimed_button": "",
            }

        opened = mc.eval_js(
            tid,
            r"""
            (() => {
              const re = /ready\s*to\s*claim|可领取|准备领取|准备认领|领取奖励|claim\s*bonus/i;
              for (const el of Array.from(document.querySelectorAll("button, a, [role=button]"))) {
                const r = el.getBoundingClientRect();
                if (r.width <= 0 || r.height <= 0) continue;
                if (el.getAttribute("aria-disabled") === "true" || el.disabled) continue;
                const txt = ((el.innerText || "") + " " + (el.getAttribute("aria-label") || "")).replace(/\s+/g, " ").trim();
                if (re.test(txt)) {
                  el.scrollIntoView({block: "center"});
                  const nr = el.getBoundingClientRect();
                  el.click();
                  return {ok: true, rect: {x: nr.left, y: nr.top, w: nr.width, h: nr.height}};
                }
              }
              return {ok: false};
            })()
            """,
        ) or {}
        if not opened.get("ok"):
            continue
        time.sleep(2.0)

        claim_pick = mc.eval_js(
            tid,
            r"""
            (() => {
              const containers = Array.from(document.querySelectorAll("[role=dialog], [aria-modal=true], aside, section, main"));
              const root = containers.length ? containers : [document.body];
              const exactRe = /^(claim(\s*(now|bonus|points|all|\d+))?|领取|立即领取|领取积分|领取奖励|认领|立即认领|主张)$/i;
              const looseRe = /claim|领取|认领|主张/i;
              const skipRe = /ready\s*to\s*claim|可领取|准备领取|准备认领|close|关闭|dismiss|account|账户|redeem|兑换/i;
              let fallback = null;
              for (const box of root) {
                for (const el of Array.from(box.querySelectorAll("button, a[role=button], [role=button]"))) {
                  const r = el.getBoundingClientRect();
                  if (r.width <= 0 || r.height <= 0) continue;
                  if (el.getAttribute("aria-disabled") === "true" || el.disabled) continue;
                  const txt = ((el.innerText || "") + " " + (el.getAttribute("aria-label") || "")).replace(/\s+/g, " ").trim();
                  if (!txt || skipRe.test(txt)) continue;
                  if (exactRe.test(txt)) {
                    el.scrollIntoView({block: "center"});
                    const nr = el.getBoundingClientRect();
                    el.click();
                    return {clicked: true, text: txt, rect: {x: nr.left, y: nr.top, w: nr.width, h: nr.height}};
                  }
                  if (!fallback && looseRe.test(txt)) fallback = el;
                }
              }
              if (fallback) {
                fallback.scrollIntoView({block: "center"});
                const nr = fallback.getBoundingClientRect();
                const txt = ((fallback.innerText || "") + " " + (fallback.getAttribute("aria-label") || "")).replace(/\s+/g, " ").trim();
                fallback.click();
                return {clicked: true, text: txt, rect: {x: nr.left, y: nr.top, w: nr.width, h: nr.height}};
              }
              return {clicked: false, text: "", rect: null};
            })()
            """,
        ) or {}

        # If a dialog didn't show a claim button, retry opening with real CDP mouse click once
        if not claim_pick.get("clicked") and opened.get("rect"):
            cdp_click_rect(mc, tid, opened["rect"])
            time.sleep(2.0)
            claim_pick = mc.eval_js(
                tid,
                r"""
                (() => {
                  const containers = Array.from(document.querySelectorAll("[role=dialog], [aria-modal=true], aside, section, main"));
                  const root = containers.length ? containers : [document.body];
                  const exactRe = /^(claim(\s*(now|bonus|points|all|\d+))?|领取|立即领取|领取积分|领取奖励|认领|立即认领|主张)$/i;
                  const looseRe = /claim|领取|认领|主张/i;
                  const skipRe = /ready\s*to\s*claim|可领取|准备领取|准备认领|close|关闭|dismiss|account|账户|redeem|兑换/i;
                  let fallback = null;
                  for (const box of root) {
                    for (const el of Array.from(box.querySelectorAll("button, a[role=button], [role=button]"))) {
                      const r = el.getBoundingClientRect();
                      if (r.width <= 0 || r.height <= 0) continue;
                      if (el.getAttribute("aria-disabled") === "true" || el.disabled) continue;
                      const txt = ((el.innerText || "") + " " + (el.getAttribute("aria-label") || "")).replace(/\s+/g, " ").trim();
                      if (!txt || skipRe.test(txt)) continue;
                      if (exactRe.test(txt)) {
                        el.scrollIntoView({block: "center"});
                        const nr = el.getBoundingClientRect();
                        el.click();
                        return {clicked: true, text: txt, rect: {x: nr.left, y: nr.top, w: nr.width, h: nr.height}};
                      }
                      if (!fallback && looseRe.test(txt)) fallback = el;
                    }
                  }
                  if (fallback) {
                    fallback.scrollIntoView({block: "center"});
                    const nr = fallback.getBoundingClientRect();
                    const txt = ((fallback.innerText || "") + " " + (fallback.getAttribute("aria-label") || "")).replace(/\s+/g, " ").trim();
                    fallback.click();
                    return {clicked: true, text: txt, rect: {x: nr.left, y: nr.top, w: nr.width, h: nr.height}};
                  }
                  return {clicked: false, text: "", rect: null};
                })()
                """,
            ) or {}

        if claim_pick.get("clicked"):
            time.sleep(2.2)
            after = read_dashboard_ready_to_claim(mc, tid, page_url=page_url)
            after_pts = after.get("ready_points") if after.get("found") else 0
            # If JS click didn't decrement ready_points, retry via real CDP mouse click
            if ready_pts is not None and after_pts is not None and after_pts >= ready_pts and claim_pick.get("rect"):
                cdp_click_rect(mc, tid, claim_pick["rect"])
                time.sleep(2.2)
                after = read_dashboard_ready_to_claim(mc, tid, page_url=page_url)
                after_pts = after.get("ready_points") if after.get("found") else 0
            return {
                "status": "claimed",
                "page_url": page_url,
                "before_ready": ready_pts,
                "after_ready": after_pts,
                "trigger_text": before.get("text", ""),
                "claimed_button": claim_pick.get("text", ""),
            }
        # Re-check in case clicking the trigger directly claimed without opening a modal
        after = read_dashboard_ready_to_claim(mc, tid, page_url=page_url)
        after_pts = after.get("ready_points") if after.get("found") else 0
        if ready_pts and (after_pts is None or after_pts < ready_pts):
            return {
                "status": "claimed",
                "page_url": page_url,
                "before_ready": ready_pts,
                "after_ready": after_pts,
                "trigger_text": before.get("text", ""),
                "claimed_button": "direct_trigger",
            }
        return {
            "status": "panel_opened",
            "page_url": page_url,
            "before_ready": ready_pts,
            "after_ready": after_pts,
            "trigger_text": before.get("text", ""),
            "claimed_button": "",
        }
    return {
        "status": "none_available",
        "page_url": "",
        "before_ready": 0,
        "after_ready": 0,
        "trigger_text": "",
        "claimed_button": "",
    }


def run_edge_all(mc: MCPClient, args) -> dict:
    st = require_guard_active(mc)
    battery = get_battery_level(args.adb, status=st)
    tid = ensure_edge_target(mc)
    report = {
        "display_id": mc.display_id,
        "vd_preset": mc.vd_preset,
        "battery_percent": battery,
        "target_id": tid,
        "dashboard_daily_set": [],
        "daily_clicked": [],
        "interactive_tasks": [],
        "explore_done": [],
        "quests": {},
        "bonus_status": "",
        "searches_executed": [],
        "search_status": "skipped_handled_by_nas",
    }

    before = parse_earn_snapshot(mc, tid, open_modal=True)
    report["before"] = {
        "availablePoints": before["availablePoints"],
        "todayPoints": before["todayPoints"],
        "dailyProgress": before["dailyProgress"],
        "exploreProgress": before["exploreProgress"],
        "bingSearch": f"{before['bingSearchCurrent']}/{before['bingSearchCap']}",
    }
    if before["hasCaptcha"] or before["needLogin"]:
        report["stopped_reason"] = "captcha_or_login_required"
        return report

    # 0. Complete Dashboard Daily Set (3 cards: offer + mobile Shadow-DOM quiz + daily poll)
    ds_done, ds_manual = complete_dashboard_daily_set(mc, tid)
    report["dashboard_daily_set"] = ds_done
    report["interactive_tasks"].extend(ds_manual)
    mc.cdp(tid, "Page.navigate", {"url": "https://rewards.bing.com/earn"})
    time.sleep(3.0)

    # 1. Click non-interactive daily cards (+5/+10/+15) & check image puzzles
    daily_clicked, daily_interactive = complete_earn_daily_cards(mc, tid, before["dailyCards"])
    report["daily_clicked"].extend(daily_clicked)
    report["interactive_tasks"].extend(daily_interactive)

    # 2. Complete activated "Explore on Bing" cards (navigate each card.href + entity queries, with retry)
    if before["exploreCards"]:
        for card in before["exploreCards"]:
            mc.cdp(tid, "Page.navigate", {"url": resolve_explore_url(card.get("href"))})
            time.sleep(2.5)
            q = map_explore_query(card["text"])
            res = do_bing_search(mc, tid, q, wait_sec=args.search_interval)
            report["explore_done"].append({"card": card["text"][:60], "href": card.get("href", ""), "query": q, "title": res["title"][:40]})

        retry_chk = parse_earn_snapshot(mc, tid, open_modal=False)
        for card in retry_chk.get("exploreCards") or []:
            txt_c = card["text"]
            mc.cdp(tid, "Page.navigate", {"url": resolve_explore_url(card.get("href"))})
            time.sleep(2.5)
            alt_q = alt_explore_query(txt_c)
            res = do_bing_search(mc, tid, alt_q, wait_sec=args.search_interval)
            report["explore_done"].append({"card": txt_c[:60], "href": card.get("href", ""), "query": alt_q, "retry": True, "title": res["title"][:40]})

    # 2b. Complete Quests (point-bearing punch cards) & claim Bonus panel on mobile Edge
    report["quests"] = complete_earn_quests(mc, tid)
    bonus_res = claim_dashboard_bonus(mc, tid)
    report["bonus_status"] = bonus_res.get("status", "none_available")
    report["bonus_detail"] = bonus_res

    # 3. Check Bing Search cap (skipped by default because NAS handles paced US-workday searches)
    mid = parse_earn_snapshot(mc, tid, open_modal=True)
    cur = mid.get("bingSearchCurrent")
    cap = mid.get("bingSearchCap") or 100
    if not getattr(args, "with_search", False):
        report["search_status"] = "skipped_handled_by_nas"
    elif cur is not None and cur < cap:
        pool = build_fresh_search_queries(mc, tid, count=28)
        pool_idx = 0
        report["search_status"] = "in_progress"
        while cur < cap and pool_idx < len(pool):
            remaining_pts = cap - cur
            batch_cap = random.randint(7, 10)
            batch_n = min(max(1, (remaining_pts + 4) // 5), batch_cap, len(pool) - pool_idx)
            mc.cdp(tid, "Page.navigate", {"url": "https://www.bing.com/"})
            time.sleep(2.5)
            for _ in range(batch_n):
                q = pool[pool_idx]
                pool_idx += 1
                res = do_bing_search(mc, tid, q, wait_sec=args.search_interval)
                report["searches_executed"].append(q)

            check = parse_earn_snapshot(mc, tid, open_modal=True)
            new_cur = check.get("bingSearchCurrent")
            if new_cur is None:
                report["search_status"] = "unknown_counter"
                break
            if new_cur <= cur:
                report["search_status"] = f"cooldown_detected_at_{new_cur}/{cap}"
                mid = check
                break
            cur = new_cur
            mid = check
        if cur is not None and cur >= cap:
            report["search_status"] = "completed"
    elif cur is not None and cur >= cap:
        report["search_status"] = "already_completed"

    # Leave earn page cleanly open with latest state (debounce transient 0/40 SPA reset read)
    after = mid
    if (
        str(after.get("exploreProgress") or "").startswith("0/")
        and (
            (before.get("exploreProgress") and not str(before.get("exploreProgress")).startswith("0/"))
            or (after.get("availablePoints") and before.get("availablePoints") and after.get("availablePoints") != before.get("availablePoints"))
        )
    ):
        time.sleep(2.0)
        recheck = parse_earn_snapshot(mc, tid, open_modal=False)
        if recheck.get("exploreProgress") and not str(recheck.get("exploreProgress")).startswith("0/"):
            after["exploreProgress"] = recheck["exploreProgress"]
            if recheck.get("availablePoints"):
                after["availablePoints"] = recheck["availablePoints"]
            if recheck.get("dailyProgress"):
                after["dailyProgress"] = recheck["dailyProgress"]
    report["after"] = {
        "availablePoints": after["availablePoints"],
        "todayPoints": after["todayPoints"],
        "dailyProgress": after["dailyProgress"],
        "exploreProgress": after["exploreProgress"],
        "bingSearch": f"{after['bingSearchCurrent']}/{after['bingSearchCap']}",
    }
    return report


def run_edge_extras(mc: MCPClient, args) -> dict:
    """Sweep or audit remaining non-search extra points on Edge:
    1) /earn Keep earning click cards (+10/+5) & puzzle detection (Mid-week puzzle +5)
    2) /earn point-bearing Monthly Punch Card Quests (+50, 1 step per 24h)
    3) /dashboard Ready to claim bonus (+5, etc.)
    """
    st = require_guard_active(mc)
    battery = get_battery_level(args.adb, status=st)
    tid = ensure_edge_target(mc)
    audit_only = bool(getattr(args, "audit_only", False))

    before = parse_earn_snapshot(mc, tid, open_modal=False)
    report = {
        "mode": "audit_only" if audit_only else "claim",
        "display_id": mc.display_id,
        "vd_preset": mc.vd_preset,
        "battery_percent": battery,
        "target_id": tid,
        "before": {
            "availablePoints": before["availablePoints"],
            "todayPoints": before["todayPoints"],
            "dailyProgress": before["dailyProgress"],
            "exploreProgress": before["exploreProgress"],
        },
        "ready_to_claim": {},
        "keep_earning_cards": [],
        "point_quests": [],
        "skipped_promo_quests": [],
        "daily_clicked": [],
        "interactive_tasks": [],
        "quests": {},
        "bonus_status": "",
        "bonus_detail": {},
    }
    if before["hasCaptcha"] or before["needLogin"]:
        report["stopped_reason"] = "captcha_or_login_required"
        return report

    for card in before.get("dailyCards") or []:
        txt = card.get("text") or ""
        href = card.get("href") or ""
        kind = (
            "interactive_quiz"
            if INTERACTIVE_DAILY_RE.search(txt)
            else ("puzzle" if (PUZZLE_DAILY_RE.search(txt) or PUZZLE_DAILY_RE.search(href)) else "click_card")
        )
        report["keep_earning_cards"].append({"kind": kind, "text": txt, "href": href})

    for qc in before.get("questCards") or []:
        if qc.get("done"):
            continue
        if qc.get("isPromo") or is_promo_quest(qc.get("href", ""), qc.get("text", "")):
            report["skipped_promo_quests"].append({"text": qc.get("text", ""), "href": qc.get("href", "")})
        else:
            report["point_quests"].append({"text": qc.get("text", ""), "href": qc.get("href", "")})

    ready_info = read_dashboard_ready_to_claim(mc, tid, page_url="https://rewards.bing.com/dashboard")
    report["ready_to_claim"] = {
        "found": ready_info.get("found", False),
        "ready_points": ready_info.get("ready_points", 0),
        "text": ready_info.get("text", ""),
    }

    if audit_only:
        return report

    # Step 1: Claim Keep earning non-interactive click cards (+10/+5) & check puzzles
    daily_clicked, daily_interactive = complete_earn_daily_cards(mc, tid, before.get("dailyCards") or [])
    report["daily_clicked"] = daily_clicked
    report["interactive_tasks"] = daily_interactive

    # Step 2: Advance point-bearing Monthly Punch Card Quests (+50)
    report["quests"] = complete_earn_quests(mc, tid)

    # Step 3: Claim Dashboard Ready to claim bonus (+5, etc.)
    bonus_res = claim_dashboard_bonus(mc, tid)
    report["bonus_status"] = bonus_res.get("status", "none_available")
    report["bonus_detail"] = bonus_res

    after = parse_earn_snapshot(mc, tid, open_modal=False)
    report["after"] = {
        "availablePoints": after["availablePoints"],
        "todayPoints": after["todayPoints"],
        "dailyProgress": after["dailyProgress"],
        "exploreProgress": after["exploreProgress"],
    }
    return report


def cmd_edge_extras(mc: MCPClient, args):
    report = run_edge_extras(mc, args)
    print(json.dumps(report, ensure_ascii=False, indent=2))


def cmd_edge_all(mc: MCPClient, args):
    report = run_edge_all(mc, args)
    print(json.dumps(report, ensure_ascii=False, indent=2))


def ensure_bing_app(mc: MCPClient):
    cold_launch = mc.display_id > 0 and BING_PKG not in mc._launched_on_vd
    fg = mc.foreground_app()
    if cold_launch or fg.get("package") != BING_PKG:
        mc.call("phone_launch_app", {"package": BING_PKG})
        wait_limit = 6.0 if cold_launch else 2.6
        deadline = time.monotonic() + wait_limit
        time.sleep(1.8)
        while time.monotonic() < deadline:
            try:
                cur_fg = mc.foreground_app()
                if cur_fg.get("package") == BING_PKG:
                    tgts = find_bing_webview_targets(mc)
                    if tgts["feed"] or tgts["rewards"]:
                        time.sleep(0.5)
                        return
            except Exception:
                pass
            time.sleep(0.6)


def find_bing_webview_targets(mc: MCPClient) -> dict:
    """Return {'feed': tid_or_None, 'rewards': tid_or_None} from Bing WebView CDP (@webview_devtools_remote_<pid>)."""
    out = {"feed": None, "rewards": None}
    try:
        res = mc.call_json("cdp_list_targets", {"socket": BING_PKG})
    except Exception:
        return out
    if not res.get("available"):
        return out
    for t in res.get("targets") or []:
        if t.get("type") != "page":
            continue
        url = t.get("url") or ""
        title = t.get("title") or ""
        if "superapp.msn.com/homepagefeed" in url:
            out["feed"] = t["id"]
        elif title == "Rewards" or "miniapps" in url:
            out["rewards"] = t["id"]
    return out


def tap_ui_node_by_labels(mc: MCPClient, labels: list) -> bool:
    """Use 4ms phone_ui_tree + phone_tap_node to tap a matching UI element on Display #0.
    Skipped on VirtualDisplay (display_id > 0) because UIAutomator/Accessibility targets Display #0.
    """
    if mc.display_id > 0:
        return False
    try:
        tree = mc.call_json("phone_ui_tree", {})
        nodes = tree.get("nodes") or []
    except Exception:
        return False
    # Exact case-insensitive match first, then substring match.
    for want in labels:
        wl = want.strip().lower()
        if not wl:
            continue
        for nd in nodes:
            if (nd.get("label") or "").strip().lower() == wl:
                mc.call("phone_tap_node", {"id": nd["id"]})
                return True
    for want in labels:
        wl = want.strip().lower()
        if not wl:
            continue
        for nd in nodes:
            if wl in (nd.get("label") or "").lower():
                mc.call("phone_tap_node", {"id": nd["id"]})
                return True
    return False


def tap_bing_rewards_entry(mc: MCPClient, use_apps_fallback: bool = False):
    """Open the Rewards entry on Bing Home via UI tree (Display #0) or scaled ref coords (VirtualDisplay)."""
    if not use_apps_fallback and tap_ui_node_by_labels(mc, ["Rewards", "Microsoft Rewards", "积分"]):
        return
    if mc.display_id > 0:
        # Reset any open web tab cleanly back to Bing Home via sapphire:// deeplink
        try:
            mc.call("phone_open_deeplink", {"uri": "sapphire://home", "package": BING_PKG})
            time.sleep(1.5)
        except Exception:
            mc.tap_ref(86, 1545)
            time.sleep(0.8)
        if use_apps_fallback:
            # Bottom-right Apps tab -> "今日积分 / Today's points" banner at top
            mc.tap_ref(634, 1545)
            time.sleep(1.2)
            mc.tap_ref(420, 260)
        else:
            # Bing Home "Rewards" shortcut card sits at y≈65% (ref 165, 1040)
            mc.tap_ref(165, 1040)
        return
    if not tap_ui_node_by_labels(mc, ["首页", "Home"]):
        mc.tap_ref(86, 1545)
        time.sleep(0.6)
        mc.tap_ref(86, 1545)
    time.sleep(0.8)
    if not tap_ui_node_by_labels(mc, ["Rewards", "Microsoft Rewards", "积分"]):
        mc.tap_ref(165, 1040)


def ensure_bing_rewards_webview(mc: MCPClient) -> str:
    """Open Bing App Rewards panel and return its WebView target_id if LSPosed WebView Debug is active, else None."""
    ensure_bing_app(mc)
    tgts = find_bing_webview_targets(mc)
    if tgts["rewards"]:
        return tgts["rewards"]
    tap_bing_rewards_entry(mc, use_apps_fallback=False)
    for _ in range(8):
        time.sleep(0.7)
        tgts = find_bing_webview_targets(mc)
        if tgts["rewards"]:
            return tgts["rewards"]
    if mc.display_id > 0:
        tap_bing_rewards_entry(mc, use_apps_fallback=True)
        for _ in range(8):
            time.sleep(0.7)
            tgts = find_bing_webview_targets(mc)
            if tgts["rewards"]:
                return tgts["rewards"]
    return None


def read_bing_rewards_dom(mc: MCPClient, r_tid: str, refresh: bool = True) -> dict:
    """Read live Bing Rewards miniapp points, check-in status, and Read-to-Earn progress in ~20ms (0 screenshots)."""
    if refresh:
        # Left-side pull-to-refresh clears any stale 1-day-old cache cleanly
        mc.swipe_ref(260, 460, 260, 1150, duration_ms=220)
        time.sleep(2.2)
    return mc.eval_js(
        r_tid,
        """
        (() => {
          const txt = (document.body?.innerText || "");
          const ptsM = txt.match(/([\\d,]+)\\s*\\n\\s*(?:积分|points?)/i);
          const todayM = txt.match(/(?:今日积分|Today['’]s points)\\s*\\n\\s*(\\d+\\/\\d+)/i);
          const readM = txt.match(/(?:阅读以赚取|Read to earn)[\\s\\S]{0,60}?(\\d+(?:\\s*\\/\\s*30)?)/i);
          const checkinM = txt.match(/(?:签入|Check in)\\s*\\n\\s*(\\d+)/i);

          // Scope strictly to the "签入 / Check in" .check-in-template section (ignore "搜索 1 次" / "每日活动" rows)
          const templates = Array.from(document.querySelectorAll(".check-in-template"));
          const checkinSec = templates.find(sec => {
            const t = (sec.querySelector(".task-cards-header .title, .title")?.innerText || "").trim();
            return /^(签入|Check in)$/i.test(t);
          }) || templates[0] || document;
          const cardEls = Array.from(checkinSec.querySelectorAll(".check-in-card")).slice(0, 7);
          let activeDay = null;
          let hasChecked = false;
          const days = cardEls.map((c, idx) => {
            const w = c.querySelector(".streak-card-wrapper");
            const cls = w ? String(w.className || "") : "";
            const isChecked = !!c.querySelector(".streak-card-wrapper.checked, .checked-in-tick") || /\\bchecked\\b/.test(cls);
            const isActive = !isChecked && (!!c.querySelector(".streak-card-wrapper.active") || /\\bactive\\b/.test(cls));
            const isInactive = !isChecked && !isActive && (!!c.querySelector(".inActive") || /\\binActive\\b/i.test(cls));
            if (isChecked) hasChecked = true;
            if (isActive && activeDay === null) activeDay = idx + 1;
            return {
              text: (c.innerText || "").replace(/\\s+/g, " ").trim(),
              state: isChecked ? "checked" : (isActive ? "active" : "inactive"),
              checked: isChecked,
              active: isActive,
              inactive: isInactive,
            };
          });
          return {
            cdp_mode: true,
            points: ptsM ? ptsM[1] : null,
            todayProgress: todayM ? todayM[1] : null,
            readToEarn: readM ? readM[1].replace(/\\s+/g, "") : null,
            checkinReward: checkinM ? checkinM[1] : null,
            checkinDone: activeDay === null && hasChecked,
            activeCheckinDay: activeDay,
            days,
            snippet: txt.slice(0, 350),
          };
        })()
        """,
        socket=BING_PKG,
    ) or {"cdp_mode": True}


def open_bing_rewards_and_capture(mc: MCPClient, out_dir: Path, prefix: str) -> dict:
    r_tid = ensure_bing_rewards_webview(mc)
    if r_tid:
        return read_bing_rewards_dom(mc, r_tid, refresh=True)

    # Fallback: screenshot mode when Bing WebView Debug is not enabled
    ensure_bing_app(mc)
    tap_bing_rewards_entry(mc)
    time.sleep(2.5)
    mc.swipe_ref(260, 460, 260, 1150, duration_ms=260)
    time.sleep(2.8)

    p1 = out_dir / f"{prefix}_1.jpg"
    p2 = out_dir / f"{prefix}_2.jpg"
    mc.screenshot(p1)
    mc.swipe_ref(260, 1200, 260, 500, duration_ms=300)
    time.sleep(1.0)
    mc.screenshot(p2)
    return {"cdp_mode": False, "top_screenshot": str(p1), "lower_screenshot": str(p2)}


def cmd_bing_check(mc: MCPClient, args):
    st = require_guard_active(mc)
    res = open_bing_rewards_and_capture(mc, Path(args.out_dir), "bing_check")
    res["display_id"] = mc.display_id
    res["vd_preset"] = mc.vd_preset
    res["battery_percent"] = get_battery_level(args.adb, status=st)
    print(json.dumps(res, ensure_ascii=False, indent=2))


def detect_checkin_day_x(img_path: Path) -> int:
    """Fallback pixel scan: 7 day-coin slots at y=916 in 720x1600 Rewards panel."""
    slots = [88, 178, 270, 360, 450, 540, 630]
    try:
        from PIL import Image
        import numpy as np

        arr = np.asarray(Image.open(img_path).convert("RGB"), dtype=np.float32)
        for sx in slots:
            patch = arr[896:936, sx - 20 : sx + 20]
            r, g, b = patch[:, :, 0], patch[:, :, 1], patch[:, :, 2]
            pale_gold = np.mean((r > 235) & (g > 205) & (g < 245) & (b > 130) & (b < 200))
            if pale_gold > 0.25:
                return sx
    except Exception:
        pass
    return 0


def parse_points_int(val) -> int | None:
    if val is None:
        return None
    s = re.sub(r"[^\d]", "", str(val))
    return int(s) if s else None


def cdp_click_rect_on_socket(mc: MCPClient, tid: str, rect: dict, socket: str = None):
    x = rect["x"] + rect["w"] / 2.0
    y = rect["y"] + rect["h"] / 2.0
    mc.cdp(tid, "Input.dispatchMouseEvent", {"type": "mouseMoved", "x": x, "y": y}, socket=socket)
    mc.cdp(tid, "Input.dispatchMouseEvent", {"type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1}, socket=socket)
    mc.cdp(tid, "Input.dispatchMouseEvent", {"type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1}, socket=socket)


def run_bing_checkin(mc: MCPClient, args) -> dict:
    st = require_guard_active(mc)
    out_dir = Path(args.out_dir)

    # 0-screenshot CDP path if Bing Rewards WebView is active
    r_tid = ensure_bing_rewards_webview(mc)
    if r_tid:
        dom_before = read_bing_rewards_dom(mc, r_tid, refresh=True)
        day_arg = int(getattr(args, "day", 0) or 0)
        pts_before = parse_points_int(dom_before.get("points"))

        # Check scoped "签入 / Check in" section first: never touch "搜索 1 次" or "每日活动" streak rows!
        if day_arg == 0 and dom_before.get("checkinDone"):
            return {
                "cdp_mode": True,
                "display_id": mc.display_id,
                "vd_preset": mc.vd_preset,
                "status": "already_checked",
                "clicked": "already_checked",
                "method_used": "none",
                "verified_checked": True,
                "points_delta": 0,
                "before_points": dom_before.get("points"),
                "after": dom_before,
                "battery_percent": get_battery_level(args.adb, status=st),
            }

        # Step 1: Expand "签入 / Check in" accordion if collapsed (cards have 0x0 rect), and locate target card strictly inside it
        def inspect_and_prepare(do_dom_click: bool = False) -> dict:
            return mc.eval_js(
                r_tid,
                f"""
                (() => {{
                  const dayArg = {day_arg};
                  const doClick = {str(do_dom_click).lower()};
                  const templates = Array.from(document.querySelectorAll(".check-in-template"));
                  const sec = templates.find(s => /^(签入|Check in)$/i.test((s.querySelector(".task-cards-header .title, .title")?.innerText || "").trim())) || templates[0];
                  if (!sec) return {{found: false, reason: "checkin_section_not_found"}};

                  const cards = Array.from(sec.querySelectorAll(".check-in-card")).slice(0, 7);
                  if (!cards.length) return {{found: false, reason: "no_cards_in_checkin_section"}};

                  // Expand accordion if cards are currently collapsed (rect 0x0)
                  const firstRect = cards[0].getBoundingClientRect();
                  let expandedNow = false;
                  if (firstRect.width <= 0 || firstRect.height <= 0) {{
                    const hdr = sec.querySelector(".task-cards-header") || sec.querySelector(".title");
                    if (hdr) {{
                      hdr.scrollIntoView({{block: "center"}});
                      hdr.click();
                      expandedNow = true;
                    }}
                  }}

                  let target = null;
                  let targetDay = 0;
                  if (dayArg >= 1 && dayArg <= 7 && cards[dayArg - 1]) {{
                    target = cards[dayArg - 1];
                    targetDay = dayArg;
                  }} else {{
                    const activeIdx = cards.findIndex(c => !!c.querySelector(".streak-card-wrapper.active"));
                    if (activeIdx >= 0) {{
                      target = cards[activeIdx];
                      targetDay = activeIdx + 1;
                    }} else if (cards.some(c => !!c.querySelector(".streak-card-wrapper.checked, .checked-in-tick"))) {{
                      return {{found: false, alreadyChecked: true, expandedNow}};
                    }}
                  }}
                  if (!target) return {{found: false, reason: "no_active_checkin_card", expandedNow}};

                  target.scrollIntoView({{block: "center"}});
                  const clickEl = target.querySelector(".circle-container, .streak-card, .streak-card-wrapper.active") || target;
                  const r = clickEl.getBoundingClientRect();
                  const text = (target.innerText || "").replace(/\\s+/g, " ").trim();
                  if (doClick) {{
                    clickEl.click();
                    const w = target.querySelector(".streak-card-wrapper");
                    if (w && w !== clickEl) w.click();
                    if (target !== clickEl) target.click();
                  }}
                  return {{
                    found: true,
                    expandedNow,
                    targetDay,
                    text,
                    rect: {{x: r.left, y: r.top, w: r.width, h: r.height}},
                    vw: window.innerWidth,
                    vh: window.innerHeight,
                  }};
                }})()
                """,
                socket=BING_PKG,
            ) or {}

        prep = inspect_and_prepare(do_dom_click=False)
        if prep.get("expandedNow"):
            time.sleep(0.6)
            prep = inspect_and_prepare(do_dom_click=False)

        if prep.get("alreadyChecked"):
            dom_after = read_bing_rewards_dom(mc, r_tid, refresh=False)
            return {
                "cdp_mode": True,
                "display_id": mc.display_id,
                "vd_preset": mc.vd_preset,
                "status": "already_checked",
                "clicked": "already_checked",
                "method_used": "none",
                "verified_checked": True,
                "points_delta": 0,
                "before_points": dom_before.get("points"),
                "after": dom_after,
                "battery_percent": get_battery_level(args.adb, status=st),
            }

        def check_verified(after_dom: dict, t_day: int) -> tuple[bool, int]:
            pts_after = parse_points_int(after_dom.get("points"))
            delta = (pts_after - pts_before) if (pts_before is not None and pts_after is not None) else 0
            days_list = after_dom.get("days") or []
            day_checked = (1 <= t_day <= len(days_list)) and bool(days_list[t_day - 1].get("checked"))
            return (delta > 0 or day_checked or bool(after_dom.get("checkinDone"))), delta

        clicked_text = prep.get("text")
        target_day = int(prep.get("targetDay") or 0)
        method_used = "none"
        verified = False
        delta = 0
        dom_after = dom_before

        if prep.get("found"):
            # Attempt 1: Scoped DOM .click() on expanded 签入 card
            inspect_and_prepare(do_dom_click=True)
            method_used = "dom_click"
            time.sleep(2.5)
            dom_after = read_bing_rewards_dom(mc, r_tid, refresh=False)
            verified, delta = check_verified(dom_after, target_day)

            # Attempt 2: Real CDP Input.dispatchMouseEvent at the visible card rect center
            if not verified:
                prep2 = inspect_and_prepare(do_dom_click=False)
                rect2 = prep2.get("rect") or {}
                if prep2.get("found") and rect2.get("w", 0) > 0 and rect2.get("h", 0) > 0:
                    cdp_click_rect_on_socket(mc, r_tid, rect2, socket=BING_PKG)
                    method_used = "cdp_mouse"
                    time.sleep(2.5)
                    dom_after = read_bing_rewards_dom(mc, r_tid, refresh=False)
                    verified, delta = check_verified(dom_after, target_day)

            # Attempt 3: Native Android touch on VirtualDisplay mapped from CSS viewport coords + refresh re-verify
            if not verified:
                prep3 = inspect_and_prepare(do_dom_click=False)
                rect3 = prep3.get("rect") or {}
                vw = float(prep3.get("vw") or 384)
                vh = float(prep3.get("vh") or 797)
                if prep3.get("found") and rect3.get("w", 0) > 0 and rect3.get("h", 0) > 0 and vw > 0 and vh > 0:
                    cx = rect3["x"] + rect3["w"] / 2.0
                    cy = rect3["y"] + rect3["h"] / 2.0
                    # Bing WebView sits below status+app top bar (~135px in 720x1600 ref canvas)
                    rx = int(round(cx * 720.0 / vw))
                    ry = int(round(135.0 + cy * (1600.0 - 135.0) / vh))
                    mc.tap_ref(rx, ry)
                    method_used = f"native_tap({rx},{ry})"
                    time.sleep(2.5)
                    dom_after = read_bing_rewards_dom(mc, r_tid, refresh=True)
                    verified, delta = check_verified(dom_after, target_day)

        return {
            "cdp_mode": True,
            "display_id": mc.display_id,
            "vd_preset": mc.vd_preset,
            "status": "checked_in" if verified else ("not_found" if not prep.get("found") else "click_not_registered"),
            "clicked": clicked_text,
            "target_day": target_day,
            "method_used": method_used,
            "verified_checked": verified,
            "points_delta": delta,
            "before_points": dom_before.get("points"),
            "after": dom_after,
            "battery_percent": get_battery_level(args.adb, status=st),
        }

    # Fallback: screenshot mode
    ensure_bing_app(mc)
    tap_bing_rewards_entry(mc)
    time.sleep(2.5)
    mc.swipe_ref(260, 460, 260, 1150, duration_ms=260)
    time.sleep(2.6)

    pre = out_dir / "bing_checkin_pre.jpg"
    mc.screenshot(pre)
    day_x = 0
    if getattr(args, "day", 0) and 1 <= args.day <= 7:
        day_x = [88, 178, 270, 360, 450, 540, 630][args.day - 1]
    else:
        day_x = detect_checkin_day_x(pre)
        if not day_x:
            mc.tap_ref(260, 805)
            time.sleep(1.0)
            mc.screenshot(pre)
            day_x = detect_checkin_day_x(pre) or 260

    mc.tap_ref(day_x, 916)
    time.sleep(2.2)
    p = out_dir / "bing_checkin_after.jpg"
    mc.screenshot(p)
    return {
        "cdp_mode": False,
        "display_id": mc.display_id,
        "vd_preset": mc.vd_preset,
        "screenshot": str(p),
        "tapped_x": day_x,
        "battery_percent": get_battery_level(args.adb, status=st),
    }


def cmd_bing_checkin(mc: MCPClient, args):
    res = run_bing_checkin(mc, args)
    print(json.dumps(res, ensure_ascii=False, indent=2))


def scroll_article_to_bottom(mc: MCPClient, flings: int = 3):
    """Fast-fling to the very bottom of a Bing news article with human-like gesture jitter."""
    for _ in range(flings):
        jitter_swipe(mc, 260, 1340, 260, 200, duration_ms=125)
        time.sleep(random.uniform(0.22, 0.42))
    time.sleep(random.uniform(0.45, 0.90))


def find_text_article_tap_ys(img_path: Path) -> list:
    """Detect visible pure-text news article tap Y-coords in a 720x1600 Bing feed screenshot,
    excluding video cards (white play triangle inside dark translucent circle) and partially scrolled-off top cards.
    """
    try:
        from PIL import Image
        import numpy as np
    except ImportError:
        return [810]

    arr = np.asarray(Image.open(img_path).convert("RGB"), dtype=np.float32)
    h, w, _ = arr.shape
    if h < 1450 or w < 700:
        return [810]
    gray = arr.mean(axis=2)

    # 1. Detect all video ▶ play-icon centers near x=360
    play_ys = []
    for y in range(240, min(1430, h - 56), 10):
        core = arr[y - 10 : y + 11, 348:368]
        white_ratio = float(np.mean((core.min(axis=2) > 220) & ((core.max(axis=2) - core.min(axis=2)) < 25)))
        if white_ratio < 0.72:
            continue
        yy, xx = np.ogrid[y - 55 : y + 56, 360 - 55 : 360 + 56]
        dist2 = (yy - y) ** 2 + (xx - 360) ** 2
        ring_mask = (dist2 >= 36**2) & (dist2 <= 52**2)
        ring = gray[y - 55 : y + 56, 360 - 55 : 360 + 56][ring_mask]
        ring_dark = float(np.mean(ring < 135))
        left_dark = float(np.mean(gray[y - 12 : y + 13, 322:338] < 135))
        if ring_dark > 0.65 and left_dark > 0.75:
            if not play_ys or y - play_ys[-1] > 60:
                play_ys.append(y)

    # 2. Detect contiguous thumbnail blocks across x=60..660, y=240..1420
    row_slice = arr[240:1420, 60:660]
    row_gray = row_slice.mean(axis=2)
    # Thumbnail rows have wide photo/artwork variation across columns (higher horizontal std or darker than #F5F6F8 feed bg)
    is_thumb_row = (row_gray.mean(axis=1) < 236) & (row_gray.std(axis=1) > 16)
    blocks = []
    in_blk = False
    start = 0
    gap = 0
    for idx, flag in enumerate(is_thumb_row):
        y = 240 + idx
        if flag:
            if not in_blk:
                in_blk = True
                start = y
            gap = 0
        elif in_blk:
            gap += 1
            if gap > 14:
                end = y - gap
                if 180 <= (end - start) <= 520:
                    blocks.append((start, end))
                in_blk = False
    if in_blk:
        end = 1420
        if 180 <= (end - start) <= 520:
            blocks.append((start, end))

    # 3. Keep only full-thumbnail non-video cards (block_y1 >= 255 ensures ▶ wasn't clipped above top edge)
    tap_ys = []
    for by1, by2 in blocks:
        if by1 < 255:
            continue
        if any((by1 - 25) <= py <= (by2 + 25) for py in play_ys):
            continue
        # Tap headline right below thumbnail if visible, else center of thumbnail (x=260 avoids floating SSH)
        tap_y = (by2 + 75) if (by2 + 115 <= 1400) else ((by1 + by2) // 2)
        if 320 <= tap_y <= 1360:
            tap_ys.append(int(tap_y))
    return tap_ys


def read_bing_via_cdp(mc: MCPClient, feed_tid: str, count: int, flings: int) -> dict:
    """0-screenshot Shadow-DOM text-only Bing Read-to-Earn: walks MSN homepagefeed WebView,
    selects only pure-text a.heading[href*='/ar-'] links (never /vi- videos or ad-slugs),
    clicks each distinct article, flings to bottom, and returns cleanly.
    """
    seen_hrefs = set()
    read_titles = []
    external_skips = 0
    max_scrolls = max(12, count * 2)

    for _ in range(max_scrolls):
        if len(read_titles) >= count:
            break
        items = mc.eval_js(
            feed_tid,
            """
            (() => {
              const out = [];
              function walk(root, depth) {
                if (!root || depth > 8) return;
                for (const el of (root.querySelectorAll ? root.querySelectorAll("*") : [])) {
                  if (el.tagName === "A") {
                    const href = el.getAttribute("href") || "";
                    const cls = (el.className || "");
                    const txt = (el.innerText || "").replace(/\\s+/g, " ").trim();
                    if (cls.includes("heading") && href.includes("msn.com/") && href.includes("/ar-") && !href.includes("/vi-") && txt.length > 8) {
                      const key = href.split("?")[0];
                      if (!out.some(x => x.key === key)) out.push({key, title: txt.slice(0, 70)});
                    }
                  }
                  if (el.shadowRoot) walk(el.shadowRoot, depth + 1);
                }
              }
              walk(document, 0);
              return out;
            })()
            """,
            socket=BING_PKG,
        ) or []

        batch = [it for it in items if it["key"] not in seen_hrefs]
        if not batch:
            jitter_swipe(mc, 260, 1350, 260, 260, duration_ms=220)
            time.sleep(random.uniform(0.75, 1.15))
            continue

        for it in batch:
            if len(read_titles) >= count:
                break
            seen_hrefs.add(it["key"])
            clicked = mc.eval_js(
                feed_tid,
                f"""
                (() => {{
                  const want = {json.dumps(it["key"])};
                  let found = null;
                  function walk(root, depth) {{
                    if (!root || depth > 8 || found) return;
                    for (const el of (root.querySelectorAll ? root.querySelectorAll("*") : [])) {{
                      if (el.tagName === "A") {{
                        const href = el.getAttribute("href") || "";
                        if (href.split("?")[0] === want) {{ found = el; return; }}
                      }}
                      if (el.shadowRoot) walk(el.shadowRoot, depth + 1);
                    }}
                  }}
                  walk(document, 0);
                  if (!found) return false;
                  found.scrollIntoView({{block: "center"}});
                  found.click();
                  return true;
                }})()
                """,
                socket=BING_PKG,
            )
            if not clicked:
                continue
            time.sleep(random.uniform(1.5, 2.2))

            fg = mc.foreground_app()
            pkg = fg.get("package") or ""
            if pkg not in (BING_PKG, "com.server.auditor.ssh.client", ""):
                external_skips += 1
                mc.call("phone_keyevent", {"keycode": "BACK"})
                time.sleep(0.6)
                ensure_bing_app(mc)
                continue

            scroll_article_to_bottom(mc, flings=flings)
            read_titles.append(it["title"])
            mc.call("phone_keyevent", {"keycode": "BACK"})
            time.sleep(random.uniform(0.6, 1.1))

    return {"read_ok": len(read_titles), "read_titles": read_titles, "external_skips": external_skips}


def run_bing_read(mc: MCPClient, args, count: int = None, skip: int = None, flings: int = None) -> dict:
    st = require_guard_active(mc)
    out_dir = Path(args.out_dir)
    read_count = int(count if count is not None else getattr(args, "count", 10))
    read_skip = int(skip if skip is not None else getattr(args, "skip", 0))
    read_flings = int(flings if flings is not None else getattr(args, "flings", 3))

    ensure_bing_app(mc)
    # Jump cleanly to Bing Home top and swipe once into news feed
    if mc.display_id > 0:
        try:
            mc.call("phone_open_deeplink", {"uri": "sapphire://home", "package": BING_PKG})
            time.sleep(1.5)
        except Exception:
            pass
    mc.tap_ref(86, 1545)
    time.sleep(0.7)
    mc.tap_ref(86, 1545)
    time.sleep(0.9)
    mc.swipe_ref(260, 1350, 260, 320, duration_ms=220)
    time.sleep(0.8)

    for _ in range(read_skip):
        mc.swipe_ref(260, 1350, 260, 280, duration_ms=190)
        time.sleep(0.4)

    tgts = find_bing_webview_targets(mc)
    if tgts["feed"]:
        res = read_bing_via_cdp(mc, tgts["feed"], count=read_count, flings=read_flings)
        after = open_bing_rewards_and_capture(mc, out_dir, "bing_read_after")
        return {
            "cdp_mode": True,
            "display_id": mc.display_id,
            "vd_preset": mc.vd_preset,
            "attempted": read_count,
            "read_ok": res["read_ok"],
            "external_skips": res["external_skips"],
            "read_titles": res["read_titles"][:12],
            "battery_percent": get_battery_level(args.adb, status=st),
            "after": after,
        }

    # Fallback: PIL+numpy local pixel filter (when Bing WebView Debug is not enabled)
    read_ok = 0
    video_or_empty_scrolls = 0
    external_skips = 0
    max_scrolls = max(18, read_count * 3)
    feed_shot = out_dir / "bing_read_scan.jpg"

    for _ in range(max_scrolls):
        if read_ok >= read_count:
            break
        mc.screenshot(feed_shot)
        candidates = find_text_article_tap_ys(feed_shot)
        if not candidates:
            video_or_empty_scrolls += 1
        for tap_y in candidates:
            if read_ok >= read_count:
                break
            mc.tap_ref(260, tap_y)
            time.sleep(2.1)

            fg = mc.foreground_app()
            pkg = fg.get("package") or ""
            if pkg not in ("com.microsoft.bing", "com.server.auditor.ssh.client", ""):
                external_skips += 1
                mc.call("phone_keyevent", {"keycode": "BACK"})
                time.sleep(0.7)
                ensure_bing_app(mc)
                continue

            scroll_article_to_bottom(mc, flings=read_flings)
            read_ok += 1
            mc.call("phone_keyevent", {"keycode": "BACK"})
            time.sleep(0.9)

        if read_ok < read_count:
            mc.swipe_ref(260, 1340, 260, 220, duration_ms=230)
            time.sleep(0.8)

    after = open_bing_rewards_and_capture(mc, out_dir, "bing_read_after")
    return {
        "cdp_mode": False,
        "display_id": mc.display_id,
        "vd_preset": mc.vd_preset,
        "attempted": read_count,
        "read_ok": read_ok,
        "video_or_empty_scrolls": video_or_empty_scrolls,
        "external_skips": external_skips,
        "battery_percent": get_battery_level(args.adb, status=st),
        **after,
    }


def cmd_bing_read(mc: MCPClient, args):
    res = run_bing_read(mc, args)
    print(json.dumps(res, ensure_ascii=False, indent=2))


def parse_read_to_earn_progress(raw_val) -> tuple[int | None, int]:
    s = str(raw_val or "").strip()
    m = re.match(r"^(\d+)(?:/(\d+))?$", s)
    if not m:
        return None, 30
    cur = int(m.group(1))
    cap = int(m.group(2) or 30)
    return cur, cap


def cmd_daily(mc: MCPClient, args):
    """Run full daily Microsoft Rewards suite inside ONE VirtualDisplay session:
    1) Edge CDP (Daily Set + Daily Cards + Explore + Quests + Bonus)
    2) Bing App check-in (0-screenshot CDP, skipped if already checked)
    3) Bing App Read-to-Earn (only reads exact remaining articles needed to reach 30/30)
    """
    t0 = time.monotonic()
    out = {
        "mode": "virtual_display" if mc.display_id > 0 else "physical_display",
        "display_id": mc.display_id,
        "vd_preset": mc.vd_preset,
        "edge": None,
        "bing_checkin": None,
        "bing_read": None,
        "stopped_reason": "",
    }

    if not getattr(args, "skip_edge", False):
        edge_res = run_edge_all(mc, args)
        out["edge"] = edge_res
        if edge_res.get("stopped_reason"):
            out["stopped_reason"] = edge_res["stopped_reason"]
            out["elapsed_sec"] = round(time.monotonic() - t0, 1)
            print(json.dumps(out, ensure_ascii=False, indent=2))
            return

    if not getattr(args, "skip_bing", False):
        ci_res = run_bing_checkin(mc, args)
        out["bing_checkin"] = ci_res
        rd_raw = ((ci_res.get("after") or {}).get("readToEarn")) if isinstance(ci_res.get("after"), dict) else None
        cur_pts, cap_pts = parse_read_to_earn_progress(rd_raw)
        if cur_pts is not None and cur_pts >= cap_pts:
            out["bing_read"] = {"skipped": True, "reason": f"already_{cur_pts}/{cap_pts}", "readToEarn": rd_raw}
        else:
            max_read = int(getattr(args, "max_read", 10))
            if cur_pts is not None:
                need = max(1, min(max_read, (cap_pts - cur_pts + 2) // 3))
            else:
                need = max_read
            out["bing_read"] = run_bing_read(mc, args, count=need, skip=0, flings=int(getattr(args, "flings", 3)))

    out["elapsed_sec"] = round(time.monotonic() - t0, 1)
    print(json.dumps(out, ensure_ascii=False, indent=2))


def cmd_bing_feed_shot(mc: MCPClient, args):
    require_guard_active(mc)
    out_dir = Path(args.out_dir)
    ensure_bing_app(mc)
    mc.tap_ref(86, 1515)
    time.sleep(1.0)
    for _ in range(args.swipes):
        mc.swipe_ref(260, 1350, 260, 300, duration_ms=220)
        time.sleep(0.5)
    p = out_dir / "bing_feed.jpg"
    mc.screenshot(p)
    print(json.dumps({"display_id": mc.display_id, "screenshot": str(p)}, ensure_ascii=False, indent=2))


def cmd_bing_tap_article(mc: MCPClient, args):
    require_guard_active(mc)
    ensure_bing_app(mc)
    mc.call("phone_tap", {"x": args.x, "y": args.y, "coord_space": "image"})
    time.sleep(1.8)
    scroll_article_to_bottom(mc, flings=args.flings)
    mc.call("phone_keyevent", {"keycode": "BACK"})
    time.sleep(0.8)
    print(json.dumps({"ok": True, "tapped": [args.x, args.y], "flings": args.flings}))


def cmd_edge_quiz_inspect(mc: MCPClient, args):
    require_guard_active(mc)
    tid = ensure_edge_target(mc)
    if args.url:
        mc.cdp(tid, "Page.navigate", {"url": args.url})
        time.sleep(3.5)
    info = mc.eval_js(
        tid,
        """
        (() => {
          const opts = Array.from(document.querySelectorAll("acf-button-standard.btom_opt, .btom_opts > *, [id^=rqAnswerOption], .btOptionCard"));
          return {
            url: location.href,
            title: document.title,
            snippet: (document.body ? document.body.innerText : "").slice(0, 800),
            options: opts.map(e => {
              const r = e.getBoundingClientRect();
              return {text: (e.innerText || "").trim(), x: r.left, y: r.top, w: r.width, h: r.height};
            })
          };
        })()
        """,
    )
    print(json.dumps(info, ensure_ascii=False, indent=2))


def cmd_edge_quiz_click(mc: MCPClient, args):
    require_guard_active(mc)
    tid = ensure_edge_target(mc)
    pick = mc.eval_js(
        tid,
        f"""
        (() => {{
          const target = {json.dumps(args.text)}.toLowerCase();
          const opts = Array.from(document.querySelectorAll("acf-button-standard.btom_opt, .btom_opts > *, [id^=rqAnswerOption], .btOptionCard, acf-button-standard, button"));
          const el = opts.find(e => (e.innerText || "").toLowerCase().includes(target) && e.getBoundingClientRect().width > 0);
          if (!el) return null;
          el.scrollIntoView({{block: "center"}});
          const r = el.getBoundingClientRect();
          return {{text: (el.innerText || "").trim(), x: r.left, y: r.top, w: r.width, h: r.height}};
        }})()
        """,
    )
    if not pick:
        raise RuntimeError(f"Option containing {args.text!r} not found")
    cdp_click_rect(mc, tid, pick)
    time.sleep(1.8)
    print(json.dumps({"clicked": pick["text"], "ok": True}, ensure_ascii=False))


def main():
    p = argparse.ArgumentParser(description="Xiaomi 13 Microsoft Rewards daily automation runner (VirtualDisplay default)")
    p.add_argument("--host", default=DEFAULT_HOST)
    p.add_argument("--adb", default=DEFAULT_ADB)
    p.add_argument("--out-dir", default=DEFAULT_OUT)
    p.add_argument("--virtual-display", action="store_true", default=True, help="Run silently in a hidden offscreen VirtualDisplay (default: on)")
    p.add_argument("--physical-display", "--no-virtual-display", dest="physical_display", action="store_true", help="Run on physical main screen (Display #0) instead of hidden VirtualDisplay")
    p.add_argument("--vd-preset", choices=["balanced", "eco", "hd"], default="balanced", help="VirtualDisplay resolution preset: balanced (720x1600@300, default), eco (540x1200@220), hd (1080x2400@440)")
    p.add_argument("--display-id", type=int, default=0, help="Reuse an existing display_id (0=auto-create VirtualDisplay unless --physical-display)")
    sub = p.add_subparsers(dest="cmd", required=True)

    sub.add_parser("status", help="Check daemon, guard, battery, and Rewards summary (read-only, no VirtualDisplay)")

    p_daily = sub.add_parser("daily", help="One-shot full daily Rewards run inside ONE hidden VirtualDisplay (Edge + Bing check-in + smart Read-to-Earn)")
    p_daily.add_argument("--search-interval", type=float, default=6.0)
    p_daily.add_argument("--with-search", action="store_true", help="Also run Bing search loop on mobile (off by default; NAS handles paced searches)")
    p_daily.add_argument("--skip-edge", action="store_true", help="Skip Edge CDP tasks")
    p_daily.add_argument("--skip-bing", action="store_true", help="Skip Bing App check-in and Read-to-Earn")
    p_daily.add_argument("--day", type=int, default=0, help="Optional Day 1-7 check-in slot override")
    p_daily.add_argument("--max-read", type=int, default=10, help="Max text articles to read if Read-to-Earn < 30/30")
    p_daily.add_argument("--flings", type=int, default=3, help="Fast downward flings per article to reach bottom")

    p_edge = sub.add_parser("edge-all", help="Run mobile Edge CDP Rewards tasks (daily + explore + quests + bonus; skips Bing search by default)")
    p_edge.add_argument("--search-interval", type=float, default=6.0)
    p_edge.add_argument("--with-search", action="store_true", help="Also run Bing search loop on mobile (off by default; NAS handles paced searches)")

    p_extras = sub.add_parser("edge-extras", help="Claim or audit extra non-search points: Keep earning cards (+10/+5), point-bearing Monthly Punch Cards (+50), and Dashboard Ready to claim bonus")
    p_extras.add_argument("--audit-only", action="store_true", help="Read-only inventory of remaining non-search points (zero clicks, consumes no points)")

    sub.add_parser("bing-check", help="Check Bing App Rewards panel (0-screenshot CDP when live, else screenshots)")
    p_ci = sub.add_parser("bing-checkin", help="Tap Bing App daily check-in (0-screenshot CDP when live)")
    p_ci.add_argument("--day", type=int, default=0, help="Optional Day 1-7 slot override (0=auto detect)")

    p_read = sub.add_parser("bing-read", help="Read text-only news articles in Bing App (0-screenshot WebView CDP when live, else PIL filter)")
    p_read.add_argument("--count", type=int, default=10)
    p_read.add_argument("--skip", type=int, default=0)
    p_read.add_argument("--flings", type=int, default=3, help="Fast downward flings per article to reach bottom")

    p_feed = sub.add_parser("bing-feed-shot", help="Scroll Bing news feed and capture screenshot")
    p_feed.add_argument("--swipes", type=int, default=3)

    p_tap = sub.add_parser("bing-tap-article", help="Tap specific article (image coords), fling to bottom, return")
    p_tap.add_argument("--x", type=int, required=True)
    p_tap.add_argument("--y", type=int, required=True)
    p_tap.add_argument("--flings", type=int, default=3)

    p_qi = sub.add_parser("edge-quiz-inspect", help="Inspect current/target quiz question and options in Edge")
    p_qi.add_argument("--url", default="")

    p_qc = sub.add_parser("edge-quiz-click", help="Click a specific quiz option by text via real CDP mouse event")
    p_qc.add_argument("--text", required=True)

    args = p.parse_args()
    token = resolve_token(args.adb)
    mc = MCPClient(args.host, token, display_id=args.display_id)

    dispatch = {
        "status": cmd_status,
        "daily": cmd_daily,
        "edge-all": cmd_edge_all,
        "edge-extras": cmd_edge_extras,
        "bing-check": cmd_bing_check,
        "bing-checkin": cmd_bing_checkin,
        "bing-read": cmd_bing_read,
        "bing-feed-shot": cmd_bing_feed_shot,
        "bing-tap-article": cmd_bing_tap_article,
        "edge-quiz-inspect": cmd_edge_quiz_inspect,
        "edge-quiz-click": cmd_edge_quiz_click,
    }
    use_vd = (not args.physical_display) and args.display_id == 0 and args.cmd != "status"
    with mc.virtual_display(enabled=use_vd, preset=args.vd_preset):
        dispatch[args.cmd](mc, args)


if __name__ == "__main__":
    main()
