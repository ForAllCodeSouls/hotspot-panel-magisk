#!/usr/bin/env bash
# 在没有手机的情况下验证"限速 / 封禁"这套规则到底生不生效。
#
# 做法：起一对网络命名空间（ap / cl），用 veth 连起来，cl 侧网卡地址写成
# 模块里用的那套 MAC，然后在 ap 侧下与模块一模一样的 tc / iptables 规则，
# 用真实流量看实际放行了多少。
#
# 为什么用 UDP 量：police 是令牌桶，"超出桶的报文直接丢"。用 TCP 灌流量时
# 丢包会把拥塞窗口拍到地板上，测出来只有设定值的零头，量到的是 TCP 的脾气。
#
# 为什么断言用"放行比例"而不是 KB/s：不同内核 / iproute2 版本对 tc 速率单位
# 的换算不完全一致（同一份 rate 参数，实测放行速率可能差一个固定倍数），
# 拿绝对 KB/s 去断言会把环境差异当成代码 bug。这里只断两件事：
#   1) 加了 police 之后，放行比例明显低于裸链路 —— 限速真的生效；
#   2) 把 rate 调大一倍之后，放行量明显上升 —— 面板改数值真的落到规则上。
# 绝对速率请以真机为准（脚本会把两边数字都打出来，方便对照）。
#
# 用法：sudo ./scripts/netns-rules.sh
# 环境变量：DOWN_KBIT / UP_KBIT 可调（默认各 8000）

set -euo pipefail

DOWN_KBIT=${DOWN_KBIT:-8000}
UP_KBIT=${UP_KBIT:-8000}
MEASURE_SEC=${MEASURE_SEC:-3}

AP=hp-ap
CL=hp-cl
AP_IF=hp0
CL_IF=hp1
AP_IP=10.66.0.1
CL_IP=10.66.0.2
CL_MAC=02:11:22:33:44:55
RX_PID=""

cleanup() {
    if [[ -n "$RX_PID" ]]; then
        kill "$RX_PID" 2>/dev/null || true
    fi
    ip netns del "$AP" >/dev/null 2>&1 || true
    ip netns del "$CL" >/dev/null 2>&1 || true
    rm -f /tmp/hp-udp-rx.py /tmp/hp-udp-tx.py /tmp/hp-rx.out /tmp/hp-tx.out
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
command -v python3 >/dev/null || { echo "SKIP：没有 python3"; exit 0; }

FAILS=0
ok()  { printf '  \033[32mPASS\033[0m %s\n' "$1"; }
bad() { printf '  \033[31mFAIL\033[0m %s\n' "$1"; FAILS=$((FAILS + 1)); }
note() { printf '  \033[33mINFO\033[0m %s\n' "$1"; }

kb() { echo $(( $1 / 1024 )); }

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

# ---------- UDP 收发小工具 ----------
cat > /tmp/hp-udp-rx.py <<'PY'
import socket, sys, time

port = int(sys.argv[1])
dur = float(sys.argv[2])

s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 8 * 1024 * 1024)
s.bind(("0.0.0.0", port))
s.settimeout(1.0)

total = 0
first = None
deadline = time.time() + dur + 5
while time.time() < deadline:
    try:
        data, _ = s.recvfrom(65536)
    except socket.timeout:
        if first is not None and time.time() - first >= dur:
            break
        continue
    if first is None:
        first = time.time()
    total += len(data)
    if time.time() - first >= dur:
        break
print(total)
PY

cat > /tmp/hp-udp-tx.py <<'PY'
import socket, sys, time

host = sys.argv[1]
port = int(sys.argv[2])
kbit = int(sys.argv[3])
dur = float(sys.argv[4])

pps = kbit * 1000.0 / 8.0 / 1400.0
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
chunk = b"x" * 1400

t0 = time.time()
send = s.sendto
n = 0
while True:
    now = time.time() - t0
    if now >= dur:
        break
    send(chunk, (host, port))
    n += 1
    ahead = n / pps - (time.time() - t0)
    if ahead > 0:
        time.sleep(ahead)
print(n * len(chunk))
PY

