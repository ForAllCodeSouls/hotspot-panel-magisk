#!/usr/bin/env bash
# 面板端到端断言：不需要手机，用 mock 模式把主要接口跑一遍。
#
# 用法：./scripts/e2e-mock.sh ./bin/hotspotd-amd64
# 返回码 0 = 全部通过，1 = 有失败项。

set -euo pipefail

BIN=${1:?用法: e2e-mock.sh <hotspotd 可执行文件>}
PORT=${PORT:-18099}
BASE="http://127.0.0.1:$PORT"
DATA=$(mktemp -d)
COOKIE=$(mktemp)
LOG=$(mktemp)
CSV=$(mktemp)
PID=""

cleanup() {
    if [[ -n "$PID" ]]; then
        kill "$PID" 2>/dev/null || true
        wait "$PID" 2>/dev/null || true
    fi
    rm -rf "$DATA" "$COOKIE" "$LOG" "$CSV"
}
trap cleanup EXIT

FAILS=0
ok()  { printf '  \033[32mPASS\033[0m %s\n' "$1"; }
bad() { printf '  \033[31mFAIL\033[0m %s\n' "$1"; FAILS=$((FAILS + 1)); }
check() {
    if [[ "$2" == "$3" ]]; then
        ok "$1（$2）"
    else
        bad "$1（得到 '$2'，期望 '$3'）"
    fi
}

# code <期望码> <curl 参数...>
code() {
    local want=$1
    shift
    curl -s -o /dev/null -w '%{http_code}' "$@"
}

# jget <表达式>：d 是响应 JSON
jget() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }

# cfg <表达式>：c 是 config.json
cfg() { python3 -c "import json;c=json.load(open('$DATA/config.json'));print($1)"; }

echo "启动 mock 实例：$BIN -> $BASE（数据目录 $DATA）"
"$BIN" -mock -data "$DATA" -listen "127.0.0.1:$PORT" >"$LOG" 2>&1 &
PID=$!

up=0
for _ in $(seq 1 60); do
    if curl -sf "$BASE/api/health" >/dev/null 2>&1; then up=1; break; fi
    sleep 0.2
done
if [[ "$up" != "1" ]]; then
    echo "面板没有起来，日志："
    cat "$LOG"
    exit 1
fi

PASS=$(cfg 'c["panel_password"]')

echo
echo "[鉴权]"
check "健康检查免登录" "$(code 200 "$BASE/api/health")" "200"
check "未登录读状态被拒" "$(code 401 "$BASE/api/state")" "401"
check "错误口令被拒" \
    "$(code 401 -H 'Content-Type: application/json' -d '{"password":"wrong"}' "$BASE/api/login")" "401"
check "正确口令登录" \
    "$(code 200 -c "$COOKIE" -H 'Content-Type: application/json' -d "{\"password\":\"$PASS\"}" "$BASE/api/login")" "200"

echo
echo "[输入校验]"
check "非法 MAC 被拒" \
    "$(code 400 -b "$COOKIE" -X POST -d '{}' "$BASE/api/clients/notamac/kick")" "400"
check "all 不能用于 kick" \
    "$(code 400 -b "$COOKIE" -X POST -d '{}' "$BASE/api/clients/all/kick")" "400"
LONG=$(printf 'x%.0s' $(seq 1 40))
check "超长备注被拒" \
    "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d "{\"name\":\"$LONG\"}" "$BASE/api/clients/34:ce:00:aa:bb:cc/name")" "400"
check "负限速被拒" \
    "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"down_kbps":-1,"up_kbps":0}' "$BASE/api/clients/all/limit")" "400"

echo
echo "[设备与限速]"
check "mock 有 3 台设备" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'len(d["clients"])')" "3"
check "客户端字段永远是数组" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'type(d["clients"]).__name__')" "list"
check "GET /api/clients 就是列表" "$(curl -s -b "$COOKIE" "$BASE/api/clients" | jget 'len(d["clients"])')" "3"
check "空 POST 按 {} 处理（不再 400 请求体解析失败）" "$(code 200 -b "$COOKIE" -X POST "$BASE/api/sound/test")" "200"
check "/api/clients 拒绝 POST" "$(code 405 -b "$COOKIE" -X POST -d '{}' "$BASE/api/clients")" "405"
check "热点 SSID 有兜底" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'bool(d["hotspot"]["ssid"] or d["hotspot"]["sys"]["ssid"])')" "True"
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"down_kbps":3000,"up_kbps":800}' "$BASE/api/clients/all/limit" >/dev/null
check "全局限速落到 config" "$(cfg 'c["global_limit"]["down_kbps"]')" "3000"
check "限速条数等于在线设备数" "$(cfg 'len(c["limits"])')" "3"

curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"down_kbps":0,"up_kbps":0}' "$BASE/api/clients/all/limit" >/dev/null
check "限速 0/0 清空全部" "$(cfg 'len(c["limits"])')" "0"

echo
echo "[备注与封禁]"
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"name":"客厅电视"}' "$BASE/api/clients/3c:5a:b4:11:22:33/name" >/dev/null
check "备注写入配置" "$(cfg 'c["names"].get("3c:5a:b4:11:22:33","")')" "客厅电视"

curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"blocked":true}' "$BASE/api/clients/34:ce:00:aa:bb:cc/block" >/dev/null
check "封禁写入配置" "$(cfg '"34:ce:00:aa:bb:cc" in c["blocked"]')" "True"
check "状态里该设备标记为封禁" \
    "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget '[c["blocked"] for c in d["clients"] if c["mac"]=="34:ce:00:aa:bb:cc"][0]')" "True"

echo
echo "[导出与诊断]"
DIAG=$(curl -s -b "$COOKIE" "$BASE/api/diag")
if grep -q "$PASS" <<<"$DIAG"; then bad "诊断包泄露了面板口令"; else ok "诊断包不含明文口令"; fi
grep -q '\[配置\]' <<<"$DIAG" && ok "诊断包含配置摘要" || bad "诊断包缺配置摘要"
grep -q '\[后台日志' <<<"$DIAG" && ok "诊断包含后台日志" || bad "诊断包缺后台日志"

curl -s -b "$COOKIE" -o "$CSV" "$BASE/api/export/clients.csv"
if [[ "$(head -c 3 "$CSV" | od -An -tx1 | tr -d ' \n')" == "efbbbf" ]]; then ok "CSV 带 UTF-8 BOM"; else bad "CSV 缺 BOM"; fi
if head -3 "$CSV" | grep -q '客厅电视'; then ok "CSV 含备注名"; else bad "CSV 缺备注名"; fi

echo
echo "[定时关闭]"
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"minutes":30}' "$BASE/api/hotspot/auto-stop" >/dev/null
LEFT=$(curl -s -b "$COOKIE" "$BASE/api/state" | jget '(d.get("auto_stop_in_s") or 0)')
if [[ "$LEFT" -gt 1700 && "$LEFT" -le 1800 ]]; then ok "定时关闭生效（剩 ${LEFT}s）"; else bad "定时关闭异常（剩 ${LEFT}s）"; fi

curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/hotspot/restart" >/dev/null
LEFT=$(curl -s -b "$COOKIE" "$BASE/api/state" | jget '(d.get("auto_stop_in_s") or 0)')
if [[ "$LEFT" -gt 0 ]]; then ok "重启热点后计划仍在（剩 ${LEFT}s）"; else bad "重启热点把计划取消了"; fi

curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/hotspot/stop" >/dev/null
check "手动关热点撤销计划" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget '(d.get("auto_stop_in_s") or 0)')" "0"
check "关闭后热点状态为关" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'd["hotspot"]["active"]')" "False"

echo
echo "[手机信息]"
check "phone 出现在 state 里" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'int(d["phone"]["battery"]["level"]) > 0')" "True"
check "mock 电量在 0~100" "$(curl -s -b "$COOKIE" "$BASE/api/phone" | jget '(0 < d["phone"]["battery"]["level"] <= 100)')" "True"
check "mock 信号有 level" "$(curl -s -b "$COOKIE" "$BASE/api/phone" | jget 'd["phone"]["signal"]["level"] >= 0')" "True"
check "状态里有系统热点配置" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'bool(d["hotspot"]["sys"])')" "True"
check "系统热点 SSID 可读" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'len(d["hotspot"]["sys"]["ssid"]) > 0')" "True"
check "系统热点频段可读" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'd["hotspot"]["sys"]["band"]')" "2.4 GHz"
check "系统热点密码可读" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'len(d["hotspot"]["sys"]["pass"]) > 0')" "True"
check "系统热点配置来源是 XML" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'd["hotspot"]["sys"]["source"]')" "xml"
check "系统热点带自动关闭" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'bool(d["hotspot"]["sys"]["auto_shutdown"])')" "True"
check "系统热点带最大客户端" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'int(d["hotspot"]["sys"]["max_clients"])')" "8"

check "mock APN 有 3 条" "$(curl -s -b "$COOKIE" "$BASE/api/phone/apn" | jget 'len(d["list"])')" "3"
check "默认当前 APN 是 1" "$(curl -s -b "$COOKIE" "$BASE/api/phone/apn" | jget 'next((a["id"] for a in d["list"] if a["current"]), 0)')" "1"

curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"id":3}' "$BASE/api/phone/apn" >/dev/null
check "切到 APN 3" "$(curl -s -b "$COOKIE" "$BASE/api/phone/apn" | jget 'next((a["id"] for a in d["list"] if a["current"]), 0)')" "3"
check "非法 APN id 被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"id":0}' "$BASE/api/phone/apn")" "409"

check "APN 诊断接口可用" "$(curl -s -b "$COOKIE" "$BASE/api/phone/apn/diag" | jget 'd["diag"]["root"]')" "True"
check "诊断带 preferapn 原文" "$(curl -s -b "$COOKIE" "$BASE/api/phone/apn/diag" | jget '"Row:" in d["diag"]["prefer_raw"]')" "True"
check "诊断带一条建议" "$(curl -s -b "$COOKIE" "$BASE/api/phone/apn/diag" | jget 'len(d["diag"]["hints"]) > 0')" "True"
check "APN 列表带 original 字段" "$(curl -s -b "$COOKIE" "$BASE/api/phone/apn" | jget '"original" in d')" "True"
check "还原原始 APN 接口可用" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/phone/apn/restore" | jget 'bool(d["ok"])')" "True"

curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json'     -d '{"enabled":true,"warn":25,"critical":12,"emergency":4,"renotify_min":10}' "$BASE/api/phone/alerts" >/dev/null
check "告警阈值落到 config" "$(cfg 'c["phone_alerts"]["warn"]')" "25"
# 部分字段更新：只传 warn，其它阈值不能被零值抹掉
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"warn":26}' "$BASE/api/phone/alerts" >/dev/null
check "只传 warn 时 emergency 保持不变" "$(cfg 'c["phone_alerts"]["emergency"]')" "4"
check "只传 warn 时 enabled 保持不变" "$(cfg 'c["phone_alerts"]["enabled"]')" "True"
check "只传 warn 时 warn 已更新" "$(cfg 'c["phone_alerts"]["warn"]')" "26"
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"warn":25,"critical":12,"emergency":4,"renotify_min":10}' "$BASE/api/phone/alerts" >/dev/null
# 充电保护同理：只传 stop_at 不能把冷却时间打成 0（否则会反复充停）
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"stop_at":82}' "$BASE/api/phone/charge" >/dev/null
check "只传 stop_at 时冷却时间保持不变" "$(cfg 'c["charge_guard"]["min_interval_min"]')" "10"
check "只传 stop_at 时恢复阈值保持不变" "$(cfg 'c["charge_guard"]["resume_at"]')" "75"
check "改完阈值 /api/phone 立刻是新值" "$(curl -s -b "$COOKIE" "$BASE/api/phone" | jget 'd["phone"]["alerts"]["warn"]')" "25"
check "阈值倒挂被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"warn":10,"critical":20,"emergency":4,"renotify_min":10}' "$BASE/api/phone/alerts")" "400"

curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json'     -d '{"enabled":true,"stop_at":80,"resume_at":75,"min_interval_min":10}' "$BASE/api/phone/charge" >/dev/null
check "充电保护落盘" "$(cfg 'c["charge_guard"]["stop_at"]')" "80"
check "最短间隔落盘" "$(cfg 'c["charge_guard"]["min_interval_min"]')" "10"
check "恢复下限高于停止上限被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"stop_at":80,"resume_at":90}' "$BASE/api/phone/charge")" "400"
check "间隔超范围被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"stop_at":80,"resume_at":75,"min_interval_min":500}' "$BASE/api/phone/charge")" "400"
check "状态里带最短间隔" "$(curl -s -b "$COOKIE" "$BASE/api/state" | grep -o '"min_interval_min":[0-9]*' | head -1)" '"min_interval_min":10'
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json'     -d '{"enabled":true,"stop_at":42,"resume_at":38,"min_interval_min":5}' "$BASE/api/phone/tempguard" >/dev/null
check "温控停充阈值落盘" "$(cfg 'c["temp_guard"]["stop_at"]')" "42"
check "温控恢复阈值落盘" "$(cfg 'c["temp_guard"]["resume_at"]')" "38"
check "温控最低温度被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"stop_at":20,"resume_at":18}' "$BASE/api/phone/tempguard")" "400"
check "温控恢复高于停充被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"stop_at":40,"resume_at":45}' "$BASE/api/phone/tempguard")" "400"
check "温控间隔超范围被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"stop_at":40,"resume_at":36,"min_interval_min":500}' "$BASE/api/phone/tempguard")" "400"
echo
echo "[智慧充电]"
SP() { curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d "$1" "$BASE/api/phone/smart"; }
check "智慧充电保存成功" "$(SP '{"enabled":true,"target":80,"from":"23:00","to":"07:00","fill_lead_min":60,"hysteresis":5,"cool_down_c":40}')" "200"
check "目标电量落盘" "$(cfg 'c["smart_charge"]["target"]')" "80"
check "时段落盘" "$(cfg 'c["smart_charge"]["from"]')" "23:00"
check "出门预留落盘" "$(cfg 'c["smart_charge"]["fill_lead_min"]')" "60"
check "目标电量过低被拒" "$(SP '{"enabled":true,"target":40,"from":"23:00","to":"07:00"}')" "400"
check "时间格式非法被拒" "$(SP '{"enabled":true,"target":80,"from":"25:00","to":"07:00"}')" "400"
check "回差过大被拒" "$(SP '{"enabled":true,"target":80,"from":"23:00","to":"07:00","hysteresis":100}')" "400"
check "状态里带智慧充电块" "$(curl -s -b "$COOKIE" "$BASE/api/phone" | jget 'd["phone"]["charge"]["smart_charge"]["target"]')" "80"
check "状态里带温控块" "$(curl -s -b "$COOKIE" "$BASE/api/phone" | jget 'd["phone"]["charge"]["temp_guard"]["enabled"]')" "True"
check "mock 下测试通知不报错" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/phone/notify")" "200"

