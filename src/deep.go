package main

// 深度诊断：在「热点/电量/信号」之外，再往下挖一层，专门用来回答
// 「为什么热点能用但上不了网」「为什么报时听不见」「为什么热点带不动」
// 这类具体故障。
//
// 这里的采集比 phone.go 里那几项重得多：一次要跑十几个 dumpsys，单个
// 几百毫秒，加起来好几秒。所以不能挂在 /api/state 的每秒推送里，而是
// 走独立的 /api/phone/deep，由面板按需触发，结果缓存 15 秒。

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------- 结构

type DeepAudio struct {
	Stream     string `json:"stream"`
	Volume     *int   `json:"volume"`
	Max        *int   `json:"max"`
	Muted      bool   `json:"muted"`
	ZenMode    *int   `json:"zen_mode"`
	ZenText    string `json:"zen_text"`
	RingerMode string `json:"ringer_mode"`
	ActivePlay string `json:"active_playback,omitempty"`
	Hint       string `json:"hint,omitempty"`
}

type DeepDNS struct {
	PrivateMode string   `json:"private_mode"`
	PrivateHost string   `json:"private_host,omitempty"`
	Servers     []string `json:"servers"`
	DefaultNet  string   `json:"default_net,omitempty"`
	Hint        string   `json:"hint,omitempty"`
}

type RouteEntry struct {
	Iface   string `json:"iface"`
	IP      string `json:"ip,omitempty"`
	Prefix  string `json:"prefix,omitempty"`
	MTU     *int   `json:"mtu,omitempty"`
	Default bool   `json:"default"`
	VPN     bool   `json:"vpn"`
}

type DeepRoute struct {
	DefaultIface string       `json:"default_iface"`
	Gateway      string       `json:"gateway,omitempty"`
	Entries      []RouteEntry `json:"entries"`
	VPNPresent   bool         `json:"vpn_present"`
	Hint         string       `json:"hint,omitempty"`
}

type UIDTraffic struct {
	UID    int    `json:"uid"`
	RxByte int64  `json:"rx_byte"`
	TxByte int64  `json:"tx_byte"`
	Total  int64  `json:"total"`
	Note   string `json:"note,omitempty"`
}

type DeepTraffic struct {
	Available bool         `json:"available"`
	Top       []UIDTraffic `json:"top"`
	Hint      string       `json:"hint,omitempty"`
}

type DeepPolicy struct {
	RestrictBackground *bool  `json:"restrict_background"`
	LowPower           *bool  `json:"low_power"`
	Hint               string `json:"hint,omitempty"`
}

type DeepWifiLink struct {
	SSID     string `json:"ssid,omitempty"`
	BSSID    string `json:"bssid,omitempty"`
	Standard string `json:"standard,omitempty"`
	RSSI     *int   `json:"rssi,omitempty"`
	LinkMbps *int   `json:"link_mbps,omitempty"`
	TxMbps   *int   `json:"tx_mbps,omitempty"`
	FreqMHz  *int   `json:"freq_mhz,omitempty"`
	Channel  *int   `json:"channel,omitempty"`
	Hint     string `json:"hint,omitempty"`
}

type ZoneTemp struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Type  int     `json:"type"`
}

type DeepThermal struct {
	Status  *int       `json:"status"`
	StatusT string     `json:"status_text,omitempty"`
	Source  string     `json:"source,omitempty"`
	Zones   []ZoneTemp `json:"zones"`
	Hint    string     `json:"hint,omitempty"`
}

type DeepBattery struct {
	Health      string `json:"health,omitempty"`
	Technology  string `json:"technology,omitempty"`
	VoltageMV   *int   `json:"voltage_mv,omitempty"`
	ChargeUA    *int64 `json:"charge_counter_uah,omitempty"`
	CycleCount  *int   `json:"cycle_count,omitempty"`
	CapacityPct *int   `json:"capacity,omitempty"`
	Hint        string `json:"hint,omitempty"`
}

type DeepCell struct {
	NetworkType string `json:"network_type,omitempty"`
	Operator    string `json:"operator,omitempty"`
	CI          *int64 `json:"ci,omitempty"`
	PCI         *int   `json:"pci,omitempty"`
	TAC         *int   `json:"tac,omitempty"`
	EARFCN      *int   `json:"earfcn,omitempty"`
	Band        string `json:"band,omitempty"`
	NRState     string `json:"nr_state,omitempty"`
	SSRsrp      *int   `json:"ss_rsrp,omitempty"`
	SSSinr      *int   `json:"ss_sinr,omitempty"`
	Roaming     *bool  `json:"roaming,omitempty"`
	Hint        string `json:"hint,omitempty"`
}

type CPUFreq struct {
	CPU    int   `json:"cpu"`
	CurKHz int64 `json:"cur_khz"`
	MaxKHz int64 `json:"max_khz"`
	Online bool  `json:"online"`
}

type DeepCPUFreq struct {
	Governor string    `json:"governor,omitempty"`
	Cores    []CPUFreq `json:"cores"`
	OnlineN  int       `json:"online_n"`
	TotalN   int       `json:"total_n"`
	Hint     string    `json:"hint,omitempty"`
}

type DeepMem struct {
	TotalKB     *int64 `json:"total_kb,omitempty"`
	AvailableKB *int64 `json:"available_kb,omitempty"`
	FreeKB      *int64 `json:"free_kb,omitempty"`
	SwapTotalKB *int64 `json:"swap_total_kb,omitempty"`
	SwapFreeKB  *int64 `json:"swap_free_kb,omitempty"`
	UsedPct     *int   `json:"used_pct,omitempty"`
	Hint        string `json:"hint,omitempty"`
}

type DeepPower struct {
	Wakefulness string `json:"wakefulness,omitempty"`
	ScreenOn    *bool  `json:"screen_on,omitempty"`
	RefreshHz   *int   `json:"refresh_hz,omitempty"`
	Brightness  *int   `json:"brightness,omitempty"`
	ZenMode     *int   `json:"zen_mode,omitempty"`
	Hint        string `json:"hint,omitempty"`
}

type DeepRoot struct {
	Manager string `json:"manager,omitempty"`
	Version string `json:"version,omitempty"`
	SELinux string `json:"selinux,omitempty"`
	SuPath  string `json:"su_path,omitempty"`
	UidZero *bool  `json:"uid_zero,omitempty"`
	Hint    string `json:"hint,omitempty"`
}

type DeepBuild struct {
	Model         string `json:"model,omitempty"`
	Fingerprint   string `json:"fingerprint,omitempty"`
	SecurityPatch string `json:"security_patch,omitempty"`
	VerifiedBoot  string `json:"verified_boot,omitempty"`
	FlashLocked   string `json:"flash_locked,omitempty"`
	SDK           string `json:"sdk,omitempty"`
	Hint          string `json:"hint,omitempty"`
}

type DeepPackages struct {
	ThirdPartyCount *int     `json:"third_party_count,omitempty"`
	Sample          []string `json:"sample,omitempty"`
	PanelInstalled  *bool    `json:"panel_installed,omitempty"`
	PanelTargetSDK  *int     `json:"panel_target_sdk,omitempty"`
	Hint            string   `json:"hint,omitempty"`
}