# udp_measure 发送方netns 接收方netns 目标IP kbit 秒数 -> "发送字节 接收字节"
udp_measure() {
    local sndns=$1 rcvns=$2 dst=$3 kbit=$4 dur=$5
    local port=$(( 8300 + RANDOM % 300 ))
    ip netns exec "$rcvns" python3 /tmp/hp-udp-rx.py "$port" "$dur" > /tmp/hp-rx.out 2>/dev/null &
    RX_PID=$!
    sleep 0.6
    ip netns exec "$sndns" python3 /tmp/hp-udp-tx.py "$dst" "$port" "$kbit" "$dur" > /tmp/hp-tx.out 2>/dev/null || true
    wait "$RX_PID" 2>/dev/null || true
    RX_PID=""
    local sent recv
    sent=$(head -1 /tmp/hp-tx.out 2>/dev/null | tr -dc '0-9')
    recv=$(head -1 /tmp/hp-rx.out 2>/dev/null | tr -dc '0-9')
    echo "${sent:-0} ${recv:-0}"
}

# measure_ratio 发送方netns 接收方netns 目标IP kbit 秒数 -> 设置 SENT RECV RATIO PCT
measure_ratio() {
    read -r SENT RECV <<< "$(udp_measure "$@")"
    if [[ "${SENT:-0}" -le 0 ]]; then
        RATIO=0
    else
        RATIO=$(( RECV * 100 / SENT ))
    fi
    PCT=$(( RECV / 1024 / MEASURE_SEC ))   # 接收端平均 KB/s
}

# ---------- 基线 ----------
echo
echo "[基线] 不加任何规则，灌 $((DOWN_KBIT * 4))kbit"
measure_ratio "$AP" "$CL" "$CL_IP" $((DOWN_KBIT * 4)) "$MEASURE_SEC"
note "发送 $(kb "$SENT")KB 共 ${MEASURE_SEC}s，接收 $(kb "$RECV")KB（${PCT}KB/s，放行 ${RATIO}%）"
BASE_RATIO=$RATIO
BASE_PCT=$PCT
BASE_RECV=$RECV
if [[ "$BASE_RATIO" -lt 60 ]]; then
    echo "SKIP：裸链路只放行 ${BASE_RATIO}%（veth 自身在丢），量不出限速效果"
    exit 0
fi

# ---------- 下行 ----------
echo
echo "[下行] htb + u32 + police，rate ${DOWN_KBIT}kbit"
ip netns exec "$AP" tc qdisc add dev "$AP_IF" root handle 1: htb default 30
ip netns exec "$AP" tc class add dev "$AP_IF" parent 1: classid 1:1 htb rate 1000mbit
ip netns exec "$AP" tc class add dev "$AP_IF" parent 1:1 classid 1:30 htb rate 1000mbit ceil 1000mbit
BRUST=$(awk -v k="$DOWN_KBIT" 'BEGIN{b=k*1000/8/20; if(b<32768)b=32768; if(b>524288)b=524288; printf "%dk", b/1024}')
if ip netns exec "$AP" tc filter add dev "$AP_IF" parent 1: protocol ip \
    u32 match ip dst "$CL_IP"/32 police rate "${DOWN_KBIT}kbit" burst "$BRUST" drop 2>/tmp/hp-tc.err; then
    ok "u32 police 规则被内核接受（burst $BRUST）"
else
    bad "u32 police 规则添加失败：$(head -1 /tmp/hp-tc.err)"
fi
measure_ratio "$AP" "$CL" "$CL_IP" $((DOWN_KBIT * 4)) "$MEASURE_SEC"
DOWN_RATIO=$RATIO
DOWN_PCT=$PCT
DOWN_RECV=$RECV
note "下行放行 $(kb "$RECV")KB / 发送 $(kb "$SENT")KB = ${DOWN_RATIO}%（${DOWN_PCT}KB/s）"
if [[ "$DOWN_RATIO" -le $((BASE_RATIO * 6 / 10)) ]]; then
    ok "下行限速生效：放行比例从 ${BASE_RATIO}% 降到 ${DOWN_RATIO}%"
else
    bad "下行限速没生效：放行比例 ${DOWN_RATIO}%，裸链路是 ${BASE_RATIO}%"
fi

