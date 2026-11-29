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
# 为什么用 UDP 量：police 是令牌桶，"超出桶的报文直接丢"。用 TCP 灌流量时
# 丢包会把拥塞窗口拍到地板上，测出来只有设定值的零头（8Mbit 只跑出 164KB/s），
# 量到的是 TCP 的脾气而不是桶的速率。UDP 以 4 倍目标速率灌，接收端收到的
# 就是桶真实放行的速率。
#
# 用法：sudo ./scripts/netns-rules.sh
# 环境变量：DOWN_KBIT / UP_KBIT 可调（默认各 8000，约 1MB/s）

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
    rm -f /tmp/hp-udp-rx.py /tmp/hp-udp-tx.py /tmp/hp-rx.out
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

# 速率断言：$1 说明，$2 实测字节/秒，$3 目标 kbit
expect_rate() {
    local label=$1 got=$2 kbit=$3
    local want=$((kbit * 1000 / 8))
    local low=$((want * 6 / 10))
    local high=$((want * 13 / 10))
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

pps = kbit * 1000 / 8 / 1400.0
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
chunk = b"x" * 1400

t0 = time.time()
n = 0
while time.time() - t0 < dur:
    s.sendto(chunk, (host, port))
    n += 1
    ahead = n / pps - (time.time() - t0)
    if ahead > 0:
        time.sleep(ahead)
print(n * len(chunk))
PY

# udp_measure 发送方netns 接收方netns 目标IP kbit 秒数 -> 接收字节数
udp_measure() {
    local sndns=$1 rcvns=$2 dst=$3 kbit=$4 dur=$5
    local port=$(( 8300 + RANDOM % 300 ))
    ip netns exec "$rcvns" python3 /tmp/hp-udp-rx.py "$port" "$dur" > /tmp/hp-rx.out 2>/dev/null &
    RX_PID=$!
    sleep 0.6
    ip netns exec "$sndns" python3 /tmp/hp-udp-tx.py "$dst" "$port" "$kbit" "$dur" > /dev/null 2>&1 || true
    wait "$RX_PID" 2>/dev/null || true
    RX_PID=""
    head -1 /tmp/hp-rx.out 2>/dev/null || echo 0
}

bps_of() { echo $(( $1 * 8 / MEASURE_SEC )); }
kb_of()  { echo $(( $1 / 1024 )); }

# ---------- 基线 ----------
echo
echo "[基线] 没有任何规则时的速率（发送 $((DOWN_KBIT * 4))kbit 灌满）"
BASE=$(udp_measure "$AP" "$CL" "$CL_IP" $((DOWN_KBIT * 4)) "$MEASURE_SEC")
BASE=${BASE:-0}
BASE_BPS=$(bps_of "$BASE")
note "基线 $((BASE_BPS / 1024))KB/s"
if [[ "$BASE_BPS" -lt $((DOWN_KBIT * 1000 / 8 * 2)) ]]; then
    echo "SKIP：环境裸速率才 $((BASE_BPS / 1024))KB/s，不到目标的 2 倍，量不出限速（可能是虚拟机网络太慢）"
    exit 0
fi

# ---------- 下行 ----------
echo
echo "[下行] htb + u32 + police，目标 ${DOWN_KBIT}kbit"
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
DOWN=$(udp_measure "$AP" "$CL" "$CL_IP" $((DOWN_KBIT * 4)) "$MEASURE_SEC")
DOWN=${DOWN:-0}
DOWN_BPS=$(bps_of "$DOWN")
expect_rate "下行限速" "$DOWN_BPS" "$DOWN_KBIT"

echo
echo "[下行] 改限速值后规则应重建（模拟面板改数值）"
BRUST2=$(awk -v k=16000 'BEGIN{b=k*1000/8/20; if(b<32768)b=32768; printf "%dk", b/1024}')
ip netns exec "$AP" tc filter replace dev "$AP_IF" parent 1: protocol ip \
    u32 match ip dst "$CL_IP"/32 police rate "16000kbit" burst "$BRUST2" drop
DOWN2=$(udp_measure "$AP" "$CL" "$CL_IP" 64000 "$MEASURE_SEC")
DOWN2=${DOWN2:-0}
DOWN2_BPS=$(bps_of "$DOWN2")
if [[ "$DOWN2_BPS" -gt $((DOWN_BPS * 13 / 10)) ]]; then
    ok "改成 16000kbit 后速率上升（$((DOWN_BPS / 1024))KB/s -> $((DOWN2_BPS / 1024))KB/s）"
else
    bad "改限速值没有生效（$((DOWN_BPS / 1024))KB/s -> $((DOWN2_BPS / 1024))KB/s）"
fi
# 恢复成目标值，后面的上行测试不受影响
ip netns exec "$AP" tc filter replace dev "$AP_IF" parent 1: protocol ip \
    u32 match ip dst "$CL_IP"/32 police rate "${DOWN_KBIT}kbit" burst "$BRUST" drop

# ---------- 上行 ----------
echo
echo "[上行] ingress + flower src_mac + police，目标 ${UP_KBIT}kbit"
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
UP=$(udp_measure "$CL" "$AP" "$AP_IP" $((UP_KBIT * 4)) "$MEASURE_SEC")
UP=${UP:-0}
UP_BPS=$(bps_of "$UP")
expect_rate "上行限速" "$UP_BPS" "$UP_KBIT"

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

LOSS=$(ip netns exec "$CL" ping -c 10 -i 0.2 -W 2 "$AP_IP" 2>/dev/null | sed -n 's/.*(\([0-9]*\)%.*packet loss).*/\1/p' | tr -dc '0-9')
if [[ "${LOSS:-0}" -ge 90 ]]; then
    ok "封禁后丢包 ${LOSS}%"
else
    bad "封禁后丢包只有 ${LOSS:-0}%"
fi

ip netns exec "$AP" iptables -t filter -D HOTSPOT_BLOCK \
    -i "$AP_IF" -m mac --mac-source "$CL_MAC" -j DROP
LOSS2=$(ip netns exec "$CL" ping -c 10 -i 0.2 -W 2 "$AP_IP" 2>/dev/null | sed -n 's/.*(\([0-9]*\)%.*packet loss).*/\1/p' | tr -dc '0-9')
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
