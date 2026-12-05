package main

import (
	"strings"
	"sync"
	"time"
)

type textCache struct {
	val string
	at  time.Time
	has bool
}

func (c *textCache) get(ttl time.Duration, fn func() string) string {
	if c.has && time.Since(c.at) < ttl {
		return c.val
	}
	c.val = fn()
	c.at = time.Now()
	c.has = true
	return c.val
}

// Collector 负责跑命令并把文本解析成结构体，带 TTL 缓存避免每帧重复执行慢命令。
type Collector struct {
	caps Caps

	tWifiDump   textCache
	tWifiStatus textCache
	tTether     textCache
	tBattery    textCache
	tMeminfo    textCache
	tLoadavg    textCache
	tStorage    textCache
	tCpuFreq    textCache
	tThermal    textCache
	tProcNet    textCache
	tIpSLink    textCache
	tNeigh      textCache
	tCell       textCache
	tSignal     textCache
	tStations   textCache

	hotIf ifaceState
}

// ifaceState 缓存运行时补探到的热点接口。
// 导入时热点没开（很常见）就探不到口，之后用户开了热点，进程也得知晓，
// 不能要求重启面板才能认出 wlan1。
type ifaceState struct {
	mu   sync.Mutex
	name string
	ip   string
	at   time.Time
	seen bool
}

// HotspotIface 返回当前热点接口与它的 IP。
// 启动时探测成功就一直用；探测失败（热点没开）则每 20 秒重探一次。
func (c *Collector) HotspotIface(now time.Time) (string, string) {
	if validIface(c.caps.Iface) {
		return c.caps.Iface, c.caps.IfaceIP
	}
	c.hotIf.mu.Lock()
	defer c.hotIf.mu.Unlock()
	if c.hotIf.seen {
		// 探到热点口才缓存 20 秒；探不到只缓存 3 秒。
		// 原来不管探没探到都压 20 秒：热点刚被拉起来时，前面那次"没探到"
		// 还挂在缓存里，于是 applyRouterPolicy / applyQoS 一边看着 wlan1
		// 明明有 IP，一边回"未识别热点接口，策略未下发"——白名单、隔离、
		// 端口转发全都没落地。
		ttl := 3 * time.Second
		if validIface(c.hotIf.name) {
			ttl = 20 * time.Second
		}
		if now.Sub(c.hotIf.at) < ttl {
			return c.hotIf.name, c.hotIf.ip
		}
	}
	name, ip := detectHotspotIface()
	c.hotIf.name, c.hotIf.ip, c.hotIf.at, c.hotIf.seen = name, ip, now, true
	return name, ip
}

// InvalidateHotspotIface 丢掉接口探测缓存。
// 开/关/重启热点后调用：新接口出现的瞬间就要能被看见，不能等缓存过期。
func (c *Collector) InvalidateHotspotIface() {
	c.hotIf.mu.Lock()
	c.hotIf.seen = false
	c.hotIf.name, c.hotIf.ip = "", ""
	c.hotIf.mu.Unlock()
}

func NewCollector() *Collector {
	return &Collector{caps: probeCaps(false)}
}

func (c *Collector) CollectDevice() Device {
	dev := Device{
		Model:   c.caps.Model,
		Brand:   c.caps.Brand,
		Android: c.caps.Android,
		SDK:     c.caps.SDK,
	}
	dev.Battery = parseBattery(c.tBattery.get(8*time.Second, func() string {
		return runText("dumpsys battery", 8*time.Second)
	}))
	dev.Memory = parseMeminfo(c.tMeminfo.get(4*time.Second, func() string {
		return runText("cat /proc/meminfo", 5*time.Second)
	}))
	dev.Storage = parseStorage(c.tStorage.get(20*time.Second, func() string {
		return runText("df -k /data", 8*time.Second)
	}))
	dev.CPU = parseCPU(c.tCpuFreq.get(4*time.Second, func() string {
		return runText("cat /sys/devices/system/cpu/cpu*/cpufreq/scaling_cur_freq 2>/dev/null", 6*time.Second)
	}))
	dev.Thermal = parseThermal(c.tThermal.get(8*time.Second, func() string {
		return runText(
			`for z in /sys/class/thermal/thermal_zone*; do t=$(cat $z/type 2>/dev/null); v=$(cat $z/temp 2>/dev/null); [ -n "$t" ] && [ -n "$v" ] && echo "$t:$v"; done`,
			8*time.Second)
	}))
	dev.Load = parseLoadavg(c.tLoadavg.get(4*time.Second, func() string {
		return runText("cat /proc/loadavg; cat /proc/uptime", 5*time.Second)
	}))
	return dev
}