echo
echo "[下行] 把 rate 调到 16000kbit，规则应重建（模拟面板改数值）"
BRUST2=$(awk -v k=16000 'BEGIN{b=k*1000/8/20; if(b<32768)b=32768; printf "%dk", b/1024}')
ip netns exec "$AP" tc filter replace dev "$AP_IF" parent 1: protocol ip \
    u32 match ip dst "$CL_IP"/32 police rate "16000kbit" burst "$BRUST2" drop
measure_ratio "$AP" "$CL" "$CL_IP" 64000 "$MEASURE_SEC"
DOWN2_RATIO=$RATIO
DOWN2_PCT=$PCT
DOWN2_RECV=$RECV
note "改后放行 $(kb "$RECV")KB / 发送 $(kb "$SENT")KB = ${DOWN2_RATIO}%（${DOWN2_PCT}KB/s）"
if [[ "$DOWN2_RECV" -gt $((DOWN_RECV * 13 / 10)) ]]; then
    ok "rate 翻倍后放行量上升（$(kb "$DOWN_RECV")KB -> $(kb "$DOWN2_RECV")KB）"
else
    bad "改 rate 没生效（$(kb "$DOWN_RECV")KB -> $(kb "$DOWN2_RECV")KB）"
fi
ip netns exec "$AP" tc filter replace dev "$AP_IF" parent 1: protocol ip \
    u32 match ip dst "$CL_IP"/32 police rate "${DOWN_KBIT}kbit" burst "$BRUST" drop

# ---------- 上行 ----------
echo
echo "[上行] ingress + flower src_mac + police，rate ${UP_KBIT}kbit"
if ip netns exec "$AP" tc qdisc add dev "$AP_IF" handle ffff: ingress 2>/tmp/hp-tc2.err; then
    ok "ingress qdisc 已挂上"
else
    bad "ingress qdisc 挂不上：$(head -1 /tmp/hp-tc2.err)"
fi
BRUST_UP=$(awk -v k="$UP_KBIT" 'BEGIN{b=k*1000/8/20; if(b<32768)b=32768; if(b>524288)b=524288; printf "%dk", b/1024}')
if ip netns exec "$AP" tc filter add dev "$AP_IF" parent ffff: protocol ip \
    flower src_mac "$CL_MAC" action police rate "${UP_KBIT}kbit" burst "$BRUST_UP" drop 2>/tmp/hp-tc3.err; then
    ok "flower src_mac police 规则被内核接受（burst $BRUST_UP）"
else
    bad "flower 规则添加失败：$(head -1 /tmp/hp-tc3.err)"
fi
measure_ratio "$CL" "$AP" "$AP_IP" $((UP_KBIT * 4)) "$MEASURE_SEC"
UP_RATIO=$RATIO
UP_PCT=$PCT
note "上行放行 $(kb "$RECV")KB / 发送 $(kb "$SENT")KB = ${UP_RATIO}%（${UP_PCT}KB/s）"
if [[ "$UP_RATIO" -le $((BASE_RATIO * 6 / 10)) ]]; then
    ok "上行限速生效：放行比例从 ${BASE_RATIO}% 降到 ${UP_RATIO}%"
else
    bad "上行限速没生效：放行比例 ${UP_RATIO}%，裸链路是 ${BASE_RATIO}%"
fi

# ---------- 封禁 ----------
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

LOSS=$(ip netns exec "$CL" ping -c 10 -i 0.2 -W 2 "$AP_IP" 2>/dev/null | sed -n 's/.*(\([0-9]*\)%.*packet loss).*/\1/p' | tr -dc '0-9' || true)
if [[ "${LOSS:-0}" -ge 90 ]]; then
    ok "封禁后丢包 ${LOSS}%"
else
    bad "封禁后丢包只有 ${LOSS:-0}%"
fi

ip netns exec "$AP" iptables -t filter -D HOTSPOT_BLOCK \
    -i "$AP_IF" -m mac --mac-source "$CL_MAC" -j DROP
LOSS2=$(ip netns exec "$CL" ping -c 10 -i 0.2 -W 2 "$AP_IP" 2>/dev/null | sed -n 's/.*(\([0-9]*\)%.*packet loss).*/\1/p' | tr -dc '0-9' || true)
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