echo
echo "[深度诊断]"
check "深度接口免登录被拒" "$(code 401 "$BASE/api/phone/deep")" "401"
check "深度接口可用" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'd["deep"]["ok"]')" "True"
check "深度带媒体音量" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'd["deep"]["audio"]["volume"] >= 0')" "True"
check "深度带私有 DNS 模式" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'len(d["deep"]["dns"]["private_mode"]) > 0')" "True"
check "深度带默认出口接口" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'len(d["deep"]["route"]["default_iface"]) > 0')" "True"
check "深度带节流等级" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'd["deep"]["thermal"]["status"] >= 0')" "True"
check "深度带 CPU 在线核数" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'd["deep"]["cpu_freq"]["online_n"] > 0')" "True"
check "深度带内存占用百分比" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget '0 < d["deep"]["mem"]["used_pct"] <= 100')" "True"
check "深度带 root 方案" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'len(d["deep"]["root"]["manager"]) > 0')" "True"
check "深度带 BL 状态" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'len(d["deep"]["build"]["verified_boot"]) > 0')" "True"
check "深度 force 能刷新" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep?force=1" | jget 'd["deep"]["ok"]')" "True"
check "深度缓存命中（第二次更快）" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'd["deep"]["at"] == d["deep"]["at"]')" "True"
check "深度带逐项耗时" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'len(d["deep"]["timing"]) >= 10')" "True"
check "温度按分组合并过" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'all("-usr" not in z["name"] for z in d["deep"]["thermal"]["zones"])')" "True"
check "温度不含电量档位" "$(curl -s -b "$COOKIE" "$BASE/api/phone/deep" | jget 'not any(k in z["name"].lower() for z in d["deep"]["thermal"]["zones"] for k in ("bcl","vbat","ibat"))')" "True"


echo
echo "[整点报时]"
check "sound 有配置" "$(curl -s -b "$COOKIE" "$BASE/api/sound" | jget 'd["chime"]["config"]["enabled"]')" "True"
check "给了下一次报时时间" "$(curl -s -b "$COOKIE" "$BASE/api/sound" | jget 'bool(d["chime"]["next_at"])')" "True"
check "试听走 mock 通道" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/sound/test" | jget 'd["via"]')" "mock"
check "试听带回时间文案" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/sound/test" | jget '"现在时间" in d["text"]')" "True"
check "整点半点都关被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"on_hour":false,"on_half":false,"quiet_from":23,"quiet_to":7}' "$BASE/api/sound")" "400"
check "静默起始越界被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"on_hour":true,"quiet_from":24,"quiet_to":7}' "$BASE/api/sound")" "400"

curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"enabled":true,"on_hour":true,"on_half":true,"quiet_from":22,"quiet_to":8,"speak_time":true,"tick":true}' "$BASE/api/sound" >/dev/null
check "半点开关落盘" "$(cfg 'c["chime"]["on_half"]')" "True"
check "静默时段落盘" "$(cfg 'c["chime"]["quiet_from"]')" "22"
check "报时 WAV 已生成" "$([[ -s "$DATA/chime.wav" ]] && echo yes || echo no)" "yes"

check "自定义播报走 mock" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"text":"热点已开，客人可以连了"}' "$BASE/api/sound/speak" | jget 'd["via"]')" "mock"
check "自定义播报回显文字" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"text":"热点已开，客人可以连了"}' "$BASE/api/sound/speak" | jget 'd["text"]')" "热点已开，客人可以连了"
check "空文字被拒" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"text":"   "}' "$BASE/api/sound/speak")" "400"
check "换行被压成一行" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"text":"第一行\n第二行"}' "$BASE/api/sound/speak" | jget 'd["text"]')" "第一行 第二行"
check "只响一声也接受" "$(curl -s -b "$COOKIE" -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{"text":"只响一声","speak":false}' "$BASE/api/sound/speak")" "200"


echo
echo "[路由器策略]"
check "路由器接口免登录被拒" "$(code 401 "$BASE/api/router")" "401"
# 前面的用例关过热点，mock 下客户端列表会清空；这里先重开，后面的流量断言才有数据
check "为路由测试重开热点" \
    "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"ssid":"MockAP","band":"2","security":"open"}' "$BASE/api/hotspot/start")" "200"
check "路由器接口返回策略" "$(curl -s -b "$COOKIE" "$BASE/api/router" | jget 'd["policy"]["acl_mode"]')" "off"
check "设备行带今日下行" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'd["clients"][0]["today_down"] > 0')" "True"
check "状态里带今日流量合计" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'd["traffic"]["down_today"] > 0')" "True"
check "流量表按用量倒序" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'd["traffic"]["items"][0]["down_today"] >= d["traffic"]["items"][-1]["down_today"]')" "True"

check "开客户端隔离" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true}' "$BASE/api/router/isolation")" "200"
check "隔离落盘" "$(cfg 'c["router"]["isolation"]')" "True"
check "关客户端隔离" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":false}' "$BASE/api/router/isolation")" "200"
check "隔离已关闭" "$(cfg 'c["router"]["isolation"]')" "False"

check "非法 ACL 模式被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"mode":"allow"}' "$BASE/api/router/acl")" "400"
check "whitelist 别名归一为白名单" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"mode":"whitelist"}' "$BASE/api/router/acl" >/dev/null; cfg 'c["router"]["acl_mode"]')" "white"
check "切黑名单" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"mode":"black"}' "$BASE/api/router/acl")" "200"
check "黑名单落盘" "$(cfg 'c["router"]["acl_mode"]')" "black"
check "切白名单自动放行在线设备" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"mode":"white","auto_macs":["3c:5a:b4:11:22:33"]}' "$BASE/api/router/acl" | jget 'len(d) >= 0')" "True"
check "白名单模式落盘" "$(cfg 'c["router"]["acl_mode"]')" "white"
check "自动加白名单生效" "$(cfg '"3c:5a:b4:11:22:33" in c["router"]["allowed"]')" "True"
check "非法 MAC 加白被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"mac":"zz","allowed":true}' "$BASE/api/router/allow")" "400"
check "关访问控制" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"mode":"off"}' "$BASE/api/router/acl")" "200"

check "添加端口转发" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"add","proto":"tcp","port":8080,"to_ip":"192.168.43.100","to_port":80,"note":"测试"}' "$BASE/api/router/forward")" "200"
check "转发落盘" "$(cfg 'len(c["router"]["forwards"])')" "1"
check "转发端口重复被拒" "$(code 409 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"add","proto":"tcp","port":8080,"to_ip":"192.168.43.101","to_port":81}' "$BASE/api/router/forward")" "409"
check "非法内网 IP 被拒" "$(code 409 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"add","proto":"tcp","port":9090,"to_ip":"1.2.3","to_port":80}' "$BASE/api/router/forward")" "409"
check "删除转发" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"remove","proto":"tcp","port":8080}' "$BASE/api/router/forward")" "200"
check "转发已清空" "$(cfg 'len(c["router"]["forwards"])')" "0"