func (c *Collector) CollectUpstream() Upstream {
	up := Upstream{Type: "none"}

	status := c.tWifiStatus.get(6*time.Second, func() string {
		return runCmd("cmd wifi status", 8*time.Second).Text()
	})
	dump := c.tWifiDump.get(8*time.Second, func() string {
		return runText("dumpsys wifi", 12*time.Second)
	})

	wifi := parseWifiInfo(dump)
	if strings.Contains(status, "Wifi is enabled") || strings.Contains(status, "Wi-Fi is enabled") {
		wifi.Enabled = boolPtr(true)
	}
	// cmd wifi status 的格式因 ROM 而异，做一层兜底解析
	if match := reCmdConnected.FindStringSubmatch(status); match != nil {
		ssid := match[2]
		if ssid == "" {
			ssid = match[3]
		}
		if ssid != "" && ssid != "null" {
			wifi.SSID = strings.TrimSpace(ssid)
		}
	}
	if match := reCmdRSSI.FindStringSubmatch(status); match != nil {
		if v, ok := atoi(match[1]); ok {
			wifi.RSSI = intPtr(v)
		}
	}
	if match := reCmdFreq.FindStringSubmatch(status); match != nil {
		if v, ok := atoi(match[1]); ok {
			wifi.FreqMHz = intPtr(v)
			wifi.Band = bandLabel(nil, wifi.FreqMHz)
		}
	}
	up.Wifi = wifi

	cellText := c.tCell.get(15*time.Second, func() string {
		return runText(
			`getprop gsm.network.type; getprop gsm.operator.alpha; getprop gsm.sim.state`,
			8*time.Second)
	})
	cell := parseCellular(cellText)
	signalText := c.tSignal.get(10*time.Second, func() string {
		return runText(`dumpsys telephony.registry 2>/dev/null | grep -E "mSignalStrength|mDataNetworkType" | head -2`, 10*time.Second)
	})
	cell.Level, cell.Dbm = parseSignalLevel(signalText)
	if cell.NetworkType == "" {
		if match := reDataNetwork.FindStringSubmatch(signalText); match != nil && match[1] != "UNKNOWN" {
			cell.NetworkType = match[1]
		}
	}
	up.Cellular = cell

	switch {
	case wifi.SSID != "" && !strings.EqualFold(wifi.SSID, "unknown"):
		up.Type = "wifi"
	case cell.NetworkType != "" || cell.Operator != "":
		up.Type = "cellular"
	}
	return up
}

// CollectCounters 返回所有接口的累计字节数，优先 /proc/net/dev（只读文件，最快）。
func (c *Collector) CollectCounters() map[string]Counter {
	text := c.tProcNet.get(2*time.Second, func() string {
		return runText("cat /proc/net/dev", 4*time.Second)
	})
	return parseProcNetDev(text)
}

func (c *Collector) CollectRawClients(iface string) RawClients {
	raw := RawClients{}

	tetherText := c.tTether.get(8*time.Second, func() string {
		return runText("dumpsys tethering", 12*time.Second)
	})
	raw.Tether = parseTetherClients(tetherText)

	neighText := c.tNeigh.get(4*time.Second, func() string {
		return runText("ip neigh", 6*time.Second)
	})
	for _, row := range parseNeigh(neighText) {
		if iface != "" && row.Iface != iface {
			continue
		}
		raw.Neigh = append(raw.Neigh, row)
	}

	if validIface(iface) && c.caps.Capabilities.PerClientTraffic {
		stationText := c.tStations.get(4*time.Second, func() string {
			return runText("iw dev "+iface+" station dump 2>/dev/null", 8*time.Second)
		})
		raw.Stations = parseStation(stationText)
	}
	return raw
}

