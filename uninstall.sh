#!/system/bin/sh
# 卸载时清理进程、封禁链与限速规则；配置目录保留，重装可直接复用

MODDIR=${0%/*}
DATA=/data/adb/hotspot-panel

touch "$DATA/stop" 2>/dev/null
pkill -f "$MODDIR/bin/hotspotd" 2>/dev/null
sleep 1

# 清理封禁链
iptables -D FORWARD -j HOTSPOT_BLOCK 2>/dev/null
iptables -F HOTSPOT_BLOCK 2>/dev/null
iptables -X HOTSPOT_BLOCK 2>/dev/null

# 清理热点接口上的限速
IFACE=$(ip -o -4 addr show 2>/dev/null | grep -E "softap|ap[0-9]|wlan1" | head -1 | awk '{print $2}' | cut -d: -f1)
if [ -n "$IFACE" ]; then
    tc qdisc del dev "$IFACE" root 2>/dev/null
    tc qdisc del dev "$IFACE" ingress 2>/dev/null
fi

# /data/adb/hotspot-panel 内的配置与日志默认保留，需彻底删除请手动执行：
# rm -rf /data/adb/hotspot-panel