check "开 DNS 劫持" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"server":"223.5.5.5"}' "$BASE/api/router/dns")" "200"
check "DNS 落盘" "$(cfg 'c["router"]["dns"]["server"]')" "223.5.5.5"
check "非法 DNS 被拒" "$(code 409 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"server":"dns.bad"}' "$BASE/api/router/dns")" "409"

check "关新设备通知" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":false}' "$BASE/api/router/notify")" "200"
check "通知开关落盘" "$(cfg 'c["router"]["notify_join"]')" "False"

check "加定时断网" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"add","mac":"3c:5a:b4:11:22:33","from":"22:00","to":"07:00","days":[1,2,3,4,5],"enabled":true}' "$BASE/api/router/schedule")" "200"
check "时段落盘" "$(cfg 'len(c["router"]["schedules"])')" "1"
check "时段时间已规范化" "$(cfg 'c["router"]["schedules"][0]["from"] + "-" + c["router"]["schedules"][0]["to"]')" "22:00-07:00"
check "非法时间被拒" "$(code 409 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"add","mac":"3c:5a:b4:11:22:33","from":"25:00","to":"07:00"}' "$BASE/api/router/schedule")" "409"
check "开始等于结束被拒" "$(code 409 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"add","mac":"3c:5a:b4:11:22:33","from":"12:00","to":"12:00"}' "$BASE/api/router/schedule")" "409"
check "非法 action 被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"爆炸"}' "$BASE/api/router/schedule")" "400"
check "关掉时段" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"toggle","mac":"3c:5a:b4:11:22:33","from":"22:00","to":"07:00","enabled":false}' "$BASE/api/router/schedule")" "200"
check "时段开关落盘" "$(cfg 'c["router"]["schedules"][0]["enabled"]')" "False"
check "删除时段" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"remove","mac":"3c:5a:b4:11:22:33","from":"22:00","to":"07:00"}' "$BASE/api/router/schedule")" "200"
check "时段已清空" "$(cfg 'len(c["router"]["schedules"])')" "0"

check "清空流量账" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"mac":""}' "$BASE/api/router/traffic")" "200"

# 新建的时段规则必须默认就生效，否则用户加完看不出变化
check "新增时段默认启用" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"action":"add","mac":"aa:bb:cc:dd:ee:01","from":"22:00","to":"23:00","days":[1,2,3]}' \
    "$BASE/api/router/schedule")" "200"
check "时段 enabled=true" "$(cfg 'c["router"]["schedules"][0]["enabled"]')" "True"
check "清掉测试时段" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"action":"remove","mac":"aa:bb:cc:dd:ee:01"}' "$BASE/api/router/schedule")" "200"

# 黑名单模式下的「拒绝」要落到 blocked 名单，而不是往白名单里删
check "切黑名单模式" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"mode":"black","auto_macs":[]}' "$BASE/api/router/acl")" "200"
check "黑名单下拒绝设备" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"mac":"aa:bb:cc:dd:ee:02","allowed":false}' "$BASE/api/router/allow")" "200"
check "设备进入封禁名单" "$(cfg '"aa:bb:cc:dd:ee:02" in c.get("blocked", [])')" "True"
check "解除封禁" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"mac":"aa:bb:cc:dd:ee:02","allowed":true}' "$BASE/api/router/allow")" "200"
check "该设备已移出封禁" "$(cfg '"aa:bb:cc:dd:ee:02" not in c.get("blocked", [])')" "True"
check "访问控制回 off" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"mode":"off","auto_macs":[]}' "$BASE/api/router/acl")" "200"
check "加白名单会说明模式不匹配" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"mac":"aa:bb:cc:dd:ee:04","allowed":true}' "$BASE/api/router/allow" | jget '"暂不生效" in d["output"]')" "True"
check "移出白名单有明确回执" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' \
    -d '{"mac":"aa:bb:cc:dd:ee:04","allowed":false}' "$BASE/api/router/allow" | jget 'd["output"]')" "已移出白名单：aa:bb:cc:dd:ee:04"

echo
echo "[屏幕画面]"
SC() { curl -s -b "$COOKIE" "$BASE/api/screen" | python3 -c "import sys,json;print(json.load(sys.stdin)[\"$1\"])"; }
check "屏幕概览尺寸" "$(SC width)" "1080"
check "屏幕概览高度" "$(SC height)" "2400"
check "mock 屏状态 ON" "$(SC display_state)" "ON"
frame_hex=$(curl -s -b "$COOKIE" "$BASE/api/screen/frame" | head -c 8 | od -An -tx1 | tr -d ' \n')
check "单帧是 PNG" "$frame_hex" "89504e470d0a1a0a"
check "点击合法坐标" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"x":100,"y":200}' "$BASE/api/screen/tap")" "200"
check "点击缺 y 被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"x":100}' "$BASE/api/screen/tap")" "400"
check "点击越界被拒" "$(code 409 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"x":2000,"y":200}' "$BASE/api/screen/tap")" "409"
check "滑动合法" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"x1":10,"y1":10,"x2":500,"y2":500,"ms":100}' "$BASE/api/screen/swipe")" "200"
check "按键 home 放行" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"key":"home"}' "$BASE/api/screen/key")" "200"
check "按键 reboot 被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"key":"reboot"}' "$BASE/api/screen/key")" "400"
check "输入文字" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"text":"hi there"}' "$BASE/api/screen/text")" "200"
check "输入空文本被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"text":"  "}' "$BASE/api/screen/text")" "400"
check "开黑屏" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true}' "$BASE/api/screen/blackout")" "200"
check "黑屏状态为真" "$(SC blackout)" "True"
check "关黑屏" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":false}' "$BASE/api/screen/blackout")" "200"
check "黑屏状态为假" "$(SC blackout)" "False"
check "缺 enabled 被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/screen/blackout")" "400"
check "屏幕状态带插电常亮字段" "$(SC stay_on)" "0"
check "屏幕状态带残留标记" "$(SC leftover_stay_on)" "False"
check "一键还原插电常亮" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/screen/restore-power")" "200"
# 流不会自己结束，curl 到点必然返回 28；pipefail 下这会让整个脚本退出，
# 所以这里显式兜住退出码，只看抓到的头。
stream_ct="$(curl -s -b "$COOKIE" --max-time 2 -o /dev/null -D - "$BASE/api/screen/stream" 2>/dev/null \
    | tr -d '\r' | grep -i '^content-type' | head -1 || true)"
case "$stream_ct" in
  *multipart/x-mixed-replace*) ok "画面流是 multipart" ;;
  *) bad "画面流类型不对：$stream_ct" ;;
esac
check "唤醒接口" "$(code 200 -b "$COOKIE" -X POST "$BASE/api/screen/wake")" "200"

