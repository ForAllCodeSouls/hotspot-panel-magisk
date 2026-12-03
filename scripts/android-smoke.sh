#!/usr/bin/env bash
# 在 Android 模拟器里把面板二进制跑起来，验证"静态 Go 程序在真实 Android 内核上
# 能不能启动、能不能监听、面板能不能访问"。
#
# 模拟器没有真实 WiFi，所以 SoftAP 开关、踢设备、限速、封禁这些都测不了，
# 这里只做冒烟：进程活着 + /api/health 通 + /api/caps 把每项能力的原始报错打出来。
#
# 用法（在 android-emulator-runner 的 script 里）：./scripts/android-smoke.sh ./bin/hotspotd-x86_64

set -euo pipefail

BIN=${1:-./bin/hotspotd-x86_64}
APK=${2:-}
D=/data/local/tmp/hp-panel
PORT=8099

if [[ ! -f "$BIN" ]]; then
    echo "找不到 $BIN"
    exit 1
fi

adb wait-for-device

# 先装 App 外壳，好让面板把「发声通道」切到 App；没给 APK 就跳过后面的广播断言
if [[ -n "$APK" && -f "$APK" ]]; then
    echo "安装 App 外壳：$APK"
    adb install -r -t "$APK" >/dev/null || echo "WARN：APK 安装失败，后面走无 App 的降级链路"
    adb shell pm path com.hotspot.panel || true
fi

adb shell rm -rf "$D" >/dev/null 2>&1 || true
adb shell mkdir -p "$D"
adb push "$BIN" /data/local/tmp/hotspotd >/dev/null
adb shell chmod 755 /data/local/tmp/hotspotd

echo "在模拟器里启动面板（非 mock，让它跑真实的命令探测）"
adb shell "cd $D && (setsid /data/local/tmp/hotspotd -data $D/data -listen 127.0.0.1:$PORT >$D/out.log 2>&1 </dev/null &) ; sleep 1"
adb forward "tcp:$PORT" "tcp:$PORT"

UP=0
for _ in $(seq 1 25); do
    if curl -sf "http://127.0.0.1:$PORT/api/health" >/dev/null 2>&1; then UP=1; break; fi
    sleep 1
done

if [[ "$UP" != "1" ]]; then
    echo "FAIL：面板没有在模拟器里起来，设备侧日志："
    adb shell "cat $D/out.log 2>/dev/null | tail -n 40" || true
    adb shell "ls -l $D/data 2>/dev/null" || true
    exit 1
fi

echo "PASS：面板已在 Android 上监听 $PORT"

COOKIE="/tmp/hp-android.cookie"
BASE="http://127.0.0.1:$PORT"
PASS=$(adb shell "cat $D/data/config.json" | python3 -c 'import json,sys;print(json.load(sys.stdin)["panel_password"])')
curl -s -c "$COOKIE" -H 'Content-Type: application/json' \
    -d "{\"password\":\"$PASS\"}" "http://127.0.0.1:$PORT/api/login" >/dev/null

echo
echo "能力探测结果（模拟器没有 SoftAP，失败项属于预期）："
curl -s -b /tmp/hp-android.cookie "http://127.0.0.1:$PORT/api/caps" | python3 -m json.tool | head -60

echo
echo "读一次状态，确认采集循环在 Android 上不会崩："
curl -s -b /tmp/hp-android.cookie "http://127.0.0.1:$PORT/api/state" | python3 -c '
import json, sys
d = json.load(sys.stdin)
print("  热点 active =", d.get("hotspot", {}).get("active"))
print("  设备数 =", len(d.get("clients", [])))
print("  电池 =", d.get("phone", {}).get("battery_pct"))
'

echo
echo "[APN 诊断：在真机上跑一遍只读命令]"
curl -s -b "$COOKIE" "$BASE/api/phone/apn/diag" | python3 -c '
import json, sys
d = json.load(sys.stdin)["diag"]
print("  root =", d["root"], "uid =", d["uid"])
print("  subId =", d["sub_id"], "运营商 =", d["numeric"])
print("  preferapn =", (d["prefer_raw"] or "（空）").replace("\n", " | ")[:120])
print("  settings =", d["settings_value"] or "（空）")
print("  carriers =", d["carrier_count"], "条", d["carrier_err"] or "")
assert "prefer_raw" in d and "carrier_count" in d, "诊断结构缺字段"
print("  PASS：诊断接口在设备上返回了完整结构")
'

echo
echo "[整点报时：Go 侧探测 + 试听]"
curl -s -b "$COOKIE" "$BASE/api/sound" | python3 -c '
import json, sys
d = json.load(sys.stdin)["chime"]
print("  App 在装 =", d["app_installed"])
print("  命令行播放器 =", repr(d["player"]))
print("  下一次报时 =", d["next_at"])
print("  WAV 路径 =", d["wav_path"])
'
adb shell "ls -l $D/data/chime.wav 2>/dev/null || echo '  WAV 还没生成'" || true

SOUND_TEST=$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/sound/test")
echo "  试听返回：$SOUND_TEST"
VIA=$(echo "$SOUND_TEST" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("via",""))')
if [[ -n "$APK" ]]; then
    if [[ "$VIA" == "app" ]]; then
        echo "  PASS：广播送达 App，走 App 发声通道"
    else
        echo "  WARN：装了 App 但这次走的是 ${VIA:-空}（模拟器常无 TTS 引擎，属预期）"
    fi
fi

echo "[自定义播报：任意文字 -> App TTS]"
SPEAK=$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"text":"热点已开，客人可以连了"}' "$BASE/api/sound/speak")
echo "  播报返回：$SPEAK"
echo "$SPEAK" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok"), "播报失败：%s" % d
assert d["text"] == "热点已开，客人可以连了", "文字被改写：%r" % d["text"]
print("  PASS：文字原样送达，通道 =", d["via"])
'
LAST_TEXT=$(curl -s -b "$COOKIE" "$BASE/api/sound" | python3 -c 'import json,sys;print(json.load(sys.stdin)["chime"]["last_text"])')
echo "  面板记录的最后一条 = $LAST_TEXT"
adb logcat -d -s hotspot-chime:V | tail -5 || true

echo
echo "  App 侧报时日志（没有引擎时报 WARN 也算正常）："
adb logcat -d -s hotspot-chime:* 2>/dev/null | tail -n 12 || true
echo "  crash 缓冲（应为空）："
adb logcat -d -b crash 2>/dev/null | tail -n 10 || true

echo
echo "导出诊断包，保留为构建产物："
curl -s -b /tmp/hp-android.cookie "http://127.0.0.1:$PORT/api/diag" -o diag-android.txt
echo "  已写入 diag-android.txt（$(wc -l < diag-android.txt) 行）"

echo
echo "模拟器冒烟通过（热点相关能力需真机验证）"