// DeepDiag 是整套深度诊断的结果。每一块都可以是 nil（那条采集失败），
// 失败原因收在 Errors 里，不影响其他块。
type DeepDiag struct {
	OK       bool             `json:"ok"`
	At       string           `json:"at"`
	CostMS   int64            `json:"cost_ms"`
	Audio    *DeepAudio       `json:"audio,omitempty"`
	DNS      *DeepDNS         `json:"dns,omitempty"`
	Route    *DeepRoute       `json:"route,omitempty"`
	Traffic  *DeepTraffic     `json:"traffic,omitempty"`
	Policy   *DeepPolicy      `json:"policy,omitempty"`
	WifiLink *DeepWifiLink    `json:"wifi_link,omitempty"`
	Thermal  *DeepThermal     `json:"thermal,omitempty"`
	Battery  *DeepBattery     `json:"battery,omitempty"`
	Cell     *DeepCell        `json:"cell,omitempty"`
	CPUFreq  *DeepCPUFreq     `json:"cpu_freq,omitempty"`
	Mem      *DeepMem         `json:"mem,omitempty"`
	Power    *DeepPower       `json:"power,omitempty"`
	Root     *DeepRoot        `json:"root,omitempty"`
	Build    *DeepBuild       `json:"build,omitempty"`
	Packages *DeepPackages    `json:"packages,omitempty"`
	Timing   map[string]int64 `json:"timing,omitempty"` // 每项采集耗时（毫秒），排查慢点用
	Errors   []string         `json:"errors,omitempty"`
}

// ---------------------------------------------------------------- 缓存

type deepCache struct {
	mu   sync.Mutex
	at   time.Time
	last DeepDiag
}

func (c *deepCache) get(ttl time.Duration) (DeepDiag, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last.OK && time.Since(c.at) < ttl {
		return c.last, true
	}
	return DeepDiag{}, false
}

func (c *deepCache) put(d DeepDiag) {
	c.mu.Lock()
	c.at = time.Now()
	c.last = d
	c.mu.Unlock()
}

// deepTTL 取得久一点：这些数据变化都慢，没必要每次点都重跑十几个 dumpsys。
const deepTTL = 15 * time.Second

// CollectDeep 跑一遍全部深度诊断。mock 下返回一份写死的样例。
func (h *PhoneHub) CollectDeep() DeepDiag {
	if cached, ok := h.deep.get(deepTTL); ok {
		return cached
	}
	if h.mock {
		d := mockDeep()
		h.deep.put(d)
		return d
	}

	start := time.Now()
	d := DeepDiag{OK: true, At: start.Format("15:04:05"), Timing: map[string]int64{}}
	tick := func(name string, t0 time.Time) { d.Timing[name] = time.Since(t0).Milliseconds() }
	var t0 time.Time
	t0 = time.Now()
	d.Audio, _ = collectAudioDeep()
	tick("audio", t0)
	t0 = time.Now()
	d.DNS, _ = collectDNSDeep()
	tick("dns", t0)
	t0 = time.Now()
	d.Route, _ = collectRouteDeep()
	tick("route", t0)
	t0 = time.Now()
	d.Traffic, _ = collectTrafficDeep()
	tick("traffic", t0)
	t0 = time.Now()
	d.Policy, _ = collectPolicyDeep()
	tick("policy", t0)
	t0 = time.Now()
	d.WifiLink, _ = collectWifiLinkDeep()
	tick("wifi", t0)
	t0 = time.Now()
	d.Thermal, _ = collectThermalDeep()
	tick("thermal", t0)
	t0 = time.Now()
	d.Battery, _ = collectBatteryDeep()
	tick("battery", t0)
	t0 = time.Now()
	d.Cell, _ = collectCellDeep()
	tick("cell", t0)
	t0 = time.Now()
	d.CPUFreq, _ = collectCPUFreqDeep()
	tick("cpu", t0)
	t0 = time.Now()
	d.Mem, _ = collectMemDeep()
	tick("mem", t0)
	t0 = time.Now()
	d.Power, _ = collectPowerDeep()
	tick("power", t0)
	t0 = time.Now()
	d.Root, _ = collectRootDeep()
	tick("root", t0)
	t0 = time.Now()
	d.Build, _ = collectBuildDeep()
	tick("build", t0)
	t0 = time.Now()
	d.Packages, _ = collectPackagesDeep()
	tick("packages", t0)

	d.CostMS = time.Since(start).Milliseconds()
	h.deep.put(d)
	return d
}

// ---------------------------------------------------------------- 发声

var (
	reStreamMusic = regexp.MustCompile(`(?is)STREAM_MUSIC:(.{0,600})`)
	reMuted       = regexp.MustCompile(`(?i)Muted:\s*(true|false)`)
	reMaxVol      = regexp.MustCompile(`(?i)Max:\s*(\d+)`)
	reCurVol      = regexp.MustCompile(`(?i)Current:\s*(\d+)`)
	reStreamVol   = regexp.MustCompile(`streamVolume:(\d+)`)
)

// collectAudioDeep 回答「报时为什么听不见」：音量是不是 0、有没有静音、
// 是不是被勿扰拦了、手机是不是在振动档。
func collectAudioDeep() (*DeepAudio, error) {
	out := runText("dumpsys audio", 6*time.Second)
	if out == "" {
		return nil, fmt.Errorf("dumpsys audio 没有输出")
	}
	a := &DeepAudio{Stream: "MUSIC"}

	// 只截 STREAM_MUSIC 那一段看，避免把别的流的 Muted 也算进来
	if m := reStreamMusic.FindStringSubmatch(out); m != nil {
		block := m[1]
		if mm := reMuted.FindStringSubmatch(block); mm != nil {
			a.Muted = strings.EqualFold(mm[1], "true")
		}
		if mm := reMaxVol.FindStringSubmatch(block); mm != nil {
			a.Max = intPtr(mustAtoi(mm[1]))
		}
		if mm := reCurVol.FindStringSubmatch(block); mm != nil {
			a.Volume = intPtr(mustAtoi(mm[1]))
		} else if mm := reStreamVol.FindStringSubmatch(block); mm != nil {
			a.Volume = intPtr(mustAtoi(mm[1]))
		}
	}

	// 勿扰：0 关、1 仅优先、2 仅闹钟、3 全部
	if zs := strings.TrimSpace(runText("settings get global zen_mode", 4*time.Second)); zs != "" && zs != "null" {
		if v, err := strconv.Atoi(zs); err == nil {
			a.ZenMode = intPtr(v)
			a.ZenText = zenText(v)
		}
	}
	// 铃声模式：normal / vibrate / silent
	// mode_ringer 返回的是数字：0 静音、1 振动、2 正常。
	// 直接显示 "2" 会让人以为是什么权限位，所以翻成人话。
	if v := strings.TrimSpace(runText("settings get global mode_ringer", 3*time.Second)); v != "" && v != "null" {
		a.RingerMode = ringerModeText(v)
	}
	if a.RingerMode == "" {
		a.RingerMode = strings.TrimSpace(runText("getprop ringer.mode", 2*time.Second))
	}

	// 给一句人话结论，面板直接显示，不用用户自己推
	switch {
	case a.Volume != nil && *a.Volume == 0:
		a.Hint = "媒体音量为 0，报时不会响——先调大媒体音量"
	case a.Muted:
		a.Hint = "媒体流被静音，报时不会响"
	case a.ZenMode != nil && *a.ZenMode >= 2:
		a.Hint = "勿扰已开启（" + a.ZenText + "），报时会被拦掉"
	case a.Volume != nil && a.Max != nil && *a.Volume <= 2:
		a.Hint = fmt.Sprintf("媒体音量很低（%d/%d），基本听不见", *a.Volume, *a.Max)
	}
	return a, nil
}

// ringerModeText 把 AudioManager 的 RINGER_MODE_* 翻成中文。
func ringerModeText(v string) string {
	switch strings.TrimSpace(v) {
	case "0":
		return "静音"
	case "1":
		return "振动"
	case "2":
		return "正常"
	}
	return v
}

func zenText(v int) string {
	switch v {
	case 0:
		return "关闭"
	case 1:
		return "仅优先"
	case 2:
		return "仅闹钟"
	case 3:
		return "全部屏蔽"
	}
	return "未知"
}

