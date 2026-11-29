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
D=/data/local/tmp/hp-panel
PORT=8099

if [[ ! -f "$BIN" ]]; then
    echo "找不到 $BIN"
    exit 1
fi

adb wait-for-device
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

PASS=$(adb shell "cat $D/data/config.json" | python3 -c 'import json,sys;print(json.load(sys.stdin)["panel_password"])')
curl -s -c /tmp/hp-android.cookie -H 'Content-Type: application/json' \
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
echo "导出诊断包，保留为构建产物："
curl -s -b /tmp/hp-android.cookie "http://127.0.0.1:$PORT/api/diag" -o diag-android.txt
echo "  已写入 diag-android.txt（$(wc -l < diag-android.txt) 行）"

echo
echo "模拟器冒烟通过（热点相关能力需真机验证）"
