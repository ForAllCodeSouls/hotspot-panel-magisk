#!/usr/bin/env bash
# 在没有手机的情况下验证"限速 / 封禁"这套规则到底生不生效。
#
# 做法：起一对网络命名空间（ap / cl），用 veth 连起来，cl 侧网卡地址写成
# 模块里用的那套 MAC，然后在 ap 侧下与模块一模一样的 tc / iptables 规则，
# 用真实流量测实际速率与实际丢包。
#
# 需要 root（CI 用 sudo）+ CAP_NET_ADMIN，内核要有 sch_htb / sch_ingress /
# cls_u32 / cls_flower / xt_mac。
#
# 用法：sudo ./scripts/netns-rules.sh
# 环境变量：DOWN_KBIT / UP_KBIT 可调（默认各 8000，约 1MB/s）

set -euo pipefail

DOWN_KBIT=${DOWN_KBIT:-8000}
UP_KBIT=${UP_KBIT:-8000}
FILE_MB=${FILE_MB:-2}

AP=hp-ap
CL=hp-cl
AP_IF=hp0
CL_IF=hp1
AP_IP=10.66.0.1
CL_IP=10.66.0.2
CL_MAC=02:11:22:33:44:55
HTTP_PORT=8099
SINK_PORT=8110
HTTP_PID=""
SINK_PID=""

cleanup() {
    for p in "$HTTP_PID" "$SINK_PID"; do
        if [[ -n "$p" ]]; then
            kill "$p" 2>/dev/null || true
        fi
    done
    ip netns del "$AP" >/dev/null 2>&1 || true
    ip netns del "$CL" >/dev/null 2>&1 || true
    rm -f /tmp/hp-rule-test.bin
}
trap cleanup EXIT

# ---------- 能力预检 ----------
if ! ip netns add "$AP" 2>/dev/null; then
    echo "SKIP：当前环境没有 CAP_NET_ADMIN（受限容器里常见），规则实测只能在 CI 或真机上跑"
    exit 0
fi
ip netns del "$AP"

MISSING=""
for m in sch_htb sch_ingress cls_u32 cls_flower xt_mac; do
    if ! modprobe "$m" 2>/dev/null; then
        if [[ ! -d "/sys/module/$m" ]]; then MISSING="$MISSING $m"; fi
    fi
done
if [[ -n "$MISSING" ]]; then
    echo "SKIP：内核缺模块$MISSING，本机内核无法测这类规则"
    exit 0
fi
command -v tc >/dev/null || { echo "SKIP：没有 tc"; exit 0; }
command -v iptables >/dev/null || { echo "SKIP：没有 iptables"; exit 0; }
command -v curl >/dev/null || { echo "SKIP：没有 curl"; exit 0; }

FAILS=0
ok()  { printf '  \033[32mPASS\033[0m %s\n' "$1"; }
bad() { printf '  \033[31mFAIL\033[0m %s\n' "$1"; FAILS=$((FAILS + 1)); }

# 速率断言：$1 说明，$2 实测字节/秒，$3 目标 kbit
expect_rate() {
    local label=$1 got=$2 kbit=$3
    local want=$((kbit * 1000 / 8))
    local low=$((want * 3 / 10))     # 允许 30%~110%，police 丢包会让 TCP 低于理论值
    local high=$((want * 11 / 10))
    local human=$((got / 1024))
    if [[ "$got" -ge "$low" && "$got" -le "$high" ]]; then
        ok "$label：实测 ${human}KB/s，目标 $((want / 1024))KB/s"
    else
        bad "$label：实测 ${human}KB/s，目标 $((want / 1024))KB/s（${kbit}kbit）"
    fi
}

echo "搭建 netns 环境：$AP / $CL（veth 对，cl 侧 MAC $CL_MAC）"
ip netns add "$AP"
ip netns add "$CL"
ip link add "$AP_IF" type veth peer name "$CL_IF"
ip link set "$AP_IF" netns "$AP"
ip link set "$CL_IF" netns "$CL"

ip -n "$AP" link set lo up
ip -n "$CL" link set lo up
ip -n "$AP" link set "$AP_IF" up
ip -n "$CL" link set "$CL_IF" up
ip -n "$CL" link set "$CL_IF" address "$CL_MAC"
ip -n "$AP" addr add "$AP_IP/24" dev "$AP_IF"
ip -n "$CL" addr add "$CL_IP/24" dev "$CL_IF"

if ! ip netns exec "$CL" ping -c 2 -W 2 "$AP_IP" >/dev/null 2>&1; then
    echo "FAIL：两个命名空间之间不通，后面的测试没有意义"
    exit 1
fi

dd if=/dev/urandom of=/tmp/hp-rule-test.bin bs=1M count="$FILE_MB" status=none

# AP 侧起 HTTP 服务（下行测试的服务器）
ip netns exec "$AP" python3 -m http.server "$HTTP_PORT" --bind "$AP_IP" --directory /tmp \
    >/tmp/hp-rule-http.log 2>&1 &
HTTP_PID=$!
sleep 1

download() {
    ip netns exec "$CL" curl -s -o /dev/null -w '%{speed_download}' \
        --max-time 60 "http://$AP_IP:$HTTP_PORT/hp-rule-test.bin"
}

echo
echo "[基线] 没有任何规则时的速率"
BASE=$(download)
BASE=${BASE%.*}
echo "  基线 $((BASE / 1024))KB/s"