// ---------------------------------------------------------------- DNS

var (
	reDnsAddr    = regexp.MustCompile(`DnsAddresses:\s*\[([^\]]*)\]`)
	reDefaultNet = regexp.MustCompile(`Active default network:\s*(\d+)`)
)

// collectDNSDeep 回答「热点客户端能连但上不了网」的一半原因：DNS 到底是谁。
func collectDNSDeep() (*DeepDNS, error) {
	d := &DeepDNS{}
	d.PrivateMode = strings.TrimSpace(runText("settings get global private_dns_mode", 4*time.Second))
	if d.PrivateMode == "" || d.PrivateMode == "null" {
		d.PrivateMode = "off"
	}
	if d.PrivateMode == "hostname" {
		d.PrivateHost = strings.TrimSpace(runText("settings get global private_dns_specifier", 4*time.Second))
	}

	// 试过用 grep 截断，但 grep -E 扫这份大输出并不比 dumpsys 自己写完快，改回全量读再在 Go 里匹配。
	if conn := runText("dumpsys connectivity", 8*time.Second); conn != "" {
		if m := reDnsAddr.FindStringSubmatch(conn); m != nil {
			for _, part := range strings.Split(m[1], ",") {
				part = strings.TrimSpace(part)
				part = strings.TrimPrefix(part, "/")
				if part != "" {
					d.Servers = append(d.Servers, part)
				}
			}
		}
		if m := reDefaultNet.FindStringSubmatch(conn); m != nil {
			d.DefaultNet = m[1]
		}
	}
	// 旧路径兜底
	if len(d.Servers) == 0 {
		for _, k := range []string{"net.dns1", "net.dns2"} {
			if v := strings.TrimSpace(runText("getprop "+k, 2*time.Second)); v != "" && v != "0.0.0.0" {
				d.Servers = append(d.Servers, v)
			}
		}
	}

	switch d.PrivateMode {
	case "hostname":
		d.Hint = "私有 DNS 指定了 " + d.PrivateHost + "，解析走 DoT；它不通的话面板上什么都解析不了"
	case "opportunistic":
		d.Hint = "私有 DNS 是自动模式（有 DoT 就用），网络差时可能拖慢解析"
	}
	return d, nil
}

// ---------------------------------------------------------------- 路由

var (
	reLinkMtu  = regexp.MustCompile(`^\d+:\s+(\S+?):.*mtu\s+(\d+)`)
	reInet     = regexp.MustCompile(`^\d+:\s+(\S+?)\s+inet\s+(\d+\.\d+\.\d+\.\d+)/(\d+)`)
	reDefRoute = regexp.MustCompile(`^default\s+via\s+(\S+)\s+dev\s+(\S+)`)
)

// 虚拟/隧道接口，展示出来只会让人误判 MTU。lo 也排除。
func isVirtualIface(name string) bool {
	base := name
	if i := strings.Index(base, "@"); i > 0 {
		base = base[:i]
	}
	prefixes := []string{
		"lo", "dummy", "sit", "ip6tnl", "ip6_vti", "ip_vti", "tunl", "bond",
		"p2p", "rmnet_mhi", "rmnet_ipa", "wifi-aware", "r_rmnet", "hwsim",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(base, p) {
			return true
		}
	}
	return false
}

func isTunnelIface(name, defaultIface string) bool {
	base := name
	if i := strings.Index(base, "@"); i > 0 {
		base = base[:i]
	}
	// rmnet_data 和 wlan 都是正常出口，即使名字里带 rmnet 也不算隧道
	if base == defaultIface {
		return false
	}
	for _, p := range []string{"tun", "ppp", "wg"} {
		if strings.HasPrefix(base, p) {
			return true
		}
	}
	return false
}

// collectRouteDeep 回答「客户端能连不能上网」的另一半：默认出口、MTU、VPN。
//
// 注意安卓的分表路由：`ip route`（main 表）里往往没有 default，
// 默认路由躺在 wlan0 / rmnet_dataN 自己的表里，所以必须 `table all`。
func collectRouteDeep() (*DeepRoute, error) {
	r := &DeepRoute{}
	byIface := map[string]*RouteEntry{}
	get := func(name string) *RouteEntry {
		if e, ok := byIface[name]; ok {
			return e
		}
		e := &RouteEntry{Iface: name}
		byIface[name] = e
		return e
	}

	if links := runText("ip link show", 5*time.Second); links != "" {
		for _, line := range strings.Split(links, "\n") {
			if m := reLinkMtu.FindStringSubmatch(line); m != nil {
				get(m[1]).MTU = intPtr(mustAtoi(m[2]))
			}
		}
	}

	// 只有拿到 IP 的接口才有诊断价值
	withIP := map[string]bool{}
	if addrs := runText("ip -o -4 addr show", 5*time.Second); addrs != "" {
		for _, line := range strings.Split(addrs, "\n") {
			if m := reInet.FindStringSubmatch(line); m != nil {
				e := get(m[1])
				e.IP = m[2]
				e.Prefix = m[3]
				withIP[m[1]] = true
			}
		}
	}

	// 默认出口：搜所有路由表里的 default
	if all := runText("ip route show table all 2>/dev/null | grep -m4 '^default'", 6*time.Second); all != "" {
		for _, line := range strings.Split(all, "\n") {
			if m := reDefRoute.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				if r.DefaultIface == "" {
					r.Gateway = m[1]
					r.DefaultIface = m[2]
				}
				get(m[2]).Default = true
			}
		}
	}
	// 兜底：main 表
	if r.DefaultIface == "" {
		if routes := runText("ip route", 5*time.Second); routes != "" {
			for _, line := range strings.Split(routes, "\n") {
				if m := reDefRoute.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
					r.Gateway = m[1]
					r.DefaultIface = m[2]
					get(m[2]).Default = true
					break
				}
			}
		}
	}

	// VPN 只看真正有 IP 的 tun/ppp/wg 接口。
	// 曾经用过 `ip -o link show type tun`，结果把系统里的空隧道也算进来误报。
	for name := range withIP {
		if isTunnelIface(name, r.DefaultIface) {
			get(name).VPN = true
			r.VPNPresent = true
		}
	}

	names := make([]string, 0, len(byIface))
	for n := range byIface {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		e := byIface[n]
		if isVirtualIface(n) {
			continue
		}
		// 没 IP、又不是默认出口、又不是 VPN，就别列了
		if e.IP == "" && !e.Default && !e.VPN {
			continue
		}
		r.Entries = append(r.Entries, *e)
	}

	if r.VPNPresent {
		r.Hint = "链路上有 VPN 接口，热点客户端的流量会先走 VPN，速度和连通性都受影响"
	}
	// MTU 只对真实承载接口报警，且阈值放到 1360：
	// 运营商 rmnet 常见 1410/1428，这不是故障。
	for _, e := range r.Entries {
		if e.VPN || e.MTU == nil || e.IP == "" {
			continue
		}
		if *e.MTU < 1360 && *e.MTU != 65536 {
			r.Hint = fmt.Sprintf("%s 的 MTU 只有 %d（常见 1500），部分站点会连不上", e.Iface, *e.MTU)
			break
		}
	}
	return r, nil
}

// ---------------------------------------------------------------- 流量

var (
	reNetsUID    = regexp.MustCompile(`uid=(\d+)\s+set=DEFAULT\s+tag=0x0`)
	reNetsBucket = regexp.MustCompile(`st=\d+\s+rb=(\d+)\s+rp=\d+\s+tb=(\d+)`)
)

