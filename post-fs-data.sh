#!/system/bin/sh
# post-fs-data 阶段：建好数据目录，保证 service.sh 启动时权限正确

MODDIR=${0%/*}
DATA=/data/adb/hotspot-panel

mkdir -p "$DATA"
chmod 700 "$DATA"
chown 0:0 "$DATA" 2>/dev/null

# 已有配置收紧权限，避免口令被普通应用读到
if [ -f "$DATA/config.json" ]; then
    chmod 600 "$DATA/config.json"
fi

# 上一次异常关机可能留下 stop 标记，开机时清掉
rm -f "$DATA/stop"
