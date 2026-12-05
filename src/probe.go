package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Check struct {
	Label  string `json:"label"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type Capabilities struct {
	ReadWifi         bool `json:"read_wifi"`
	ToggleHotspot    bool `json:"toggle_hotspot"`
	Configure        bool `json:"configure_hotspot"`
	ListClients      bool `json:"list_clients"`
	KickClient       bool `json:"kick_client"`
	RateLimit        bool `json:"rate_limit"`
	LimitUp          bool `json:"limit_up"`
	BlockMAC         bool `json:"block_mac"`
	PerClientTraffic bool `json:"per_client_traffic"`
	SystemStats      bool `json:"system_stats"`
}

type Caps struct {
	Backend      string       `json:"backend"`
	UID          int          `json:"uid"`
	Model        string       `json:"model"`
	Brand        string       `json:"brand"`
	Android      string       `json:"android"`
	SDK          string       `json:"sdk"`
	Iface        string       `json:"iface"`
	IfaceIP      string       `json:"iface_ip"`
	Level        string       `json:"level"`
	Capabilities Capabilities `json:"capabilities"`
	Checks       []Check      `json:"checks"`
	Notes        []string     `json:"notes"`
}

var (
	reIfaceAddr = regexp.MustCompile(`^\d+:\s+([\w@.\-]+)\s+inet\s+([\d.]+)`)
	reNeighDev  = regexp.MustCompile(`dev\s+(\S+)`)
)

func (c *Caps) addCheck(label string, ok bool, detail string) {
	if detail == "" {
		if ok {
			detail = "ok"
		} else {
			detail = "不可用"
		}
	}
	c.Checks = append(c.Checks, Check{Label: label, OK: ok, Detail: detail})
}

func probeCaps(mock bool) Caps {
	// 进程本身以 root 运行，所以 backend 固定 root；非 root 时自动降级
	caps := Caps{Backend: "root"}

	uidText := runText("id -u", 5*time.Second)
	uid, err := strconv.Atoi(strings.TrimSpace(uidText))
	if err != nil {
		uid = -1
	}
	caps.UID = uid
	switch {
	case uid == 0:
		caps.Level = "root"
	case uid == 2000:
		caps.Level = "shell"
		caps.Backend = "shell"
		caps.Notes = append(caps.Notes, "当前以 shell 用户运行，踢设备 / 限速 / 封禁不可用；请用 Magisk 模块或 su 启动")
	case uid > 0:
		caps.Level = "app"
	default:
		caps.Level = "unknown"
	}
	caps.addCheck("uid", uid >= 0, fmt.Sprintf("uid=%d", uid))

	caps.Model = runText("getprop ro.product.model", 5*time.Second)
	caps.Brand = runText("getprop ro.product.brand", 5*time.Second)
	caps.Android = runText("getprop ro.build.version.release", 5*time.Second)
	caps.SDK = runText("getprop ro.build.version.sdk", 5*time.Second)

	wifiStatus := runCmd("cmd wifi status", 8*time.Second)
	caps.addCheck("cmd wifi status", wifiStatus.OK(), firstLine(wifiStatus.Text()))
	if wifiStatus.OK() {
		caps.Capabilities.ReadWifi = true
		caps.Capabilities.ToggleHotspot = true
		caps.Capabilities.Configure = true
	}

	tether := runCmd("dumpsys tethering", 10*time.Second)
	caps.addCheck("dumpsys tethering", tether.OK(), firstLine(tether.Text()))
	if tether.OK() {
		caps.Capabilities.ListClients = true
	}

	wifiDump := runCmd("dumpsys wifi", 12*time.Second)
	caps.addCheck("dumpsys wifi", wifiDump.OK(), firstLine(wifiDump.Text()))

	battery := runCmd("dumpsys battery", 8*time.Second)
	caps.addCheck("dumpsys battery", battery.OK(), firstLine(battery.Text()))
	if battery.OK() {
		caps.Capabilities.SystemStats = true
	}

	iw := runCmd("iw dev", 6*time.Second)
	caps.addCheck("iw dev", iw.OK(), firstLine(iw.Text()))

	ipt := runCmd("iptables -L -n 2>/dev/null | head -2", 8*time.Second)
	caps.addCheck("iptables", ipt.OK(), firstLine(ipt.Text()))
	tc := runCmd("tc qdisc show 2>/dev/null | head -3", 8*time.Second)
	caps.addCheck("tc", tc.OK(), firstLine(tc.Text()))

	isRoot := uid == 0
	caps.Capabilities.KickClient = isRoot && iw.OK()
	caps.Capabilities.RateLimit = isRoot && tc.OK()
	caps.Capabilities.LimitUp = caps.Capabilities.RateLimit
	caps.Capabilities.BlockMAC = isRoot && ipt.OK()
	caps.Capabilities.PerClientTraffic = isRoot && iw.OK()

	if !caps.Capabilities.ListClients {
		caps.Notes = append(caps.Notes, "拿不到 dumpsys tethering：客户端列表只能靠 ARP 推断，主机名会缺失")
	}
	if !caps.Capabilities.ToggleHotspot {
		caps.Notes = append(caps.Notes, "没有 shell 权限：热点开关与配置不可用。用 Magisk 模块启动，或 su 提权后重启服务")
	}
	if isRoot {
		caps.Notes = append(caps.Notes, "root 权限：支持踢设备、上下行限速、按 MAC 真封禁、按设备流量")
	}
	if !caps.Capabilities.BlockMAC && isRoot {
		caps.Notes = append(caps.Notes, "iptables 不可用：本机可能只剩 nft，封禁功能会降级")
	}

	caps.Iface, caps.IfaceIP = detectHotspotIface()

	if mock {
		caps.Backend = "mock"
	}
	return caps
}

func firstLine(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "无输出"
	}
	line := strings.Split(text, "\n")[0]
	if len([]rune(line)) > 90 {
		return string([]rune(line)[:90]) + "…"
	}
	return line
}

func detectHotspotIface() (string, string) {
	addrText := runText("ip -o -4 addr show", 6*time.Second)
	neighText := runText("ip neigh", 6*time.Second)
	if addrText == "" {
		addrText = runText("ifconfig", 6*time.Second)
	}
	return pickHotspotIface(addrText, neighText)
}

// hotspotIfaceName 判断接口名像不像热点口。
//
// 安卓上热点口的名字就这几种：softap0 / ap0 / swlan0 / wlan1、wlan2…
// wlan0 是 STA（连家里 WiFi 那个）口，绝不能当热点口。
//
// 为什么要卡这么死：之前这里只按"内网地址 + 以 .1 结尾"打分，一加 8T 上有个
// 172.20.0.1/30 的虚拟接口叫 Meta，分数压过 wlan0，被认成热点口。后果是
// 热点明明关着，面板一直显示"已开启"，客户端列表和流量全挂到这个不存在的
// 热点上，场景引擎也以为热点是开的，怎么关都关不掉。
func hotspotIfaceName(name string) bool {
	name = strings.ToLower(name)
	switch {
	case strings.HasPrefix(name, "softap"), strings.HasPrefix(name, "swlan"),
		strings.HasPrefix(name, "hotspot"), strings.HasPrefix(name, "tether"):
		return true
	case strings.HasPrefix(name, "ap"):
		// ap0 / ap1 / ap_br0 算；"apatch0" 这类前缀碰巧相同的排除掉
		return len(name) == 2 || name[2] == '_' || (name[2] >= '0' && name[2] <= '9')
	case strings.HasPrefix(name, "wlan"):
		rest := name[4:]
		return rest != "" && rest[0] >= '0' && rest[0] <= '9' && rest != "0"
	}
	return false
}

// pickHotspotIface 从 `ip -o -4 addr show` 与 `ip neigh` 的原文里挑热点口。
// 拆成纯函数是为了能拿真机原文直接跑单测。
func pickHotspotIface(addrText, neighText string) (string, string) {

	busy := map[string]bool{}
	for _, match := range reNeighDev.FindAllStringSubmatch(neighText, -1) {
		busy[match[1]] = true
	}

	type entry struct {
		iface string
		ip    string
	}
	var entries []entry
	for _, line := range strings.Split(addrText, "\n") {
		if match := reIfaceAddr.FindStringSubmatch(line); match != nil {
			entries = append(entries, entry{iface: match[1], ip: match[2]})
		}
	}
	if len(entries) == 0 {
		return "", ""
	}

	score := func(e entry) int {
		name := strings.ToLower(e.iface)
		if name == "lo" || name == "dummy0" || strings.HasPrefix(e.ip, "127.") {
			return -100
		}
		// 名字不像热点口的一律出局（Meta / rmnet_dataX / wlan0 都在这里被挡掉）
		if !hotspotIfaceName(name) {
			return -100
		}
		value := 0
		if strings.HasPrefix(name, "softap") || strings.HasPrefix(name, "ap") {
			value += 50
		}
		if strings.HasPrefix(name, "wlan") {
			value += 30
		}
		if strings.HasSuffix(e.ip, ".1") {
			value += 20
		}
		if isPrivateIP(e.ip) {
			value += 10
		}
		if busy[name] {
			value += 15
		}
		if strings.HasPrefix(name, "rmnet") || strings.HasPrefix(name, "ccmni") ||
			strings.HasPrefix(name, "eth") || strings.HasPrefix(name, "tun") ||
			strings.HasPrefix(name, "ppp") {
			value -= 40
		}
		return value
	}

	best := entries[0]
	bestScore := score(best)
	for _, e := range entries[1:] {
		if s := score(e); s > bestScore {
			best, bestScore = e, s
		}
	}
	if bestScore <= 0 {
		return "", ""
	}
	return best.iface, best.ip
}

func isPrivateIP(ip string) bool {
	for _, prefix := range []string{
		"192.168.", "10.", "172.16.", "172.17.", "172.18.", "172.19.", "172.20.",
		"172.21.", "172.22.", "172.23.", "172.24.", "172.25.", "172.26.",
		"172.27.", "172.28.", "172.29.", "172.30.", "172.31.",
	} {
		if strings.HasPrefix(ip, prefix) {
			return true
		}
	}
	return false
}