// collectTrafficDeep 列出本机各应用的累计流量排名。
//
// 口径说明（很重要，面板上也要写）：
//   - 数据来自 dumpsys netstats 的 per-uid history，是**自开机累计**，
//     不是实时速率；
//   - 它统计的是**本机应用**的收发，不是热点客户端走 NAT 的转发流量。
//     softap 转发在 netstats 里根本不计入（实测 wlan1 无任何记录），
//     想看「哪个客人在吃带宽」得另走 conntrack，不在这一版。
//   - 同一个 uid 会被多个 provider 各记一份，所以按段取最大值而不是全加，
//     否则同一个字节数会被算两三遍。
func collectTrafficDeep() (*DeepTraffic, error) {
	t := &DeepTraffic{}
	raw := runText("dumpsys netstats detail 2>/dev/null", 10*time.Second)
	if raw == "" {
		t.Hint = "读不到 netstats（部分 ROM 需要额外权限）"
		return t, nil
	}

	type seg struct{ rx, tx int64 }
	best := map[int]seg{}
	cur := 0
	var acc seg
	open := false

	flush := func() {
		if cur >= 10000 && open && (acc.rx > 0 || acc.tx > 0) {
			if old, ok := best[cur]; !ok || acc.rx+acc.tx > old.rx+old.tx {
				best[cur] = acc
			}
		}
		acc = seg{}
		open = false
	}

	for _, line := range strings.Split(raw, "\n") {
		if m := reNetsUID.FindStringSubmatch(line); m != nil {
			flush()
			cur = mustAtoi(m[1])
			open = cur >= 10000
			continue
		}
		if strings.Contains(line, "NetworkStatsHistory:") {
			flush()
			open = cur >= 10000
			continue
		}
		if m := reNetsBucket.FindStringSubmatch(line); m != nil && open {
			rx, _ := strconv.ParseInt(m[1], 10, 64)
			tx, _ := strconv.ParseInt(m[2], 10, 64)
			acc.rx += rx
			acc.tx += tx
		}
	}
	flush()

	if len(best) == 0 {
		t.Hint = "netstats 里没有按应用的记录（这台机的 ROM 可能没开 per-uid 统计）"
		return t, nil
	}

	list := make([]UIDTraffic, 0, len(best))
	for uid, b := range best {
		list = append(list, UIDTraffic{UID: uid, RxByte: b.rx, TxByte: b.tx, Total: b.rx + b.tx})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Total > list[j].Total })
	if len(list) > 10 {
		list = list[:10]
	}
	t.Available = true
	t.Top = list
	t.Hint = "自开机累计，只算本机应用；热点客户端的转发不在这里统计"
	return t, nil
}

// ---------------------------------------------------------------- 后台限制

func collectPolicyDeep() (*DeepPolicy, error) {
	p := &DeepPolicy{}
	if out := runText("cmd netpolicy get restrict-background", 5*time.Second); out != "" {
		low := strings.ToLower(out)
		v := strings.Contains(low, "true") || strings.Contains(low, "enabled")
		p.RestrictBackground = boolPtr(v)
	}
	p.LowPower = settingBool("global low_power")

	if p.LowPower != nil && *p.LowPower {
		p.Hint = "省电模式开着，后台联网会被限制，热点上的设备可能连不上新连接"
	} else if p.RestrictBackground != nil && *p.RestrictBackground {
		p.Hint = "后台数据限制开着，部分应用的流量会被掐"
	}
	return p, nil
}

func settingBool(key string) *bool {
	v := strings.TrimSpace(runText("settings get "+key, 3*time.Second))
	if v == "" || v == "null" {
		return nil
	}
	b := v == "1" || strings.EqualFold(v, "true")
	return &b
}

// ---------------------------------------------------------------- WiFi 链路

var (
	reWifiInfo  = regexp.MustCompile(`mWifiInfo(.{0,900})`)
	reWifiKV    = regexp.MustCompile(`(\w[\w ]*?):\s*([^,]+)`)
	reRSSI      = regexp.MustCompile(`RSSI:\s*(-?\d+)`)
	reLinkSpeed = regexp.MustCompile(`Link speed:\s*(\d+)`)
	reTxSpeed   = regexp.MustCompile(`Tx link speed:\s*(\d+)`)
	reFreq      = regexp.MustCompile(`Frequency:\s*(\d+)`)
	reStandard  = regexp.MustCompile(`Wi-Fi standard:\s*(\d+)`)
	reBSSID     = regexp.MustCompile(`BSSID:\s*([0-9a-fA-F:]{17})`)
	reSSID      = regexp.MustCompile(`SSID:\s*(?:"([^"]*)"|([^,]+?)),\s*BSSID`)
)

// collectWifiLinkDeep 中继那一段的细节：连的是哪个 AP、几代 WiFi、链路速率。
func collectWifiLinkDeep() (*DeepWifiLink, error) {
	// dumpsys wifi 全量跑要 1.4 秒（实测一加 8T）。只要 mWifiInfo 那一行，
	// 用 grep -m1 让 dumpsys 吃 SIGPIPE 提前退出，能降到几十毫秒。
	raw := runText("dumpsys wifi 2>/dev/null | grep -m1 mWifiInfo", 8*time.Second)
	if raw == "" {
		return nil, fmt.Errorf("没有读到 mWifiInfo（WiFi 可能没开）")
	}
	m := reWifiInfo.FindStringSubmatch(raw)
	if m == nil {
		return nil, fmt.Errorf("没有 mWifiInfo 段（WiFi 可能没开）")
	}
	blk := m[1]
	w := &DeepWifiLink{}
	if x := reSSID.FindStringSubmatch(blk); x != nil {
		w.SSID = x[1]
		if w.SSID == "" {
			w.SSID = strings.TrimSpace(x[2]) // 真机常常不带引号
		}
	}
	if x := reBSSID.FindStringSubmatch(blk); x != nil {
		w.BSSID = x[1]
	}
	if x := reRSSI.FindStringSubmatch(blk); x != nil {
		w.RSSI = intPtr(mustAtoi(x[1]))
	}
	if x := reLinkSpeed.FindStringSubmatch(blk); x != nil {
		w.LinkMbps = intPtr(mustAtoi(x[1]))
	}
	if x := reTxSpeed.FindStringSubmatch(blk); x != nil {
		w.TxMbps = intPtr(mustAtoi(x[1]))
	}
	if x := reFreq.FindStringSubmatch(blk); x != nil {
		f := mustAtoi(x[1])
		w.FreqMHz = intPtr(f)
		if c := freqToChannel(f); c > 0 {
			w.Channel = intPtr(c)
		}
	}
	if x := reStandard.FindStringSubmatch(blk); x != nil {
		w.Standard = wifiStandardName(mustAtoi(x[1]))
	}
	return w, nil
}

func wifiStandardName(v int) string {
	switch v {
	case 1:
		return "802.11a"
	case 2:
		return "802.11b"
	case 3:
		return "802.11g"
	case 4:
		return "802.11n (WiFi 4)"
	case 5:
		return "802.11ac (WiFi 5)"
	case 6:
		return "802.11ax (WiFi 6)"
	case 7:
		return "802.11be (WiFi 7)"
	}
	return fmt.Sprintf("标准 %d", v)
}

// ---------------------------------------------------------------- 分区温度

var (
	reThermalZone = regexp.MustCompile(`Temperature\{([^}]*)\}`)
	reThermalKV   = regexp.MustCompile(`(\w+)=([^,}]+)`)
	reThermalSt   = regexp.MustCompile(`Thermal Status:\s*(-?\d+)`)
)

