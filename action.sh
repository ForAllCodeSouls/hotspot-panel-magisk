#!/system/bin/sh
# Magisk 模块「操作」按钮：显示面板地址与口令，并支持一次性动作
# 用法：把动作写进 /data/adb/hotspot-panel/action（restart / stop / start / on / off），
# 再点模块的「操作」按钮执行，执行后文件自动删除。

MODDIR=${0%/*}
DATA=/data/adb/hotspot-panel
CONF="$DATA/config.json"

mkdir -p "$DATA"

# ---------------------------------------------------------------- 一次性动作
if [ -f "$DATA/action" ]; then
    ACTION=$(cat "$DATA/action" 2>/dev/null | tr -d ' \r\n')
    rm -f "$DATA/action"
    case "$ACTION" in
        restart)
            pkill -f "$MODDIR/bin/hotspotd" 2>/dev/null
            sleep 1
            echo "已重启面板进程（守护脚本会自动拉起）"
            ;;
        stop)
            touch "$DATA/stop"
            pkill -f "$MODDIR/bin/hotspotd" 2>/dev/null
            echo "已停止面板服务，重启手机或删除 $DATA/stop 后恢复"
            ;;
        start)
            rm -f "$DATA/stop"
            if ! pidof hotspotd >/dev/null 2>&1; then
                "$MODDIR/bin/hotspotd" -data "$DATA" >> "$DATA/stdout.log" 2>&1 &
            fi
            echo "已启动面板服务"
            ;;
        on)
            SSID=$(grep -o '"ssid": *"[^"]*"' "$CONF" 2>/dev/null | head -1 | sed 's/.*: *"//;s/"$/')
            SEC=$(grep -o '"security": *"[^"]*"' "$CONF" 2>/dev/null | head -1 | sed 's/.*: *"//;s/"$/')
            PASS=$(grep -o '"password": *"[^"]*"' "$CONF" 2>/dev/null | head -1 | sed 's/.*: *"//;s/"$/')
            BAND=$(grep -o '"band": *"[^"]*"' "$CONF" 2>/dev/null | head -1 | sed 's/.*: *"//;s/"$/')
            [ -z "$SSID" ] && SSID=AndroidAP
            [ -z "$SEC" ] && SEC=wpa2
            [ -z "$BAND" ] && BAND=2
            if [ "$SEC" = "open" ]; then
                cmd wifi start-softap "$SSID" open -b "$BAND"
            else
                cmd wifi start-softap "$SSID" "$SEC" "$PASS" -b "$BAND"
            fi
            echo "已尝试开启热点：$SSID"
            ;;
        off)
            cmd wifi stop-softap
            echo "已尝试关闭热点"
            ;;
        *)
            echo "未知动作：$ACTION"
            ;;
    esac
    echo
fi

# ---------------------------------------------------------------- 状态
echo "热点管理面板"
echo "========================================"

PID=$(pidof hotspotd 2>/dev/null)
if [ -n "$PID" ]; then
    echo "服务状态   运行中 (pid $PID)"
else
    if [ -f "$DATA/stop" ]; then
        echo "服务状态   已停止（存在 stop 标记）"
    else
        echo "服务状态   未运行"
    fi
fi

PORT=$(grep -o '"port": *[0-9]*' "$CONF" 2>/dev/null | head -1 | grep -o '[0-9]*')
[ -z "$PORT" ] && PORT=8080

IP=$(ip -o -4 addr show 2>/dev/null | grep -E "softap|ap[0-9]|wlan1" | head -1 | awk '{print $4}' | cut -d/ -f1)
[ -z "$IP" ] && IP=$(ip -o -4 addr show wlan0 2>/dev/null | head -1 | awk '{print $4}' | cut -d/ -f1)
[ -z "$IP" ] && IP=手机当前IP

echo "面板地址   http://$IP:$PORT"

PASS=$(grep -o '"panel_password": *"[^"]*"' "$CONF" 2>/dev/null | head -1 | sed 's/.*: *"//;s/"$/')
if [ -n "$PASS" ]; then
    echo "面板口令   $PASS"
else
    echo "面板口令   首次启动后生成，见 config.json"
fi

IFACE=$(ip -o -4 addr show 2>/dev/null | grep -E "softap|ap[0-9]|wlan1" | head -1 | awk '{print $2}' | cut -d: -f1)
[ -z "$IFACE" ] && IFACE=未识别

APSTATE=$(dumpsys wifi 2>/dev/null | grep -o "mSoftApState: [0-9]* ([A-Z_]*)" | head -1)
[ -z "$APSTATE" ] && APSTATE="状态未知"
echo "热点接口   $IFACE · $APSTATE"

CLIENTS=$(dumpsys tethering 2>/dev/null | grep -c "ClientInfo{")
echo "在线设备   $CLIENTS 台"

echo "----------------------------------------"
echo "一次性动作："
echo "  echo restart > $DATA/action   重启面板"
echo "  echo stop    > $DATA/action   停止服务"
echo "  echo start   > $DATA/action   启动服务"
echo "  echo on      > $DATA/action   用配置开热点"
echo "  echo off     > $DATA/action   关热点"
echo "写好后回来点本按钮执行。"