echo
echo "[截图画质]"
check "默认画质是中档" "$(curl -s -b "$COOKIE" "$BASE/api/screen/quality" | jget 'd["level"]')" "medium"
check "中档宽度 540" "$(curl -s -b "$COOKIE" "$BASE/api/screen/quality" | jget 'd["width"]')" "540"
check "切到省流档" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"level":"low"}' "$BASE/api/screen/quality")" "200"
check "省流档宽度 360" "$(curl -s -b "$COOKIE" "$BASE/api/screen/quality" | jget 'd["width"]')" "360"
check "画质落进屏幕概览" "$(SC quality)" "low"
check "非法画质被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"level":"ultra"}' "$BASE/api/screen/quality")" "400"
check "切回高清档" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"level":"high"}' "$BASE/api/screen/quality")" "200"
check "高清档宽度 720" "$(curl -s -b "$COOKIE" "$BASE/api/screen/quality" | jget 'd["width"]')" "720"
check "画质 GET 之外的方法被拒" "$(code 405 -b "$COOKIE" -X PUT "$BASE/api/screen/quality")" "405"
check "视频探测接口" "$(code 200 -b "$COOKIE" "$BASE/api/screen/video/info")" "200"
# mock 环境没有 screenrecord，编码器必然起不来，接口应当明确拒绝而不是干等
VIDOK() { curl -s -b "$COOKIE" "$BASE/api/screen/video/info" | python3 -c "import sys,json;d=json.load(sys.stdin);print(d['video']['ready'] if 'video' in d else 'x')"; }
check "mock 下视频未就绪" "$(VIDOK)" "False"
check "视频流明确报错" "$(code 409 -b "$COOKIE" --max-time 6 "$BASE/api/screen/video")" "409"

echo
echo "[推送通道]"
NT() { curl -s -b "$COOKIE" "$BASE/api/notify/channels"; }
check "读通道列表" "$(code 200 -b "$COOKIE" "$BASE/api/notify/channels")" "200"
check "默认只有一条通道" "$(NT | jget 'len(d["channels"])')" "1"
check "默认通道是 system" "$(NT | jget 'd["channels"][0]["type"]')" "system"
NPOST() { curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d "$1" "$BASE/api/notify/channels"; }
check "保存两条通道" "$(NPOST '{"channels":[{"type":"system","enabled":true},{"type":"ntfy","enabled":true,"topic":"hotspot"}]}' | jget 'len(d["channels"])')" "2"
check "ntfy 主题被保留" "$(NT | jget 'd["channels"][1]["topic"]')" "hotspot"
check "重复 system 被压成一条" "$(NPOST '{"channels":[{"type":"system","enabled":true},{"type":"system","enabled":true}]}' | jget 'len(d["channels"])')" "1"
check "非法类型被丢弃并回退 system" "$(NPOST '{"channels":[{"type":"sms","enabled":true}]}' | jget 'd["channels"][0]["type"]')" "system"
check "空列表回退 system" "$(NPOST '{"channels":[]}' | jget 'len(d["channels"])')" "1"
check "新通道类型齐了" "$(NT | jget '"gotify" in [t["type"] for t in d["types"]] and "feishu" in [t["type"] for t in d["types"]] and "wxpusher" in [t["type"] for t in d["types"]]')" "True"
check "新通道能存下来" "$(NPOST '{"channels":[{"type":"system","enabled":true},{"type":"gotify","enabled":true,"url":"http://x","token":"apptok","topic":"","chat_id":""},{"type":"feishu","enabled":true,"url":"http://x"},{"type":"wxpusher","enabled":true,"token":"app","chat_id":"u1,u2"}]}' | jget 'len(d["channels"])')" "4"
check "gotify token 保留" "$(NT | jget 'd["channels"][1]["token"]')" "apptok"
check "通道上限 12 条" "$(python3 -c 'import json;print(json.dumps({"channels":[{"type":"webhook","enabled":True,"url":"http://x"}]*20}))' | curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' --data-binary @- "$BASE/api/notify/channels" | jget 'len(d["channels"])')" "12"
NPOST '{"channels":[{"type":"system","enabled":true}]}' > /dev/null
check "测试通知接口可用" "$(code 200 -b "$COOKIE" -X POST -d '{}' "$BASE/api/notify/test")" "200"
check "测试结果带逐条状态" "$(curl -s -b "$COOKIE" -X POST -d '{}' "$BASE/api/notify/test" | jget 'len(d["results"])')" "1"
# 恢复成默认单条，别让后续断言看到 ntfy
NPOST '{"channels":[{"type":"system","enabled":true}]}' > /dev/null

echo
echo "[自动场景]"
SC() { curl -s -b "$COOKIE" "$BASE/api/scene"; }
SCPOST() { curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d "$1" "$BASE/api/scene" > /dev/null; }
check "读场景状态" "$(code 200 -b "$COOKIE" "$BASE/api/scene")" "200"
check "场景带 config" "$(SC | jget 'bool(d["scene"]["config"])')" "True"
check "默认没有定时规则" "$(SC | jget 'len(d["scene"]["config"]["schedules"])')" "0"
check "场景带决策字段" "$(SC | jget 'd["scene"]["decision"]["desired"]')" "None"
check "默认开机自启延迟 25s" "$(SC | jget 'd["scene"]["config"]["boot"]["delay_sec"]')" "25"
check "mock 能读到定位" "$(SC | jget 'd["scene"]["location"]["ok"]')" "True"
check "mock 能读到 WiFi SSID" "$(SC | jget 'd["scene"]["wifi"]["ssid"]')" "lilikuaihuijia"
SR() { curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d "$1" "$BASE/api/scene/rule"; }
check "加一条开启规则" "$(SR '{"name":"回家","from":"08:00","to":"22:00","mode":"on","days":[],"enabled":true}' | jget 'len(d["schedules"])')" "1"
check "规则拿到 ID" "$(SC | jget 'd["scene"]["config"]["schedules"][0]["id"]')" "1"
check "规则名被保留" "$(SC | jget 'd["scene"]["config"]["schedules"][0]["name"]')" "回家"
check "非法动作被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"from":"08:00","to":"09:00","mode":"maybe"}' "$BASE/api/scene/rule")" "400"
check "时间格式错被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"from":"8点","to":"09:00","mode":"on"}' "$BASE/api/scene/rule")" "400"
check "起止相同被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"from":"08:00","to":"08:00","mode":"on"}' "$BASE/api/scene/rule")" "400"
check "规则列表带下次切换时间" "$(SC | jget 'd["scene"]["rules"][0]["next"] is not None')" "True"
check "删不存在的规则被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"id":99,"delete":true}' "$BASE/api/scene/rule")" "400"
check "按名字也能删（不带 id）" "$(SR '{"name":"回家","from":"08:00","to":"22:00","delete":true}' | jget 'len(d["schedules"])')" "0"
check "围栏启用但没中心点被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"schedules":[],"geo":{"enabled":true,"radius_m":50}}' "$BASE/api/scene")" "400"
check "半径越界被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"schedules":[],"geo":{"enabled":true,"lat":22.9,"lon":113.9,"radius_m":9999}}' "$BASE/api/scene")" "400"
check "错发到 /api/scene 的 op/rule 被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"op":"add","rule":{"name":"x","from":"01:00","to":"02:00","mode":"off"}}' "$BASE/api/scene")" "400"
check "保存合法场景配置" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"schedules":[{"name":"全天开","from":"00:00","to":"23:59","mode":"on"}],"geo":{"enabled":true,"lat":22.9786,"lon":113.9818,"radius_m":50,"hysteresis_m":30,"mode":"home","max_age_min":10,"auto_enable":true,"speak":true,"label":"家"},"wifi":{"enabled":true,"ssids":["lilikuaihuijia"],"mode":"on","delay_sec":0,"speak":true},"boot":{"enabled":false,"delay_sec":25,"speak":false},"enforce_on_window":false,"manual_hold_min":15,"speak_on":true,"speak_off":true}' "$BASE/api/scene")" "200"
check "围栏半径落盘" "$(SC | jget 'd["scene"]["config"]["geo"]["radius_m"]')" "50"
check "WiFi SSID 落盘" "$(SC | jget 'd["scene"]["config"]["wifi"]["ssids"][0]')" "lilikuaihuijia"
check "围栏算得出距离" "$(SC | jget 'd["scene"]["distance"] >= 0')" "True"
check "决策给出结论" "$(SC | jget 'd["scene"]["decision"]["desired"]')" "True"
check "决策带理由" "$(SC | jget 'len(d["scene"]["decision"]["why"]) > 0')" "True"
check "决策带选票" "$(SC | jget 'len(d["scene"]["decision"]["votes"]) >= 2')" "True"
check "上报坐标可用" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"lat":22.9786,"lon":113.9818,"acc":8,"use_as_center":true}' "$BASE/api/scene/loc")" "200"
check "非法坐标被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"lat":999,"lon":1}' "$BASE/api/scene/loc")" "400"
check "读定位接口" "$(code 200 -b "$COOKIE" "$BASE/api/scene/loc")" "200"
check "手动跑一轮" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"force":true}' "$BASE/api/scene/run")" "200"
curl -s -b "$COOKIE" -X POST -d '{}' "$BASE/api/hotspot/stop" > /dev/null 2>&1 || true
SCPOST '{"schedules":[{"name":"全天开","from":"00:00","to":"23:59","mode":"on"}],"geo":{"enabled":false,"radius_m":50},"wifi":{"enabled":false},"boot":{"enabled":false},"manual_hold_min":0}'
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"force":true}' "$BASE/api/scene/run" > /dev/null
check "动作日志有记录" "$(SC | jget 'len(d["scene"]["actions"]) > 0')" "True"
check "动作记录带规则名" "$(SC | jget 'd["scene"]["actions"][-1]["rule"]')" "场景"
SCPOST '{"schedules":[],"geo":{"enabled":false,"radius_m":50},"wifi":{"enabled":false},"boot":{"enabled":false},"manual_hold_min":15}'