// collectThermalDeep 分区温度 + 节流等级。比单一「最高温」有用：能分清是
// 电池热还是 SoC 热，以及系统有没有开始降频。
func collectThermalDeep() (*DeepThermal, error) {
	raw := runText("dumpsys thermalservice", 6*time.Second)
	if raw == "" {
		return nil, fmt.Errorf("dumpsys thermalservice 没有输出")
	}
	t := &DeepThermal{}
	if m := reThermalSt.FindStringSubmatch(raw); m != nil {
		v := mustAtoi(m[1])
		t.Status = intPtr(v)
		t.StatusT = thermalStatusText(v)
	}
	for _, m := range reThermalZone.FindAllStringSubmatch(raw, -1) {
		kv := map[string]string{}
		for _, p := range reThermalKV.FindAllStringSubmatch(m[1], -1) {
			kv[p[1]] = p[2]
		}
		name := kv["mName"]
		if name == "" {
			name = kv["name"]
		}
		valS := kv["mValue"]
		if valS == "" {
			valS = kv["value"]
		}
		val, err := strconv.ParseFloat(strings.TrimSpace(valS), 64)
		if err != nil || val <= -40 || val >= 200 {
			continue
		}
		typ := mustAtoi(kv["mType"])
		t.Zones = append(t.Zones, ZoneTemp{Name: name, Value: val, Type: typ})
	}
	// 很多 ROM（实测一加 8T / Android 11）的 thermalservice 里
	// "Cached temperatures:" 是空的、HAL Ready: false，分区温度得回落到
	// /sys/class/thermal 的 zone 原始值——那才是真机唯一稳定的温度源。
	if len(t.Zones) == 0 {
		// 关键性能点：曾经写成 `for z in thermal_zone*; do cat $z/type; cat $z/temp; done`，
		// 四十多个 zone 就是八十多次 fork，真机上整整 4.5 秒，把整个诊断拖垮。
		// 改成两次 cat（glob 一次展开、cat 一次读多个文件），从 4.5s 降到 ~100ms。
		const script = `echo "@@TYPES@@"; cat /sys/class/thermal/thermal_zone*/type 2>/dev/null; echo "@@TEMPS@@"; cat /sys/class/thermal/thermal_zone*/temp 2>/dev/null`
		out := runText(script, 5*time.Second)
		if types, temps, ok := splitZoneDump(out); ok {
			n := len(types)
			if len(temps) < n {
				n = len(temps)
			}
			for i := 0; i < n; i++ {
				name := strings.TrimSpace(types[i])
				if name == "" {
					continue
				}
				// 这台机 /sys/class/thermal 里混着电量/电压档位，
				// 例如 pm8150b-bcl-lvl0=79 是电量百分比，按温度显示就成了 79℃。
				if reNonTempZone.MatchString(strings.ToLower(name)) {
					continue
				}
				raw, err := strconv.ParseFloat(strings.TrimSpace(temps[i]), 64)
				if err != nil {
					continue
				}
				// 原始值可能是 450 / 45000 两种单位
				val := raw
				switch {
				case raw >= 10000:
					val = raw / 1000
				case raw >= 200:
					val = raw / 10
				}
				if val < -40 || val > 120 {
					continue
				}
				t.Zones = append(t.Zones, ZoneTemp{Name: name, Value: round1(val)})
			}
			if len(t.Zones) > 0 {
				t.Source = "sysfs"
				t.Hint = "分区温度取自 /sys/class/thermal（这台机的 thermalservice 没缓存温度）"
			}
		}
	}
	if t.Source == "" {
		t.Source = "thermalservice"
	}
	// 74 个 zone 里同名传感器有一堆（usr/step/max-step 各一份）。
	// 只按温度排会把重复项顶到最前，所以先按重要性分级，同级再按温度。
	sort.SliceStable(t.Zones, func(i, j int) bool {
		pi, pj := zonePriority(t.Zones[i].Name), zonePriority(t.Zones[j].Name)
		if pi != pj {
			return pi < pj
		}
		return t.Zones[i].Value > t.Zones[j].Value
	})
	// 归类合并：真机 64 个 zone 里，cpu-1-4-usr / cpu-1-4-step / apc-1-max-step
	// 全是同一颗传感器的不同采样，直接铺开面板上根本没法看。
	// 合成「CPU 1 / GPU / 电池 / 机身」几行，每组取该组最高温。
	t.Zones = groupZones(t.Zones)

	if t.Status != nil && *t.Status >= 2 {
		if t.Hint != "" {
			t.Hint += " · "
		}
		t.Hint += "系统已进入节流（" + t.StatusT + "），热点和限速会一起变慢"
	}
	return t, nil
}

// 温度归并规则：词根 -> 面板上的名字。数组顺序就是展示顺序。
// 真机 64 个 zone 里同一颗传感器有 usr / step / max-step 多份采样，
// 还有 apc / cpuss / bms 这些别名，铺开在面板上根本没法看。
var zoneRules = []struct {
	keys []string
	name string
}{
	{[]string{"cpu-0", "cpuss-0"}, "CPU 0"},
	{[]string{"cpu-1", "cpuss-1"}, "CPU 1"},
	{[]string{"cpu", "cpuss", "apc-"}, "CPU"},
	{[]string{"gpu"}, "GPU"},
	{[]string{"batt", "bms", "vbat", "pm8150b"}, "电池"},
	{[]string{"charg", "chg"}, "充电"},
	{[]string{"skin", "shell", "quiet", "conn-therm", "board"}, "机身"},
	{[]string{"modem", "mmw", "rffe", "pa-"}, "射频"},
	{[]string{"ddr", "pop-mem"}, "内存"},
	{[]string{"camera"}, "摄像头"},
	{[]string{"npu"}, "NPU"},
	{[]string{"video"}, "视频"},
	{[]string{"wlan", "wifi"}, "WiFi"},
}

const zoneGroupOther = "SoC"

// zoneGroup 把 zone 名映射成给人看的分组名；没命中的归到 SoC。
func zoneGroup(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, r := range zoneRules {
		for _, k := range r.keys {
			if strings.Contains(n, k) {
				return r.name
			}
		}
	}
	return zoneGroupOther
}

// zonePriority 越小越重要。顺序跟着 zoneRules 走，SoC 垫底。
func zonePriority(name string) int {
	for i, r := range zoneRules {
		if r.name == name {
			return i
		}
	}
	return len(zoneRules)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// groupZones 按 zoneGroup 合并同类分区，每组保留最高温。
func groupZones(in []ZoneTemp) []ZoneTemp {
	idx := map[string]int{}
	var out []ZoneTemp
	for _, z := range in {
		// 没数据的传感器会返回 0（真机 pm8150l_tz 就是），
		// 留着只会让人以为有个「0℃ 的部件」。
		if z.Value <= 0 || z.Value > 130 {
			continue
		}
		g := zoneGroup(z.Name)
		if i, ok := idx[g]; ok {
			if z.Value > out[i].Value {
				out[i].Value = z.Value
				out[i].Name = g
			}
			continue
		}
		idx[g] = len(out)
		out = append(out, ZoneTemp{Name: g, Value: z.Value, Type: z.Type})
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := zonePriority(out[i].Name), zonePriority(out[j].Name)
		if pi != pj {
			return pi < pj
		}
		return out[i].Value > out[j].Value
	})
	return out
}

// dedupeZones 按名字去掉重复分区（保持首次出现的顺序）。
func dedupeZones(in []ZoneTemp) []ZoneTemp {
	seen := map[string]bool{}
	out := in[:0]
	for _, z := range in {
		key := strings.ToLower(strings.TrimSpace(z.Name))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, z)
	}
	return out
}

func thermalStatusText(v int) string {
	switch v {
	case 0:
		return "正常"
	case 1:
		return "轻微"
	case 2:
		return "中等"
	case 3:
		return "严重"
	case 4:
		return "危急"
	case 5:
		return "关机"
	case 6:
		return "紧急"
	}
	return fmt.Sprintf("等级 %d", v)
}

// ---------------------------------------------------------------- 电池扩展

