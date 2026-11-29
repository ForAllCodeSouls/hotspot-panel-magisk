#!/system/bin/sh
# Magisk 安装脚本：按 CPU 架构只保留一份二进制

SKIPUNZIP=0

ui_print "- 热点管理面板 $(grep_prop version $TMPDIR/module.prop 2>/dev/null)"

case "$ARCH" in
    arm64)
        ui_print "- 架构 arm64-v8a"
        rm -f "$MODPATH/bin/hotspotd-armv7"
        mv -f "$MODPATH/bin/hotspotd-arm64" "$MODPATH/bin/hotspotd"
        ;;
    arm)
        ui_print "- 架构 armeabi-v7a"
        rm -f "$MODPATH/bin/hotspotd-arm64"
        mv -f "$MODPATH/bin/hotspotd-armv7" "$MODPATH/bin/hotspotd"
        ;;
    *)
        abort "! 不支持的架构：$ARCH（本模块只提供 arm64 与 armv7）"
        ;;
esac

set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "$MODPATH/service.sh" 0 0 0755
set_perm "$MODPATH/post-fs-data.sh" 0 0 0755
set_perm "$MODPATH/action.sh" 0 0 0755
set_perm "$MODPATH/uninstall.sh" 0 0 0755
set_perm "$MODPATH/bin/hotspotd" 0 0 0755

ui_print "- 安装完成，重启后自动启动"
ui_print "- 打开 Magisk 模块页点「操作」可查看面板地址与口令"