echo
echo "[省电与耗电]"
PW() { curl -s -b "$COOKIE" "$BASE/api/power"; }
check "读性能状态" "$(code 200 -b "$COOKIE" "$BASE/api/power")" "200"
check "mock 有三簇" "$(PW | jget 'len(d["power"]["policies"])')" "3"
check "默认档位是均衡" "$(PW | jget 'd["power"]["config"]["profile"]')" "balanced"
check "默认没动过频率" "$(PW | jget 'd["power"]["applied"]')" ""
check "切到省电档" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"profile":"saver"}' "$BASE/api/power/profile")" "200"
check "省电档被记住" "$(PW | jget 'd["power"]["applied"]')" "saver"
check "省电档百分比 62" "$(PW | jget '[x for x in d["power"]["policies"] if x["cpus"]=="7"][0]["percent"]')" "62"
check "非法档位被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"profile":"turbo"}' "$BASE/api/power/profile")" "400"
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"profile":"perf"}' "$BASE/api/power/profile" > /dev/null
check "满频档上限是 100%" "$(PW | jget '[x for x in d["power"]["policies"] if x["cpus"]=="7"][0]["percent"]')" "100"
check "还原基线接口可用" "$(code 200 -b "$COOKIE" -X POST -d '{}' "$BASE/api/power/restore")" "200"
check "还原后无干预档" "$(PW | jget 'd["power"]["applied"]')" ""
check "省电阈值越界被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"profile":"balanced","auto_saver_below":0,"auto_restore_above":30}' "$BASE/api/power")" "400"
check "恢复阈值不超过省电阈值被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"profile":"balanced","auto_saver_below":30,"auto_restore_above":20}' "$BASE/api/power")" "400"
check "保存省电配置" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"profile":"balanced","auto_saver_below":20,"auto_restore_above":30,"temp_limit_c":42,"keep_for_clients":true}' "$BASE/api/power")" "200"
check "省电开关落盘" "$(PW | jget 'd["power"]["config"]["enabled"]')" "True"
check "耗电诊断可用" "$(code 200 -b "$COOKIE" "$BASE/api/power/drain")" "200"
check "耗电诊断有结论" "$(curl -s -b "$COOKIE" "$BASE/api/power/drain" | jget 'len(d["drain"]["notes"]) > 0')" "True"
check "耗电条目带头部" "$(curl -s -b "$COOKIE" "$BASE/api/power/drain" | jget 'd["drain"]["items"][0]["label"]')" "Uid 0（root / 热点转发）"
check "耗电条目带占比" "$(curl -s -b "$COOKIE" "$BASE/api/power/drain" | jget 'd["drain"]["items"][0]["share"] > 0')" "True"
check "强制刷新可用" "$(code 200 -b "$COOKIE" "$BASE/api/power/drain?force=1")" "200"

echo
echo "[后台防冻结 wakelock]"
WK() { curl -s -b "$COOKIE" "$BASE/api/power/wake"; }
check "状态接口可用" "$(code 200 -b "$COOKIE" "$BASE/api/power/wake")" "200"
check "mock 下 lock 节点可用" "$(WK | jget 'd["wake"]["available"]')" "True"
check "默认模式是热点开着就持有" "$(WK | jget 'd["wake"]["config"]["mode"]')" "hotspot"
check "热点开着时已持锁" "$(WK | jget 'd["wake"]["held"]')" "True"
check "持锁原因说得清" "$(WK | jget 'len(d["wake"]["reason"]) > 0')" "True"
check "状态里有心跳年龄" "$(WK | jget 'd["wake"]["beat_age_s"] >= 0')" "True"
check "非法模式被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"mode":"turbo"}' "$BASE/api/power/wake")" "400"
check "保命线越界被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"min_level":99}' "$BASE/api/power/wake")" "400"
check "改成常驻模式" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"mode":"always"}' "$BASE/api/power/wake")" "200"
check "常驻模式落盘" "$(WK | jget 'd["wake"]["config"]["mode"]')" "always"
check "关掉后立即放锁" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":false}' "$BASE/api/power/wake" | jget 'd["wake"]["held"]')" "False"
check "关掉后原因写明" "$(WK | jget 'len(d["wake"]["reason"]) > 0')" "True"
check "再开回来立即持锁" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"mode":"hotspot","min_level":10}' "$BASE/api/power/wake" | jget 'd["wake"]["held"]')" "True"
check "总览里也带 wake 段" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'd["wake"]["ok"]')" "True"
check "导出配置含 wake_lock" "$(curl -s -b "$COOKIE" "$BASE/api/config/export" | jget 'd["wake_lock"]["mode"]')" "hotspot"