var (
	reChargeCounter = regexp.MustCompile(`Charge counter:\s*(\d+)`)
	reVoltage       = regexp.MustCompile(`(?m)^\s+voltage:\s*(\d+)`)
	reHealth        = regexp.MustCompile(`(?m)^\s+health:\s*(\d+)`)
	reTechnology    = regexp.MustCompile(`(?m)^\s+technology:\s*(\S+)`)
)

// collectBatteryDeep 电池健康、循环次数、库仑计。
func collectBatteryDeep() (*DeepBattery, error) {
	raw := runText("dumpsys battery", 5*time.Second)
	b := &DeepBattery{}
	if raw != "" {
		if m := reHealth.FindStringSubmatch(raw); m != nil {
			b.Health = batteryHealthText[mustAtoi(m[1])]
		}
		if m := reTechnology.FindStringSubmatch(raw); m != nil {
			b.Technology = m[1]
		}
		if m := reVoltage.FindStringSubmatch(raw); m != nil {
			b.VoltageMV = intPtr(mustAtoi(m[1]))
		}
		if m := reChargeCounter.FindStringSubmatch(raw); m != nil {
			v, _ := strconv.ParseInt(m[1], 10, 64)
			b.ChargeUA = &v
		}
	}
	// 两个节点合成一次 exec
	sys := runText(`echo "cycle=$(cat /sys/class/power_supply/battery/cycle_count 2>/dev/null)"; echo "cap=$(cat /sys/class/power_supply/battery/capacity 2>/dev/null)"`, 3*time.Second)
	for _, line := range strings.Split(sys, "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			continue
		}
		switch k {
		case "cycle":
			if n > 0 {
				b.CycleCount = intPtr(n)
			}
		case "cap":
			b.CapacityPct = intPtr(n)
		}
	}
	if b.CycleCount == nil {
		b.Hint = "这台机没有暴露循环次数（多数 OPPO/一加 的电池节点不提供）"
	}
	return b, nil
}

// ---------------------------------------------------------------- 小区信息

var (
	reLteCi     = regexp.MustCompile(`mCi=(\d+)`)
	reLtePci    = regexp.MustCompile(`mPci=(\d+)`)
	reLteTac    = regexp.MustCompile(`mTac=(\d+)`)
	reLteEarfcn = regexp.MustCompile(`mEarfcn=(\d+)`)
	reLteBand   = regexp.MustCompile(`mBandwidth=(\d+)`)
	reNrState   = regexp.MustCompile(`mNrState=(\w+)`)
	reSsRsrp    = regexp.MustCompile(`mSsRsrp=(-?\d+)`)
	reSsSinr    = regexp.MustCompile(`mSsSinr=(-?\d+)`)
	reNetType   = regexp.MustCompile(`mDataConnectionState=(\d+)`)
)

// collectCellDeep 小区 ID / 频段 / 5G 的 SS-RSRP。现在的信号卡只解了强度条，
// 排查「信号满格但很慢」时这些参数才是关键。
func collectCellDeep() (*DeepCell, error) {
	c := &DeepCell{}
	// 多卡机这两个属性是 "LTE,Unknown" / "CHN-UNICOM," 这种逗号拼接，
	// 直接展示会带一堆空段，只取第一段非空值。
	c.NetworkType = firstCSV(runText("getprop gsm.network.type", 3*time.Second))
	c.Operator = firstCSV(runText("getprop gsm.operator.alpha", 3*time.Second))

	raw := runText("dumpsys telephony.registry", 7*time.Second)
	if raw == "" {
		return c, fmt.Errorf("dumpsys telephony.registry 没有输出")
	}
	if m := reLteCi.FindStringSubmatch(raw); m != nil {
		v, _ := strconv.ParseInt(m[1], 10, 64)
		if v > 0 {
			c.CI = &v
		}
	}
	if m := reLtePci.FindStringSubmatch(raw); m != nil {
		if v := mustAtoi(m[1]); v > 0 {
			c.PCI = intPtr(v)
		}
	}
	if m := reLteTac.FindStringSubmatch(raw); m != nil {
		if v := mustAtoi(m[1]); v > 0 {
			c.TAC = intPtr(v)
		}
	}
	if m := reLteEarfcn.FindStringSubmatch(raw); m != nil {
		v := mustAtoi(m[1])
		if v > 0 {
			c.EARFCN = intPtr(v)
			c.Band = earfcnToBand(v)
		}
	}
	if m := reNrState.FindStringSubmatch(raw); m != nil {
		c.NRState = nrStateText(m[1])
	}
	if m := reSsRsrp.FindStringSubmatch(raw); m != nil {
		c.SSRsrp = intPtr(mustAtoi(m[1]))
	}
	if m := reSsSinr.FindStringSubmatch(raw); m != nil {
		c.SSSinr = intPtr(mustAtoi(m[1]))
	}
	_ = reNetType
	if v := strings.TrimSpace(runText("getprop gsm.roaming.indicator", 2*time.Second)); v != "" {
		c.Roaming = boolPtr(strings.EqualFold(v, "true") || v == "1")
	}
	return c, nil
}

func nrStateText(v string) string {
	switch strings.ToUpper(v) {
	case "NONE":
		return "无 5G"
	case "RESTRICTED":
		return "5G 受限（NSA）"
	case "CONNECTED":
		return "5G 已连（SA）"
	case "NOT_RESTRICTED":
		return "5G 可用（未接入）"
	}
	return v
}

// earfcnToBand 只覆盖国内常见频段，算不出来就留空。
func earfcnToBand(earfcn int) string {
	switch {
	case earfcn >= 0 && earfcn <= 599:
		return "B1 (2100)"
	case earfcn >= 1200 && earfcn <= 1949:
		return "B3 (1800)"
	case earfcn >= 2400 && earfcn <= 2649:
		return "B7 (2600)"
	case earfcn >= 3450 && earfcn <= 3799:
		return "B8 (900)"
	case earfcn >= 38650 && earfcn <= 39649:
		return "B38 (TD2600)"
	case earfcn >= 39650 && earfcn <= 41589:
		return "B39 (TD1900)"
	case earfcn >= 41590 && earfcn <= 43589:
		return "B40 (2300)"
	case earfcn >= 43590 && earfcn <= 45589:
		return "B41 (2500)"
	}
	return ""
}

// ---------------------------------------------------------------- CPU 调频

// collectCPUFreqDeep 调频器 + 各核当前频率 + 在线核数。
// 「热点带不动」有一半原因是核心被热节流压到最低频。
func collectCPUFreqDeep() (*DeepCPUFreq, error) {
	c := &DeepCPUFreq{}
	// 同样一次 cat 读所有核：glob 由 shell 展开成多个文件，
	// 四条 cat 就够，避免每核 3 次 fork。
	const script = `echo "@@CUR@@"; cat /sys/devices/system/cpu/cpu*/cpufreq/scaling_cur_freq 2>/dev/null; echo "@@MAX@@"; cat /sys/devices/system/cpu/cpu*/cpufreq/cpuinfo_max_freq 2>/dev/null; echo "@@GOV@@"; cat /sys/devices/system/cpu/cpu*/cpufreq/scaling_governor 2>/dev/null; echo "@@ONLINE@@"; cat /sys/devices/system/cpu/online 2>/dev/null`
	out := runText(script, 6*time.Second)
	if out == "" {
		return nil, fmt.Errorf("读不到 cpufreq 节点")
	}
	cur, mx, gov, onlineStr := splitCPUDump(out)
	if len(cur) == 0 {
		return nil, fmt.Errorf("没有解析到核心频率")
	}
	onlineSet := parseCPUList(onlineStr)

	for i, v := range cur {
		f := CPUFreq{CPU: i, Online: onlineSet[i]}
		if khz := intPtrAtoll(v); khz != nil {
			f.CurKHz = *khz
		}
		if i < len(mx) {
			if khz := intPtrAtoll(mx[i]); khz != nil {
				f.MaxKHz = *khz
			}
		}
		if f.Online {
			c.OnlineN++
		}
		c.Cores = append(c.Cores, f)
	}
	if len(gov) > 0 {
		c.Governor = strings.TrimSpace(gov[0])
	}
	c.TotalN = len(c.Cores)
	if c.TotalN == 0 {
		return nil, fmt.Errorf("没有解析到核心频率")
	}
	if c.OnlineN > 0 && c.OnlineN < c.TotalN {
		c.Hint = fmt.Sprintf("只有 %d/%d 个核心在线，性能受限", c.OnlineN, c.TotalN)
	}
	return c, nil
}

