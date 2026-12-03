#!/usr/bin/env python3
"""
tweakctl - Host CLI for managing declarative LSPosed tweaks, method traces, and APK decompilation.

Subcommands:
  pull-apk <pkg> [--out DIR] [--decompile]  Pull base APK via SSH and optionally decompile with jadx
  set <pkg> <rule.json | ->                 Push .ag_tweak.json into target app's SELinux-native files/ dir
  get <pkg>                                 Print current .ag_tweak.json for target app
  clear <pkg>                               Remove .ag_tweak.json and .ag_trace.log for target app
  trace <pkg> [--tail N] [--clear]          Read (or clear) .ag_trace.log from target app
  restart <pkg>                             Force-stop and relaunch target app to apply new rules
"""

import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path

PKG_RE = re.compile(r"^[a-zA-Z0-9._]+$")
DENIED_PACKAGES = {
    "com.android.bankabc",
    "com.tencent.tmgp.sgame",
    "com.eg.android.AlipayGphone",
    "com.unionpay",
    "com.chinamworld.main",
    "com.icbc",
    "com.cmbchina.ccd.pluto.cmbActivity",
}


def pick_ssh_host() -> str:
    env_host = os.environ.get("PHONE_SSH_HOST", "").strip()
    if env_host:
        return env_host
    for host in ("phone", "phone-ts"):
        rc = subprocess.run(
            ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=2", host, "true"],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        ).returncode
        if rc == 0:
            return host
    raise RuntimeError("Neither 'phone' nor 'phone-ts' SSH host is reachable")


def validate_pkg(pkg: str, allow_denied: bool = False) -> str:
    pkg = pkg.strip()
    if not PKG_RE.match(pkg):
        raise SystemExit(f"Invalid package name: {pkg!r}")
    if not allow_denied and pkg in DENIED_PACKAGES:
        raise SystemExit(f"Refusing to modify protected banking/anti-cheat package: {pkg}")
    return pkg


def ssh_run(host: str, cmd: str, input_bytes: bytes | None = None) -> bytes:
    res = subprocess.run(
        ["ssh", "-o", "BatchMode=yes", host, cmd],
        input=input_bytes,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    if res.returncode != 0:
        err = res.stderr.decode("utf-8", errors="replace").strip()
        raise SystemExit(f"SSH command failed ({res.returncode}): {err}")
    return res.stdout


def cmd_pull_apk(args: argparse.Namespace) -> None:
    pkg = validate_pkg(args.package, allow_denied=True)
    host = pick_ssh_host()
    out_raw = ssh_run(host, f"pm path {pkg}").decode("utf-8", errors="replace")
    paths = [line.split("package:", 1)[1].strip() for line in out_raw.splitlines() if line.startswith("package:")]
    if not paths:
        raise SystemExit(f"Package not found on device: {pkg}")
    base_apk = next((p for p in paths if p.endswith("base.apk")), paths[0])

    out_dir = Path(args.out or f"/tmp/apk-study/{pkg}")
    out_dir.mkdir(parents=True, exist_ok=True)
    local_apk = out_dir / "base.apk"
    print(f"Pulling {base_apk} -> {local_apk} ...")
    data = ssh_run(host, f"cat '{base_apk}'")
    local_apk.write_bytes(data)
    print(f"Saved {local_apk} ({len(data) / 1024 / 1024:.2f} MB)")

    if args.decompile:
        src_dir = out_dir / "src"
        print(f"Decompiling with jadx -> {src_dir} ...")
        rc = subprocess.run(["jadx", "-d", str(src_dir), "--no-res", str(local_apk)]).returncode
        if rc != 0:
            print(f"[WARN] jadx exited with code {rc} (partial output may still be available in {src_dir})")
        else:
            print(f"Decompiled sources ready at {src_dir}")


def cmd_set(args: argparse.Namespace) -> None:
    pkg = validate_pkg(args.package)
    raw = sys.stdin.read() if args.rule_file == "-" else Path(args.rule_file).read_text(encoding="utf-8")
    parsed = json.loads(raw)
    if not isinstance(parsed, dict):
        raise SystemExit("Rule file must be a JSON object")
    normalized = (json.dumps(parsed, ensure_ascii=False, indent=2) + "\n").encode("utf-8")

    host = pick_ssh_host()
    script = f"""
set -eu
DATA="/data/user/0/{pkg}"
FILES="$DATA/files"
TARGET="$FILES/.ag_tweak.json"
[ -d "$DATA" ] || {{ echo "app data dir missing: $DATA" >&2; exit 1; }}
if [ ! -d "$FILES" ]; then
  mkdir -p "$FILES"
  OWN="$(stat -c '%u:%g' "$DATA")"
  chown "$OWN" "$FILES"
  chmod 700 "$FILES"
  chcon --reference="$DATA" "$FILES" 2>/dev/null || true
fi
OWN="$(stat -c '%u:%g' "$FILES")"
cat > "$TARGET.tmp"
chown "$OWN" "$TARGET.tmp"
chmod 600 "$TARGET.tmp"
chcon --reference="$FILES" "$TARGET.tmp" 2>/dev/null || true
mv -f "$TARGET.tmp" "$TARGET"
ls -laZ "$TARGET"
"""
    out = ssh_run(host, script, input_bytes=normalized).decode("utf-8", errors="replace").strip()
    print(out)


def cmd_get(args: argparse.Namespace) -> None:
    pkg = validate_pkg(args.package, allow_denied=True)
    host = pick_ssh_host()
    out = ssh_run(host, f"cat /data/user/0/{pkg}/files/.ag_tweak.json 2>/dev/null || echo '{{}}'").decode("utf-8", errors="replace")
    print(out.strip())


def cmd_clear(args: argparse.Namespace) -> None:
    pkg = validate_pkg(args.package)
    host = pick_ssh_host()
    ssh_run(host, f"rm -f /data/user/0/{pkg}/files/.ag_tweak.json /data/user/0/{pkg}/files/.ag_trace.log /data/user/0/{pkg}/files/.ag_trace.log.1")
    print(f"Cleared tweaks and trace logs for {pkg}")


def cmd_trace(args: argparse.Namespace) -> None:
    pkg = validate_pkg(args.package, allow_denied=True)
    host = pick_ssh_host()
    if args.clear:
        ssh_run(host, f"rm -f /data/user/0/{pkg}/files/.ag_trace.log /data/user/0/{pkg}/files/.ag_trace.log.1")
        print(f"Cleared trace log for {pkg}")
        return
    tail_n = max(1, min(args.tail, 2000))
    out = ssh_run(host, f"tail -n {tail_n} /data/user/0/{pkg}/files/.ag_trace.log 2>/dev/null || true").decode("utf-8", errors="replace")
    if out.strip():
        print(out.rstrip())
    else:
        print(f"(no trace log yet for {pkg})")


def cmd_restart(args: argparse.Namespace) -> None:
    pkg = validate_pkg(args.package)
    host = pick_ssh_host()
    ssh_run(host, f"am force-stop {pkg} && sleep 0.5 && monkey -p {pkg} -c android.intent.category.LAUNCHER 1 >/dev/null 2>&1 || true")
    print(f"Restarted {pkg}")


def main() -> None:
    p = argparse.ArgumentParser(description="Declarative LSPosed tweak, trace, and APK decompilation helper")
    sub = p.add_subparsers(dest="cmd", required=True)

    sp = sub.add_parser("pull-apk", help="Pull APK from device and optionally decompile with jadx")
    sp.add_argument("package")
    sp.add_argument("--out", help="Output directory (default /tmp/apk-study/<pkg>)")
    sp.add_argument("--decompile", action="store_true", help="Decompile pulled APK with jadx")
    sp.set_defaults(func=cmd_pull_apk)

    sp = sub.add_parser("set", help="Write .ag_tweak.json into target app's sandbox")
    sp.add_argument("package")
    sp.add_argument("rule_file", help="Path to JSON file or '-' for stdin")
    sp.set_defaults(func=cmd_set)

    sp = sub.add_parser("get", help="Read current .ag_tweak.json")
    sp.add_argument("package")
    sp.set_defaults(func=cmd_get)

    sp = sub.add_parser("clear", help="Remove tweaks and trace logs for package")
    sp.add_argument("package")
    sp.set_defaults(func=cmd_clear)

    sp = sub.add_parser("trace", help="Read or clear .ag_trace.log")
    sp.add_argument("package")
    sp.add_argument("--tail", type=int, default=80)
    sp.add_argument("--clear", action="store_true")
    sp.set_defaults(func=cmd_trace)

    sp = sub.add_parser("restart", help="Force-stop and relaunch package")
    sp.add_argument("package")
    sp.set_defaults(func=cmd_restart)

    args = p.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
