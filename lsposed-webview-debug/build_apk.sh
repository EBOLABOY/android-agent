#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT_DIR="$DIR/build"
FRAMEWORK_RES="${FRAMEWORK_RES:-/usr/share/android-framework-res/framework-res.apk}"
R8_JAR="${R8_JAR:-/opt/android-d8/r8.jar}"
KEYSTORE="$DIR/debug.keystore"
FINAL_APK="$OUT_DIR/agent-webview-debug.apk"

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR/stubs-classes" "$OUT_DIR/app-classes" "$OUT_DIR/res_flat" "$OUT_DIR/dex"

echo "==> [1/6] Compiling compile-time Android & Xposed API stubs"
find "$DIR/stubs" -name '*.java' -print0 | xargs -0 javac --release 8 -d "$OUT_DIR/stubs-classes"

echo "==> [2/6] Compiling Java module sources (--release 8)"
find "$DIR/java" -name '*.java' -print0 | xargs -0 javac --release 8 -cp "$OUT_DIR/stubs-classes" -d "$OUT_DIR/app-classes"

echo "==> [3/6] Converting bytecode -> classes.dex via Google D8"
mapfile -t CLASS_FILES < <(find "$OUT_DIR/app-classes" -name '*.class' | sort)
java -cp "$R8_JAR" com.android.tools.r8.D8 \
  --min-api 26 \
  --release \
  --output "$OUT_DIR/dex" \
  "${CLASS_FILES[@]}"

echo "==> [4/6] Compiling resources & linking base APK with aapt2"
aapt2 compile --dir "$DIR/res" -o "$OUT_DIR/res_flat/res.zip"
aapt2 link \
  -I "$FRAMEWORK_RES" \
  --manifest "$DIR/AndroidManifest.xml" \
  -A "$DIR/assets" \
  -o "$OUT_DIR/unsigned.apk" \
  "$OUT_DIR/res_flat/res.zip"

echo "==> [5/6] Injecting classes.dex & aligning APK"
python3 - "$OUT_DIR/unsigned.apk" "$OUT_DIR/dex/classes.dex" <<'PYEOF'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "a", compression=zipfile.ZIP_DEFLATED) as zf:
    zf.write(sys.argv[2], "classes.dex")
PYEOF
zipalign -f -p 4 "$OUT_DIR/unsigned.apk" "$OUT_DIR/aligned.apk"

echo "==> [6/6] Signing APK (v1/v2/v3) with apksigner"
if [ ! -f "$KEYSTORE" ]; then
  keytool -genkeypair -v \
    -keystore "$KEYSTORE" \
    -storepass android \
    -alias agentdebug \
    -keypass android \
    -keyalg RSA \
    -keysize 2048 \
    -validity 10000 \
    -dname "CN=AgentWebViewDebug, OU=Local, O=Local, L=Local, S=Local, C=CN" >/dev/null 2>&1
fi

apksigner sign \
  --ks "$KEYSTORE" \
  --ks-pass pass:android \
  --key-pass pass:android \
  --ks-key-alias agentdebug \
  --out "$FINAL_APK" \
  "$OUT_DIR/aligned.apk"

apksigner verify --verbose "$FINAL_APK" | head -n 12
ls -lh "$FINAL_APK"