// readSoftapXML 优先从系统明文 XML 读热点配置：
// SSID / 密码 / 频段 / 最大客户端 / 自动关闭都在这里，比 dumpsys 全得多。
func readSoftapXML() *SoftapDetail {
	for _, p := range softapXMLPaths {
		raw := runText("cat "+p+" 2>/dev/null", 6*time.Second)
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if d := parseSoftapXML(raw); d != nil {
			return d
		}
	}
	return nil
}

func (c *Collector) CollectHotspot(iface, ifaceIP string, clientCount int) Hotspot {
	hot := Hotspot{Iface: iface, IP: ifaceIP, Clients: clientCount}

	dump := c.tWifiDump.get(8*time.Second, func() string {
		return runText("dumpsys wifi", 12*time.Second)
	})
	state, ssid, bandCode, apIface := parseSoftap(dump)
	// 热点配置优先读系统明文 XML（真机上信息最全，含密码与自动关闭）；
	// 读不到再退回解析 dumpsys（大块或逐行格式）。
	if sys := readSoftapXML(); sys != nil {
		hot.Sys = sys
	} else {
		hot.Sys = parseSoftapDetail(dump)
	}
	if ssid != "" {
		hot.SSID = ssid
	}
	// dumpsys 里读不到 SSID 时用系统 XML 的配置值兜底：热点开着却显示空名字，
	// 面板上根本认不出这是哪个热点。
	if hot.SSID == "" && hot.Sys != nil {
		hot.SSID = hot.Sys.SSID
	}
	hot.Band = bandLabel(bandCode, nil)
	if hot.Band == "" && hot.Sys != nil {
		hot.Band = hot.Sys.Band
	}
	if apIface != "" && !validIface(iface) {
		hot.Iface = apIface
	}

	tetherText := c.tTether.get(8*time.Second, func() string {
		return runText("dumpsys tethering", 12*time.Second)
	})
	tetherActive := parseTetherState(tetherText)

	switch {
	case state != "":
		switch state {
		case "ENABLED", "AP_ENABLED", "STARTED", "ENABLING", "ON":
			hot.Active = boolPtr(true)
		case "DISABLED", "CLOSED", "DISABLING", "OFF":
			hot.Active = boolPtr(false)
		}
	case tetherActive != nil:
		hot.Active = tetherActive
	case validIface(iface) && ifaceIP != "":
		hot.Active = boolPtr(true)
	}

	// 三种来源都没结论时按"没开"处理，别把 null 丢给面板显示"未知"。
	// 判断依据是：热点真开着，一定有个白名单里的热点口（wlan1/ap0/softap0…）
	// 带地址；探测不到就说明没有热点口。真开了但状态读不到的情况，
	// 上面的 dumpsys state 分支会先命中。
	if hot.Active == nil {
		hot.Active = boolPtr(false)
	}

	if hot.Active != nil && *hot.Active {
		hot.Clients = clientCount
	}
	return hot
}

// quickHotspotActive 用最便宜的方式判断热点开没开：热点接口上有没有 IPv4 地址。
//
// 不用 dumpsys wifi（一次 12 秒、还带一堆解析歧义）。安卓开热点时会把
// 192.168.43.1 这类地址配到 wlan1/ap0 上，关了就没了，读一个文件就够。
func (c *Collector) quickHotspotActive() (bool, bool) {
	out := runText(`ip -o -4 addr show 2>/dev/null | grep -E "wlan[0-9]|ap[0-9]|softap"`, 6*time.Second)
	if strings.TrimSpace(out) == "" {
		// 命令本身失败（老 ROM 没有 ip）就别下结论
		if runCmd("command -v ip", 4*time.Second).Code != 0 {
			return false, false
		}
		return false, true
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "192.168.43.") || strings.Contains(line, "192.168.42.") ||
			strings.Contains(line, "192.168.44.") || strings.Contains(line, "192.168.49.") {
			return true, true
		}
	}
	return false, true
}