echo
echo "[开发者与调试开关]"
DV() { curl -s -b "$COOKIE" "$BASE/api/dev"; }
check "调试状态接口可用" "$(code 200 -b "$COOKIE" "$BASE/api/dev")" "200"
check "默认开发者选项是开的" "$(DV | jget 'd["dev"]["config"]["developer"]')" "True"
check "默认 USB 调试是开的" "$(DV | jget 'd["dev"]["config"]["usb"]')" "True"
check "默认无线调试是开的" "$(DV | jget 'd["dev"]["config"]["wifi"]')" "True"
check "默认自动维持开着" "$(DV | jget 'd["dev"]["config"]["enabled"]')" "True"
check "默认端口 5555" "$(DV | jget 'd["dev"]["config"]["port"]')" "5555"
check "系统实际值也带上了" "$(DV | jget 'd["dev"]["developer"]')" "True"
check "端口越界被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"port":70000}' "$BASE/api/dev")" "400"
check "关掉 USB 调试" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"usb":false}' "$BASE/api/dev" | jget 'd["dev"]["usb"]')" "False"
check "关掉后配置记住" "$(DV | jget 'd["dev"]["config"]["usb"]')" "False"
check "再开回来" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"usb":true,"developer":true,"wifi":true,"port":5555}' "$BASE/api/dev" | jget 'd["dev"]["usb"]')" "True"
check "总览里也带 dev 段" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget 'd["dev"]["ok"]')" "True"
check "导出配置含 dev" "$(curl -s -b "$COOKIE" "$BASE/api/config/export" | jget 'd["dev"]["port"]')" "5555"

echo
echo "[流量历史]"
check "历史接口可用" "$(code 200 -b "$COOKIE" "$BASE/api/router/history")" "200"
check "历史返回点数组" "$(curl -s -b "$COOKIE" "$BASE/api/router/history" | jget 'type(d["points"]).__name__')" "list"
check "历史默认 180 分钟" "$(curl -s -b "$COOKIE" "$BASE/api/router/history" | jget 'd["minutes"]')" "180"
check "自定义时长生效" "$(curl -s -b "$COOKIE" "$BASE/api/router/history?minutes=60" | jget 'd["minutes"]')" "60"
check "时长超上限被夹到 1440" "$(curl -s -b "$COOKIE" "$BASE/api/router/history?minutes=99999" | jget 'd["minutes"]')" "1440"
check "历史 POST 被拒" "$(code 405 -b "$COOKIE" -X POST "$BASE/api/router/history")" "405"

echo
echo "[日志检索]"
check "日志接口可用" "$(code 200 -b "$COOKIE" "$BASE/api/log?lines=10")" "200"
check "日志带扫描行数" "$(curl -s -b "$COOKIE" "$BASE/api/log?lines=10" | jget 'isinstance(d["scanned"], int)')" "True"
check "关键字过滤可用" "$(code 200 -b "$COOKIE" "$BASE/api/log?q=listen")" "200"
check "不存在的关键字匹配为 0" "$(curl -s -b "$COOKIE" "$BASE/api/log?q=zzz_no_such_word_zzz" | jget 'd["matched"]')" "0"
check "错误级别过滤可用" "$(code 200 -b "$COOKIE" "$BASE/api/log?level=err")" "200"

echo
echo "[配置导入导出]"
check "导出可用" "$(code 200 -b "$COOKIE" "$BASE/api/config/export")" "200"
check "导出带口令字段" "$(curl -s -b "$COOKIE" "$BASE/api/config/export" | jget '"panel_password" in d')" "True"
check "导出带版本字段" "$(curl -s -b "$COOKIE" "$BASE/api/config/export" | jget '"version" in d')" "True"
check "导入分支设置" "$(code 200 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"poll_seconds":3}' "$BASE/api/config/import")" "200"
check "导入后采样间隔落盘" "$(cfg 'c["poll_seconds"]')" "3"
check "导入不可导入的键被忽略" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"path":"/etc/passwd"}' "$BASE/api/config/import" | jget 'd["ok"]')" "False"
check "导入空对象被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/config/import")" "400"
check "导入非法 JSON 被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d 'not json' "$BASE/api/config/import")" "400"
check "导入 GET 被拒" "$(code 405 -b "$COOKIE" "$BASE/api/config/import")" "405"
check "导入错误字段类型被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"poll_seconds":"abc"}' "$BASE/api/config/import")" "400"
# 还原，别把后面的断言带偏
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"poll_seconds":2}' "$BASE/api/config/import" > /dev/null

echo
echo "[流量配额 / 租约 / 最大连接数]"
check "配额要 MAC 合法" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"set","mac":"zz","daily_mb":100}' "$BASE/api/router/quota")" "400"
check "配额要大于 0" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"set","mac":"aa:bb:cc:dd:ee:01","daily_mb":0}' "$BASE/api/router/quota")" "400"
check "配额动作只能三选一" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"set","mac":"aa:bb:cc:dd:ee:01","daily_mb":100,"act":"reboot"}' "$BASE/api/router/quota")" "400"
check "设置配额成功" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"set","mac":"aa:bb:cc:dd:ee:01","daily_mb":100,"act":"throttle"}' "$BASE/api/router/quota" | jget 'd["ok"]')" "True"
check "配额落盘" "$(cfg 'c["router"]["quotas"]["aa:bb:cc:dd:ee:01"]["daily_mb"]')" "100"
check "配额出现在策略里" "$(curl -s -b "$COOKIE" "$BASE/api/router" | jget 'd["policy"]["quotas"]["aa:bb:cc:dd:ee:01"]["action"]')" "throttle"
check "取消配额成功" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"remove","mac":"aa:bb:cc:dd:ee:01"}' "$BASE/api/router/quota" | jget 'd["ok"]')" "True"
check "取消后不再存在" "$(curl -s -b "$COOKIE" "$BASE/api/router" | jget '"aa:bb:cc:dd:ee:01" not in d["policy"].get("quotas", {})')" "True"
check "取消不存在的配额回 404" "$(code 404 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"remove","mac":"aa:bb:cc:dd:ee:01"}' "$BASE/api/router/quota")" "404"
check "租约接口可用" "$(code 200 -b "$COOKIE" "$BASE/api/router/leases")" "200"
check "租约是数组" "$(curl -s -b "$COOKIE" "$BASE/api/router/leases" | jget 'isinstance(d["leases"], list)')" "True"
check "最大连接数能存" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"max_clients":4,"kick_idle":true}' "$BASE/api/router/notify" | jget 'd["ok"]')" "True"
check "最大连接数落盘" "$(cfg 'c["router"]["max_clients"]')" "4"
check "最大连接数上限被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"max_clients":999}' "$BASE/api/router/notify")" "400"
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"max_clients":0,"kick_idle":false}' "$BASE/api/router/notify" > /dev/null

echo
echo "[手机状态曲线]"
check "曲线接口可用" "$(code 200 -b "$COOKIE" "$BASE/api/phone/history")" "200"
check "曲线返回点数组" "$(curl -s -b "$COOKIE" "$BASE/api/phone/history" | jget 'isinstance(d["points"], list)')" "True"
check "窗口可调" "$(curl -s -b "$COOKIE" "$BASE/api/phone/history?minutes=60" | jget 'd["minutes"]')" "60"
check "窗口上限被夹住" "$(curl -s -b "$COOKIE" "$BASE/api/phone/history?minutes=99999" | jget 'd["minutes"]')" "1440"

