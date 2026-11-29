#!/system/bin/sh
# 常驻守护：等开机完成后启动 hotspotd，异常退出自动拉起

MODDIR=${0%/*}
DATA=/data/adb/hotspot-panel
BIN="$MODDIR/bin/hotspotd"
LOG="$DATA/service.log"

mkdir -p "$DATA"
chmod 700 "$DATA"

# 等系统启动完成，避免与系统 WiFi / 热点服务抢初始化
i=0
while [ "$(getprop sys.boot_completed)" != "1" ]; do
    sleep 1
    i=$((i + 1))
    if [ "$i" -ge 120 ]; then
        break
    fi
done

echo "$(date '+%Y-%m-%d %H:%M:%S') 模块服务启动 (bin=$BIN)" >> "$LOG"

# 放后台，让 Magisk 的 service.sh 尽快返回，不占用启动流程
(
while true; do
    if [ -f "$DATA/stop" ]; then
        echo "$(date '+%Y-%m-%d %H:%M:%S') 检测到 stop 标记，守护退出" >> "$LOG"
        break
    fi
    if [ ! -x "$BIN" ]; then
        echo "$(date '+%Y-%m-%d %H:%M:%S') 二进制不存在或不可执行：$BIN" >> "$LOG"
        break
    fi
    "$BIN" -data "$DATA" >> "$DATA/stdout.log" 2>&1
    code=$?
    echo "$(date '+%Y-%m-%d %H:%M:%S') hotspotd 退出 code=$code，2 秒后重启" >> "$LOG"
    sleep 2
done
) &

