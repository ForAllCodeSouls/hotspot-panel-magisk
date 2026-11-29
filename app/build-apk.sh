#!/usr/bin/env bash
# 不依赖 Gradle 的 APK 构建：aapt2 + javac + d8 + zipalign + apksigner。
# 需要：JDK 17（javac/keytool）、Android SDK（build-tools 与 platforms）。
#
# 用法：./app/build-apk.sh
# 产物：dist/hotspot-panel-app-<版本>.apk

set -euo pipefail

cd "$(dirname "$0")"
APP=$(pwd)
ROOT=$(dirname "$APP")

SDK=${ANDROID_SDK_ROOT:-${ANDROID_HOME:-$HOME/android-sdk}}
BUILD_TOOLS=${BUILD_TOOLS_VERSION:-33.0.2}
PLATFORM=${PLATFORM_VERSION:-33}

BT="$SDK/build-tools/$BUILD_TOOLS"
if [[ ! -x "$BT/aapt2" ]]; then
    # runner 只预装某个版本时，自动挑最高的那套
    BT=$(ls -d "$SDK/build-tools"/* 2>/dev/null | sort -V | tail -1)
fi
JAR="$SDK/platforms/android-$PLATFORM/android.jar"
if [[ ! -f "$JAR" ]]; then
    JAR=$(ls -d "$SDK/platforms"/* 2>/dev/null | sort -V | tail -1)/android.jar
fi
OUT="$APP/build"
DIST="$ROOT/dist"
VER_NAME=$(grep -o 'android:versionName="[^"]*"' AndroidManifest.xml | head -1 | cut -d'"' -f2)
VER_CODE=$(grep -o 'android:versionCode="[^"]*"' AndroidManifest.xml | head -1 | cut -d'"' -f2)

for tool in "$BT/aapt2" "$BT/d8" "$BT/zipalign" "$BT/apksigner" "$JAR"; do
    [[ -e "$tool" ]] || { echo "缺少 $tool，检查 ANDROID_SDK_ROOT 与 build-tools/platform 版本"; exit 1; }
done
if ! command -v javac >/dev/null && [[ -z "${ECJ_JAR:-}" ]]; then
    echo "缺少 javac（JDK 17）或 ECJ_JAR（本地无 JDK 时可下载 ecj.jar 顶上）"
    exit 1
fi

echo "构建 hotspot-panel-app $VER_NAME ($VER_CODE)，SDK=$SDK"

# ---------- 1. 内嵌的两个 arm 二进制 ----------
mkdir -p "$APP/assets"
for abi in arm64 armv7; do
    src="$ROOT/bin/hotspotd-$abi"
    [[ -f "$src" ]] || { echo "缺少 $src：先在 src/ 目录交叉编译 Go 服务"; exit 1; }
    cp -f "$src" "$APP/assets/hotspotd-$abi"
    chmod 644 "$APP/assets/hotspotd-$abi"
    echo "  assets/hotspotd-$abi  $(du -h "$src" | cut -f1)"
done
if [[ -f "$ROOT/bin/hotspotd-x86_64" ]]; then
    cp -f "$ROOT/bin/hotspotd-x86_64" "$APP/assets/hotspotd-x86_64"
    chmod 644 "$APP/assets/hotspotd-x86_64"
    echo "  assets/hotspotd-x86_64（给模拟器用）"
fi

rm -rf "$OUT"
mkdir -p "$OUT/compiled" "$OUT/gen" "$OUT/classes" "$OUT/dex" "$DIST"

# ---------- 2. 资源 ----------
"$BT/aapt2" compile --dir res -o "$OUT/compiled/res.zip"

"$BT/aapt2" link \
    -o "$OUT/base.apk" \
    -I "$JAR" \
    --manifest AndroidManifest.xml \
    -R "$OUT/compiled/res.zip" \
    -A assets \
    --java "$OUT/gen" \
    --auto-add-overlay \
    --min-sdk-version 21 \
    --target-sdk-version 33 \
    --version-code "$VER_CODE" \
    --version-name "$VER_NAME"
echo "  资源与 assets 已打进 base.apk"

# ---------- 3. Java ----------
find src -name '*.java' > "$OUT/sources.txt"
find "$OUT/gen" -name '*.java' >> "$OUT/sources.txt"
if command -v javac >/dev/null; then
    javac --release 8 -encoding UTF-8 -Xlint:-options \
        -classpath "$JAR" \
        -d "$OUT/classes" \
        @"$OUT/sources.txt"
    echo "  javac 编译通过"
else
    java -jar "$ECJ_JAR" -source 1.8 -target 1.8 -encoding UTF-8 -nowarn \
        -cp "$JAR" \
        -d "$OUT/classes" \
        @"$OUT/sources.txt"
    echo "  ECJ 编译通过"
fi

# ---------- 4. dex ----------
find "$OUT/classes" -name '*.class' > "$OUT/classes.txt"
"$BT/d8" --lib "$JAR" --min-api 21 --output "$OUT/dex" @"$OUT/classes.txt"
echo "  classes.dex 生成"

# ---------- 5. 组装 + 对齐 ----------
cp "$OUT/base.apk" "$OUT/unsigned.apk"
(cd "$OUT/dex" && zip -q "$OUT/unsigned.apk" classes.dex)
"$BT/zipalign" -f 4 "$OUT/unsigned.apk" "$OUT/aligned.apk"

# ---------- 6. 签名 ----------
KS=${KEYSTORE:-$APP/keystore/debug.keystore}
if [[ ! -f "$KS" ]]; then
    mkdir -p "$(dirname "$KS")"
    keytool -genkeypair -keystore "$KS" \
        -storepass android -keypass android -alias androiddebugkey \
        -keyalg RSA -keysize 2048 -validity 10000 \
        -dname "CN=Hotspot Panel, OU=Dev, O=Local, L=NA, ST=NA, C=CN" >/dev/null 2>&1
    echo "  生成签名用 keystore：$KS"
fi

"$BT/apksigner" sign \
    --ks "$KS" \
    --ks-pass pass:android \
    --key-pass pass:android \
    --out "$DIST/hotspot-panel-app-$VER_NAME.apk" \
    "$OUT/aligned.apk"

"$BT/apksigner" verify --print-certs "$DIST/hotspot-panel-app-$VER_NAME.apk" | head -3
ls -lh "$DIST/hotspot-panel-app-$VER_NAME.apk"
echo "完成：$DIST/hotspot-panel-app-$VER_NAME.apk"