// splitZoneDump 把 thermal 的两段输出拆成类型列表和温度列表。
func splitZoneDump(out string) (types, temps []string, ok bool) {
	i := strings.Index(out, "@@TYPES@@")
	j := strings.Index(out, "@@TEMPS@@")
	if i < 0 || j < 0 || j <= i {
		return nil, nil, false
	}
	lines := func(s string) []string {
		var r []string
		for _, l := range strings.Split(s, "\n") {
			if v := strings.TrimSpace(l); v != "" {
				r = append(r, v)
			}
		}
		return r
	}
	return lines(out[i+len("@@TYPES@@") : j]), lines(out[j+len("@@TEMPS@@"):]), true
}

// splitCPUDump 拆出 cur / max / governor / online 四段。
func splitCPUDump(out string) (cur, mx, gov []string, online string) {
	lines := func(s string) []string {
		var r []string
		for _, l := range strings.Split(s, "\n") {
			if v := strings.TrimSpace(l); v != "" {
				r = append(r, v)
			}
		}
		return r
	}
	sec := func(name string) string {
		start := strings.Index(out, name)
		if start < 0 {
			return ""
		}
		rest := out[start+len(name):]
		if next := strings.Index(rest, "@@"); next >= 0 {
			rest = rest[:next]
		}
		return rest
	}
	cur = lines(sec("@@CUR@@"))
	mx = lines(sec("@@MAX@@"))
	gov = lines(sec("@@GOV@@"))
	if o := lines(sec("@@ONLINE@@")); len(o) > 0 {
		online = o[0]
	}
	return
}

// parseCPUList 解析 "0-3,6-7" 这种 CPU 在线列表。
func parseCPUList(s string) map[int]bool {
	out := map[int]bool{}
	if s == "" {
		return out
	}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			seg := strings.SplitN(part, "-", 2)
			lo := mustAtoi(seg[0])
			hi := mustAtoi(seg[1])
			for i := lo; i <= hi && i < 32; i++ {
				out[i] = true
			}
		} else {
			out[mustAtoi(part)] = true
		}
	}
	return out
}

// ---------------------------------------------------------------- 内存

var reMemInfo = regexp.MustCompile(`(?m)^(\w+):\s+(\d+)\s*kB`)

// collectMemDeep 用 MemAvailable 算真实压力，比「总-空闲」准得多
// （安卓大量内存会当缓存用，空闲低不代表紧张）。
func collectMemDeep() (*DeepMem, error) {
	raw := runText("cat /proc/meminfo", 4*time.Second)
	if raw == "" {
		return nil, fmt.Errorf("读不到 /proc/meminfo")
	}
	m := &DeepMem{}
	for _, x := range reMemInfo.FindAllStringSubmatch(raw, -1) {
		v, _ := strconv.ParseInt(x[2], 10, 64)
		switch x[1] {
		case "MemTotal":
			m.TotalKB = &v
		case "MemAvailable":
			m.AvailableKB = &v
		case "MemFree":
			m.FreeKB = &v
		case "SwapTotal":
			m.SwapTotalKB = &v
		case "SwapFree":
			m.SwapFreeKB = &v
		}
	}
	if m.TotalKB != nil && m.AvailableKB != nil && *m.TotalKB > 0 {
		used := int((*m.TotalKB - *m.AvailableKB) * 100 / *m.TotalKB)
		m.UsedPct = intPtr(used)
		if used >= 90 {
			m.Hint = fmt.Sprintf("真实可用内存只剩 %d%%，系统会开始杀后台", 100-used)
		}
	}
	return m, nil
}

// ---------------------------------------------------------------- 电源与屏幕

var (
	reWakefulness = regexp.MustCompile(`mWakefulness=(\w+)`)
	reRefresh     = regexp.MustCompile(`primaryRefreshRateRange=\[(\d+)`)
	reBrightness  = regexp.MustCompile(`mScreenBrightness=(-?\d+)`)
)

func collectPowerDeep() (*DeepPower, error) {
	p := &DeepPower{}
	if raw := runText("dumpsys power 2>/dev/null | grep -m1 mWakefulness=", 6*time.Second); raw != "" {
		if m := reWakefulness.FindStringSubmatch(raw); m != nil {
			p.Wakefulness = m[1]
			p.ScreenOn = boolPtr(m[1] == "Awake")
		}
	}
	if raw := runText("dumpsys display 2>/dev/null | grep -m1 primaryRefreshRateRange=", 6*time.Second); raw != "" {
		if m := reRefresh.FindStringSubmatch(raw); m != nil {
			f, _ := strconv.ParseFloat(m[1], 64)
			p.RefreshHz = intPtr(int(f))
		}
	}
	if v := strings.TrimSpace(runText("settings get system screen_brightness", 3*time.Second)); v != "" && v != "null" {
		if n, err := strconv.Atoi(v); err == nil {
			p.Brightness = intPtr(n)
		}
	}
	if v := strings.TrimSpace(runText("settings get global zen_mode", 3*time.Second)); v != "" && v != "null" {
		if n, err := strconv.Atoi(v); err == nil {
			p.ZenMode = intPtr(n)
		}
	}
	if p.Wakefulness == "Asleep" {
		p.Hint = "屏幕已灭（Asleep），部分后台任务会被系统冻结"
	}
	return p, nil
}

// ---------------------------------------------------------------- Root 方案

// collectRootDeep 分清到底是 Magisk 还是 KernelSU/APatch，SELinux 什么状态。
// 很多「命令不生效」最后都落在这两个上。
func collectRootDeep() (*DeepRoot, error) {
	// 六条探测合成一次 exec。magisk/ksud/apd 不存在时 sh 会往 stderr 吐
	// "not found"，统一 2>/dev/null 掉，避免污染值。
	const script = `echo "magisk=$(magisk -v 2>/dev/null)"; echo "ksud=$(ksud -V 2>/dev/null)"; echo "apd=$(apd -V 2>/dev/null)"; echo "enforce=$(getenforce 2>/dev/null)"; echo "su=$(command -v su 2>/dev/null)"; echo "uid=$(id -u 2>/dev/null)"`
	out := runText(script, 5*time.Second)
	kv := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "="); i > 0 {
			kv[line[:i]] = strings.TrimSpace(line[i+1:])
		}
	}

	r := &DeepRoot{}
	if v := kv["magisk"]; v != "" {
		r.Manager = "Magisk"
		r.Version = firstLine(v)
	}
	if v := kv["ksud"]; v != "" {
		if r.Manager == "" {
			r.Manager = "KernelSU"
			r.Version = firstLine(v)
		} else {
			r.Manager = "Magisk + KernelSU"
		}
	}
	if v := kv["apd"]; v != "" {
		if r.Manager == "" {
			r.Manager = "APatch"
			r.Version = firstLine(v)
		}
	}
	r.SELinux = kv["enforce"]
	r.SuPath = kv["su"]
	if id := kv["uid"]; id != "" {
		r.UidZero = boolPtr(id == "0")
	}
	if r.SELinux == "Permissive" {
		r.Hint = "SELinux 是 Permissive，权限检查和 Enforcing 不一样，很多命令能过但不代表真机允许"
	}
	if r.UidZero != nil && !*r.UidZero {
		r.Hint = "当前进程不是 root，大量功能会降级"
	}
	return r, nil
}

