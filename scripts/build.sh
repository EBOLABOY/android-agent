#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GO_BIN="${GO_BIN:-$(command -v go 2>/dev/null || echo /root/router-dashboard/go/bin/go)}"
SMALI_JAR="${SMALI_JAR:-/usr/share/java/smali.jar}"
VERSION="$(sed -n 's/^version=//p' "$ROOT_DIR/ksu-module/module.prop" | head -n 1)"
VERSION="${VERSION:-v1.1.0}"

echo "==> [1/5] Assembling cliphelper.jar (AgentClip + AgentKernel)"
mkdir -p "$ROOT_DIR/build/clip" "$ROOT_DIR/internal/backend" "$ROOT_DIR/ksu-module/bin" "$ROOT_DIR/dist"
java -jar "$SMALI_JAR" assemble -a 34 -o "$ROOT_DIR/build/clip/classes.dex" "$ROOT_DIR/cliphelper"
(cd "$ROOT_DIR/build/clip" && jar cf "$ROOT_DIR/internal/backend/cliphelper.jar" classes.dex)

echo "==> [2/5] Running Go unit & integration tests on host"
(cd "$ROOT_DIR" && "$GO_BIN" test -v -race ./...)

echo "==> [3/5] Cross-compiling static linux/arm64 binaries (agentd + ksu-sshd)"
(
  cd "$ROOT_DIR"
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 "$GO_BIN" build \
    -trimpath \
    -ldflags="-s -w" \
    -o "$ROOT_DIR/ksu-module/bin/agentd" \
    ./cmd/agentd

  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 "$GO_BIN" build \
    -trimpath \
    -ldflags="-s -w" \
    -o "$ROOT_DIR/ksu-module/bin/ksu-sshd" \
    ./cmd/ksu-sshd
)

chmod 755 "$ROOT_DIR/ksu-module/bin/agentd" \
          "$ROOT_DIR/ksu-module/bin/ksu-sshd" \
          "$ROOT_DIR/ksu-module/service.sh" \
          "$ROOT_DIR/ksu-module/uninstall.sh" \
          "$ROOT_DIR/ksu-module/action.sh" \
          "$ROOT_DIR/ksu-module/customize.sh"

echo "==> [4/5] Verifying ARM64 static ELFs"
for bin in "$ROOT_DIR/ksu-module/bin/agentd" "$ROOT_DIR/ksu-module/bin/ksu-sshd"; do
  file "$bin"
  ls -lh "$bin"
  if command -v readelf >/dev/null 2>&1; then
    readelf -h "$bin" | grep -E 'Class:|Machine:|Type:' || true
    readelf -l "$bin" | grep -q 'INTERP' && echo "WARNING: $bin is dynamically linked!" || echo "Static ELF confirmed: $(basename "$bin")"
  fi
done

echo "==> [5/5] Packaging flashable KernelSU module zip"
ZIP_OUT="$ROOT_DIR/dist/android-scaffold-${VERSION}.zip"
python3 - "$ROOT_DIR/ksu-module" "$ZIP_OUT" << 'PYEOF'
import os, sys, zipfile
src, out = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(out, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as zf:
    for root, dirs, files in os.walk(src):
        dirs.sort()
        for fn in sorted(files):
            full = os.path.join(root, fn)
            rel = os.path.relpath(full, src)
            st = os.stat(full)
            zi = zipfile.ZipInfo(rel)
            zi.compress_type = zipfile.ZIP_DEFLATED
            zi.external_attr = (st.st_mode & 0xFFFF) << 16
            with open(full, "rb") as f:
                zf.writestr(zi, f.read())
print(f"Packaged: {out} ({os.path.getsize(out) / 1024 / 1024:.2f} MB)")
PYEOF