echo
echo "[下行] htb + u32 + police，目标 ${DOWN_KBIT}kbit"
ip netns exec "$AP" tc qdisc add dev "$AP_IF" root handle 1: htb default 30
ip netns exec "$AP" tc class add dev "$AP_IF" parent 1: classid 1:1 htb rate 1000mbit
ip netns exec "$AP" tc class add dev "$AP_IF" parent 1:1 classid 1:30 htb rate 1000mbit ceil 1000mbit
if ip netns exec "$AP" tc filter add dev "$AP_IF" parent 1: protocol ip \
    u32 match ip dst "$CL_IP"/32 police rate "${DOWN_KBIT}kbit" burst 32k drop 2>/tmp/hp-tc.err; then
    ok "u32 police 规则被内核接受"
else
    bad "u32 police 规则添加失败：$(head -1 /tmp/hp-tc.err)"
fi
DOWN=$(download)
DOWN=${DOWN%.*}
expect_rate "下行限速" "$DOWN" "$DOWN_KBIT"

echo
echo "[下行] 改限速值后规则应重建（模拟面板改数值）"
ip netns exec "$AP" tc filter replace dev "$AP_IF" parent 1: protocol ip \
    u32 match ip dst "$CL_IP"/32 police rate "16000kbit" burst 32k drop
DOWN2=$(download)
DOWN2=${DOWN2%.*}
if [[ "$DOWN2" -gt "$DOWN" ]]; then
    ok "改成 16000kbit 后速率上升（$((DOWN / 1024))KB/s -> $((DOWN2 / 1024))KB/s）"
else
    bad "改限速值没有生效（$((DOWN / 1024))KB/s -> $((DOWN2 / 1024))KB/s）"
fi

echo
echo "[上行] ingress + flower src_mac + police，目标 ${UP_KBIT}kbit"
if ip netns exec "$AP" tc qdisc add dev "$AP_IF" handle ffff: ingress 2>/tmp/hp-tc2.err; then
    ok "ingress qdisc 已挂上"
else
    bad "ingress qdisc 挂不上：$(head -1 /tmp/hp-tc2.err)"
fi
if ip netns exec "$AP" tc filter add dev "$AP_IF" parent ffff: protocol ip \
    flower src_mac "$CL_MAC" action police rate "${UP_KBIT}kbit" burst 32k drop 2>/tmp/hp-tc3.err; then
    ok "flower src_mac police 规则被内核接受"
else
    bad "flower 规则添加失败：$(head -1 /tmp/hp-tc3.err)"
fi

# AP 侧做 sink，CL 侧发数据，测 CL 的上行实际速率
ip netns exec "$AP" python3 - "$AP_IP" "$SINK_PORT" <<'PY' >/tmp/hp-sink.log 2>&1 &
import socket, sys
host, port = sys.argv[1], int(sys.argv[2])
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind((host, port))
s.listen(1)
s.settimeout(60)
try:
    conn, _ = s.accept()
    conn.settimeout(60)
    total = 0
    while True:
        buf = conn.recv(65536)
        if not buf:
            break
        total += len(buf)
    print(total)
except Exception as e:
    print("ERR", e)
PY
SINK_PID=$!
sleep 1

UP_START=$(date +%s%N)
ip netns exec "$CL" python3 - "$AP_IP" "$SINK_PORT" "$FILE_MB" <<'PY' >/tmp/hp-up.log 2>&1
import socket, sys
host, port, mb = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
s = socket.socket()
s.settimeout(60)
s.connect((host, port))
chunk = b"x" * 65536
sent = 0
total = mb * 1024 * 1024
while sent < total:
    s.sendall(chunk)
    sent += len(chunk)
s.close()
PY
UP_END=$(date +%s%N)
wait "$SINK_PID" 2>/dev/null || true
UP_SEC=$(( (UP_END - UP_START) / 1000000 ))   # 毫秒
if [[ "$UP_SEC" -le 0 ]]; then UP_SEC=1; fi
UP_BPS=$(( FILE_MB * 1024 * 1024 * 1000 / UP_SEC ))
expect_rate "上行限速" "$UP_BPS" "$UP_KBIT"

echo
echo "[封禁] iptables -m mac --mac-source -j DROP"
ip netns exec "$AP" iptables -t filter -N HOTSPOT_BLOCK 2>/dev/null || true
ip netns exec "$AP" iptables -t filter -I INPUT 1 -j HOTSPOT_BLOCK
if ip netns exec "$AP" iptables -t filter -A HOTSPOT_BLOCK \
    -i "$AP_IF" -m mac --mac-source "$CL_MAC" -j DROP 2>/tmp/hp-ipt.err; then
    ok "mac 匹配规则被内核接受（xt_mac 可用）"
else
    bad "mac 匹配不可用：$(head -1 /tmp/hp-ipt.err)"
fi

LOSS=$(ip netns exec "$CL" ping -c 10 -i 0.2 -W 2 "$AP_IP" 2>/dev/null | sed -n 's/.*([0-9]*%.*packet loss).*/\1/p' | tr -dc '0-9')
if [[ "${LOSS:-0}" -ge 90 ]]; then
    ok "封禁后丢包 ${LOSS}%"
else
    bad "封禁后丢包只有 ${LOSS:-0}%"
fi

ip netns exec "$AP" iptables -t filter -D HOTSPOT_BLOCK \
    -i "$AP_IF" -m mac --mac-source "$CL_MAC" -j DROP
LOSS2=$(ip netns exec "$CL" ping -c 10 -i 0.2 -W 2 "$AP_IP" 2>/dev/null | sed -n 's/.*([0-9]*%.*packet loss).*/\1/p' | tr -dc '0-9')
if [[ "${LOSS2:-100}" -le 10 ]]; then
    ok "解封后恢复连通（丢包 ${LOSS2:-0}%）"
else
    bad "解封后仍不通（丢包 ${LOSS2:-100}%）"
fi

echo
if [[ "$FAILS" -gt 0 ]]; then
    echo "共 $FAILS 项失败"
    exit 1
fi
echo "全部通过"