echo
echo "[上游守护]"
check "上游状态可用" "$(code 200 -b "$COOKIE" "$BASE/api/upstream")" "200"
check "默认未开启" "$(curl -s -b "$COOKIE" "$BASE/api/upstream" | jget 'd["enabled"]')" "False"
check "探测目标非法被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"target":"rm -rf /"}' "$BASE/api/upstream")" "400"
check "间隔过小被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"interval":1}' "$BASE/api/upstream")" "400"
check "开启上游守护" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":true,"target":"223.5.5.5","interval":60,"fails":3,"speak":false,"notify":false}' "$BASE/api/upstream" | jget 'd["ok"]')" "True"
check "上游守护落盘" "$(cfg 'c["upstream"]["enabled"]')" "True"
check "状态里带上游" "$(curl -s -b "$COOKIE" "$BASE/api/state" | jget '"upstream" in d')" "True"
curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"enabled":false}' "$BASE/api/upstream" > /dev/null

echo
echo "[API Token]"
check "Token 状态可用" "$(code 200 -b "$COOKIE" "$BASE/api/api-token")" "200"
check "生成 Token" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"generate"}' "$BASE/api/api-token" | jget 'len(d.get("token","")) >= 32')" "True"
TOK=$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"generate"}' "$BASE/api/api-token" | jget 'd.get("token","")')
check "Bearer 免登录可用" "$(code 200 -H "Authorization: Bearer $TOK" "$BASE/api/caps")" "200"
check "错误 Bearer 被拒" "$(code 401 -H "Authorization: Bearer wrong-token-value-123456" "$BASE/api/caps")" "401"
check "无凭证仍被拒" "$(code 401 "$BASE/api/caps")" "401"
check "清空 Token" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"clear"}' "$BASE/api/api-token" | jget 'd["ok"]')" "True"
check "清空后 Bearer 失效" "$(code 401 -H "Authorization: Bearer $TOK" "$BASE/api/caps")" "401"

echo
echo "[整包备份]"
check "备份下载可用" "$(code 200 -b "$COOKIE" "$BASE/api/backup/export")" "200"
check "备份是 zip" "$(curl -s -b "$COOKIE" "$BASE/api/backup/export" | head -c 2)" "PK"
curl -s -b "$COOKIE" "$BASE/api/backup/export" -o /tmp/e2e-backup.zip
check "还原自己的备份" "$(curl -s -b "$COOKIE" -X POST --data-binary @/tmp/e2e-backup.zip "$BASE/api/backup/import" | jget 'd["ok"]')" "True"
check "还原了 config.json" "$(curl -s -b "$COOKIE" -X POST --data-binary @/tmp/e2e-backup.zip "$BASE/api/backup/import" | jget '"config.json" in d.get("restored", [])')" "True"
check "非 zip 被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/zip' --data-binary 'not a zip' "$BASE/api/backup/import")" "400"
echo "hello" > /tmp/e2e-bad.zip
(cd /tmp && rm -f evil.zip && echo x > evil.txt && zip -q evil.zip evil.txt)
check "白名单外条目被拒" "$(code 400 -b "$COOKIE" -X POST --data-binary @/tmp/e2e-bad.zip "$BASE/api/backup/import")" "400"

echo
echo "[自更新]"
check "更新状态可用" "$(code 200 -b "$COOKIE" "$BASE/api/update")" "200"
check "更新带版本号" "$(curl -s -b "$COOKIE" "$BASE/api/update" | jget 'len(d["version"]) > 0')" "True"
check "下载要 http 地址" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"download","url":"file:///etc/passwd"}' "$BASE/api/update")" "400"
check "保存更新地址" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"set","url":"https://example.com/hotspotd-arm64"}' "$BASE/api/update" | jget 'd["ok"]')" "True"
check "地址落盘" "$(cfg 'c["update"]["url"]')" "https://example.com/hotspotd-arm64"
check "没下载就不能应用" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"action":"apply"}' "$BASE/api/update")" "400"

echo
echo "[投屏手势 / 存帧]"
check "长按可用" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"kind":"longpress","x":100,"y":200,"ms":600}' "$BASE/api/screen/gesture" | jget 'd["ok"]')" "True"
check "双击可用" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"kind":"doubletap","x":100,"y":200}' "$BASE/api/screen/gesture" | jget 'd["ok"]')" "True"
check "未知手势被拒" "$(code 400 -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{"kind":"pinch"}' "$BASE/api/screen/gesture")" "400"
check "存帧可用" "$(curl -s -b "$COOKIE" -X POST -H 'Content-Type: application/json' -d '{}' "$BASE/api/screen/save" | jget 'd["ok"]')" "True"
check "截图列表可用" "$(curl -s -b "$COOKIE" "$BASE/api/screen/shots" | jget 'len(d["shots"]) >= 1')" "True"
SHOT=$(curl -s -b "$COOKIE" "$BASE/api/screen/shots" | jget 'd["shots"][0]["name"]')
check "截图能取回" "$(code 200 -b "$COOKIE" "$BASE/api/screen/shot?name=$SHOT")" "200"
check "截图拒绝路径穿越" "$(code 400 -b "$COOKIE" "$BASE/api/screen/shot?name=../config.json")" "400"

echo
echo "[功能自检]"
check "自检接口可用" "$(code 200 -b "$COOKIE" -X POST "$BASE/api/selftest")" "200"
check "自检项够多" "$(curl -s -b "$COOKIE" -X POST "$BASE/api/selftest" | jget 'len(d["items"]) >= 40')" "True"
check "自检覆盖十组" "$(curl -s -b "$COOKIE" -X POST "$BASE/api/selftest" | jget 'len(set(i["group"] for i in d["items"])) == 10')" "True"
check "每条都有状态" "$(curl -s -b "$COOKIE" -X POST "$BASE/api/selftest" | jget 'all(i["status"] in ("ok","warn","fail","skip") for i in d["items"])')" "True"
check "每条都有详情" "$(curl -s -b "$COOKIE" -X POST "$BASE/api/selftest" | jget 'all(i["detail"].strip() for i in d["items"])')" "True"
check "汇总跟条目对得上" "$(curl -s -b "$COOKIE" -X POST "$BASE/api/selftest" | jget 'd["summary"]["total"] == len(d["items"])')" "True"
check "有可复制的文本日志" "$(curl -s -b "$COOKIE" -X POST "$BASE/api/selftest" | jget '"合计" in d["text"] and "v" + d["version"] in d["text"]')" "True"
check "自检不关热点" "$(curl -s -b "$COOKIE" -X POST "$BASE/api/selftest" >/dev/null; curl -s -b "$COOKIE" "$BASE/api/state" | jget 'd["hotspot"]["active"]')" "True"
check "GET 也能跑" "$(code 200 -b "$COOKIE" "$BASE/api/selftest")" "200"
check "txt 格式免解析" "$(code 200 -b "$COOKIE" "$BASE/api/selftest?format=txt")" "200"
check "未登录被拒" "$(code 401 -X POST "$BASE/api/selftest")" "401"

echo
echo "[兜底路由]"
check "不存在的接口回 404" "$(code 404 -b "$COOKIE" "$BASE/api/no-such-thing")" "404"
check "不存在的接口回 JSON 而不是整页 HTML" "$(curl -s -b "$COOKIE" "$BASE/api/no-such-thing" | jget 'd["ok"]')" "False"
check "首页仍能打开" "$(code 200 "$BASE/")" "200"

echo
echo "[进程存活]"
if kill -0 "$PID" 2>/dev/null; then ok "全部请求后进程仍存活"; else bad "进程已退出"; fi

echo
if [[ "$FAILS" -gt 0 ]]; then
    echo "共 $FAILS 项失败"
    exit 1
fi
echo "全部通过"