// ---------------------------------------------------------------- 系统指纹

func collectBuildDeep() (*DeepBuild, error) {
	// 六次 getprop 合成一次 exec，省掉 5 次进程启动。
	const script = `for k in ro.product.model ro.build.fingerprint ro.build.version.security_patch ro.boot.verifiedbootstate ro.boot.flash.locked ro.build.version.sdk; do echo "$k=$(getprop $k)"; done`
	out := runText(script, 5*time.Second)
	kv := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "="); i > 0 {
			kv[line[:i]] = strings.TrimSpace(line[i+1:])
		}
	}
	b := &DeepBuild{
		Model:         kv["ro.product.model"],
		Fingerprint:   kv["ro.build.fingerprint"],
		SecurityPatch: kv["ro.build.version.security_patch"],
		VerifiedBoot:  kv["ro.boot.verifiedbootstate"],
		FlashLocked:   kv["ro.boot.flash.locked"],
		SDK:           kv["ro.build.version.sdk"],
	}
	switch b.VerifiedBoot {
	case "green":
		b.Hint = "BL 验证通过（未解锁或已重新锁定）"
	case "orange":
		b.Hint = "BL 已解锁，系统完整性校验关闭"
	case "yellow":
		b.Hint = "自定义密钥签名，Bootloader 已重锁"
	}
	return b, nil
}

// ---------------------------------------------------------------- 应用清单

// collectPackagesDeep 三方应用数量 + 面板 App 自己的 targetSdk/权限。
func collectPackagesDeep() (*DeepPackages, error) {
	p := &DeepPackages{}
	raw := runText("pm list packages -3", 6*time.Second)
	if raw != "" {
		names := []string{}
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "package:") {
				names = append(names, strings.TrimPrefix(line, "package:"))
			}
		}
		n := len(names)
		p.ThirdPartyCount = intPtr(n)
		sort.Strings(names)
		if len(names) > 12 {
			names = names[:12]
		}
		p.Sample = names
	}
	dump := runText("dumpsys package com.hotspot.panel", 6*time.Second)
	if strings.Contains(dump, "Package [com.hotspot.panel]") {
		p.PanelInstalled = boolPtr(true)
		if m := regexp.MustCompile(`targetSdk=(\d+)`).FindStringSubmatch(dump); m != nil {
			p.PanelTargetSDK = intPtr(mustAtoi(m[1]))
		}
	} else {
		p.PanelInstalled = boolPtr(false)
		if raw != "" {
			p.Hint = "面板 App 还没装：报时只能走 tinyplay 或通知音，权限按钮也点不了"
		}
	}
	return p, nil
}

// ---------------------------------------------------------------- 小工具

// firstCSV 取逗号分隔属性里的第一段非空值。
func firstCSV(s string) string {
	for _, part := range strings.Split(s, ",") {
		if v := strings.TrimSpace(part); v != "" && !strings.EqualFold(v, "unknown") {
			return v
		}
	}
	return ""
}

func mustAtoi(s string) int {
	s = strings.TrimSpace(s)
	n, _ := strconv.Atoi(s)
	return n
}

func intPtrAtoll(s string) *int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return &n
}

// ---------------------------------------------------------------- mock

func mockDeep() DeepDiag {
	d := DeepDiag{OK: true, At: time.Now().Format("15:04:05"), CostMS: 120, Timing: map[string]int64{
		"audio": 8, "dns": 6, "route": 12, "traffic": 5, "policy": 4, "wifi": 9,
		"thermal": 11, "battery": 5, "cell": 7, "cpu": 10, "mem": 3, "power": 8,
		"root": 6, "build": 7, "packages": 15,
	}}
	d.Audio = &DeepAudio{Stream: "MUSIC", Volume: intPtr(10), Max: intPtr(15), Muted: false,
		ZenMode: intPtr(0), ZenText: "关闭", RingerMode: "normal"}
	d.DNS = &DeepDNS{PrivateMode: "off", Servers: []string{"192.168.1.1", "8.8.8.8"}, DefaultNet: "100"}
	d.Route = &DeepRoute{DefaultIface: "wlan0", Gateway: "192.168.1.1", Entries: []RouteEntry{
		{Iface: "wlan0", IP: "192.168.1.23", Prefix: "24", MTU: intPtr(1500), Default: true},
		{Iface: "ap0", IP: "192.168.43.1", Prefix: "24", MTU: intPtr(1500)},
	}}
	d.Traffic = &DeepTraffic{Available: true, Top: []UIDTraffic{
		{UID: 10234, RxByte: 52428800, TxByte: 8388608, Total: 60817408},
		{UID: 10111, RxByte: 10485760, TxByte: 1048576, Total: 11534336},
	}}
	d.Policy = &DeepPolicy{RestrictBackground: boolPtr(false), LowPower: boolPtr(false)}
	d.WifiLink = &DeepWifiLink{SSID: "home-5g", BSSID: "aa:bb:cc:dd:ee:ff", Standard: "802.11ac (WiFi 5)",
		RSSI: intPtr(-55), LinkMbps: intPtr(433), TxMbps: intPtr(433), FreqMHz: intPtr(5180), Channel: intPtr(36)}
	d.Thermal = &DeepThermal{Status: intPtr(0), StatusT: "正常", Zones: []ZoneTemp{
		{Name: "CPU", Value: 39.8, Type: 0},
		{Name: "BATTERY", Value: 33.4, Type: 2},
	}}
	d.Battery = &DeepBattery{Health: "良好", Technology: "Li-ion", VoltageMV: intPtr(3893), CycleCount: intPtr(412)}
	d.Cell = &DeepCell{NetworkType: "LTE", Operator: "CHN-UNICOM", CI: func() *int64 { v := int64(123456789); return &v }(),
		PCI: intPtr(120), TAC: intPtr(5678), EARFCN: intPtr(1650), Band: "B3 (1800)", NRState: "5G 受限（NSA）",
		SSRsrp: intPtr(-95), SSSinr: intPtr(8), Roaming: boolPtr(false)}
	d.CPUFreq = &DeepCPUFreq{Governor: "schedutil", OnlineN: 8, TotalN: 8, Cores: []CPUFreq{
		{CPU: 0, CurKHz: 1804800, MaxKHz: 2841600, Online: true},
		{CPU: 1, CurKHz: 1804800, MaxKHz: 2841600, Online: true},
	}}
	d.Mem = &DeepMem{TotalKB: func() *int64 { v := int64(7864320); return &v }(),
		AvailableKB: func() *int64 { v := int64(3145728); return &v }(), UsedPct: intPtr(60)}
	d.Power = &DeepPower{Wakefulness: "Awake", ScreenOn: boolPtr(true), RefreshHz: intPtr(90), Brightness: intPtr(120)}
	d.Root = &DeepRoot{Manager: "APatch", Version: "638bc76", SELinux: "Enforcing", SuPath: "/system/bin/su", UidZero: boolPtr(true)}
	d.Build = &DeepBuild{Model: "KB2000", Fingerprint: "OnePlus/KB2000/OnePlus8T:11/RKQ1.201112.002:user/release-keys",
		SecurityPatch: "2022-10-05", VerifiedBoot: "orange", FlashLocked: "0", SDK: "30"}
	d.Packages = &DeepPackages{ThirdPartyCount: intPtr(87), Sample: []string{"com.tencent.mm", "com.taobao.taobao"},
		PanelInstalled: boolPtr(true), PanelTargetSDK: intPtr(33)}
	return d
}
