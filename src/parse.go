package main

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------- data types

type Battery struct {
	Percent     *int     `json:"percent"`
	Temperature *float64 `json:"temperature"`
	VoltageMV   *int     `json:"voltage_mv"`
	Status      string   `json:"status"`
	Charging    *bool    `json:"charging"`
}

type Memory struct {
	TotalMB *int     `json:"total_mb"`
	UsedMB  *int     `json:"used_mb"`
	AvailMB *int     `json:"avail_mb"`
	Percent *float64 `json:"percent"`
}

type Storage struct {
	TotalGB *float64 `json:"total_gb"`
	UsedGB  *float64 `json:"used_gb"`
	Percent *int     `json:"percent"`
}

type CPU struct {
	Cores      int   `json:"cores"`
	AvgMHz     *int  `json:"avg_mhz"`
	MaxMHz     *int  `json:"max_mhz"`
	PerCoreMHz []int `json:"per_core_mhz"`
}

type ThermalZone struct {
	Zone string  `json:"zone"`
	Temp float64 `json:"temp"`
}

type Thermal struct {
	Max     *float64      `json:"max"`
	Hottest string        `json:"hottest"`
	Zones   []ThermalZone `json:"zones"`
}

type Load struct {
	Load1   *float64 `json:"load1"`
	Load5   *float64 `json:"load5"`
	Load15  *float64 `json:"load15"`
	UptimeS *int64   `json:"uptime_s"`
}

type Device struct {
	Model   string  `json:"model"`
	Brand   string  `json:"brand"`
	Android string  `json:"android"`
	SDK     string  `json:"sdk"`
	Battery Battery `json:"battery"`
	Memory  Memory  `json:"memory"`
	Storage Storage `json:"storage"`
	CPU     CPU     `json:"cpu"`
	Thermal Thermal `json:"thermal"`
	Load    Load    `json:"load"`
}

type WifiUp struct {
	SSID     string `json:"ssid"`
	RSSI     *int   `json:"rssi"`
	LinkMbps *int   `json:"link_mbps"`
	FreqMHz  *int   `json:"freq_mhz"`
	Band     string `json:"band"`
	Enabled  *bool  `json:"enabled"`
}

type Cellular struct {
	NetworkType string `json:"network_type"`
	Operator    string `json:"operator"`
	Level       *int   `json:"level"`
	Dbm         *int   `json:"dbm"`
}

type Upstream struct {
	Type     string   `json:"type"`
	Wifi     WifiUp   `json:"wifi"`
	Cellular Cellular `json:"cellular"`
}

type Total struct {
	RxBps   *int64 `json:"rx_bps"`
	TxBps   *int64 `json:"tx_bps"`
	RxTotal *int64 `json:"rx_total"`
	TxTotal *int64 `json:"tx_total"`
}

type Hotspot struct {
	Active   *bool         `json:"active"`
	Sys      *SoftapDetail `json:"sys"`
	Iface    string        `json:"iface"`
	IP       string        `json:"ip"`
	SSID     string        `json:"ssid"`
	Band     string        `json:"band"`
	Security string        `json:"security"`
	Clients  int           `json:"clients"`
	UptimeS  *int64        `json:"uptime_s"`
	Total    Total         `json:"total"`
}

// SoftapDetail 是「系统当前热点配置」。
// 它和面板上的模块配置是两回事：模块写 config，系统按自己的表跑。
//
// 数据来源有三个，优先级从高到低：
//  1. WifiConfigStoreSoftAp.xml —— Android 11+ 的明文配置，字段最全（含密码、自动关闭）
//  2. dumpsys wifi 的逐行格式（ColorOS/一加等 ROM 用这种：mApConfig.SoftApConfiguration.SSID: xxx）
//  3. dumpsys wifi 的 SoftApConfiguration{...} 大块格式（AOSP 原生/模拟器）
type SoftapDetail struct {
	SSID         string `json:"ssid"`
	Band         string `json:"band"`
	BandCode     int    `json:"band_code"`
	Security     string `json:"security"`
	SecCode      int    `json:"security_code"`
	Pass         string `json:"pass,omitempty"` // 明文密码，仅本机面板可见
	HasPass      bool   `json:"has_password"`
	Hidden       bool   `json:"hidden"`
	Channel      int    `json:"channel"`
	MaxClients   int    `json:"max_clients"`
	AutoShutdown bool   `json:"auto_shutdown"`
	ShutdownSec  int64  `json:"shutdown_sec"`
	Source       string `json:"source"`      // xml / lines / block
	Fingerprint  string `json:"fingerprint"` // 密码指纹：能看出系统侧密码变没变
}

type Client struct {
	MAC           string `json:"mac"`
	IP            string `json:"ip"`
	Hostname      string `json:"hostname"`
	Vendor        string `json:"vendor"`
	Iface         string `json:"iface"`
	RSSI          *int   `json:"rssi"`
	SignalBars    *int   `json:"signal_bars"`
	OnlineS       *int64 `json:"online_s"`
	InactiveMS    *int   `json:"inactive_ms"`
	RxBps         *int64 `json:"rx_bps"`
	TxBps         *int64 `json:"tx_bps"`
	RxTotal       *int64 `json:"rx_total"`
	TxTotal       *int64 `json:"tx_total"`
	State         string `json:"state"`
	Blocked       bool   `json:"blocked"`
	LimitDownKbps int    `json:"limit_down_kbps"`
	LimitUpKbps   int    `json:"limit_up_kbps"`
	Name          string `json:"name"`
	IsNew         bool   `json:"is_new"`
	FirstSeenS    *int64 `json:"first_seen_s"`

	// 流量账（来自 iptables 计数链，和 /sys 的瞬时速率是两套口径）
	TodayUp   int64 `json:"today_up"`
	TodayDown int64 `json:"today_down"`
	TotalUp   int64 `json:"total_up"`
	TotalDown int64 `json:"total_down"`
}

type Counter struct {
	RxBytes int64
	TxBytes int64
}

type TetherClient struct {
	MAC      string
	IP       string
	Hostname string
	Type     string
}

type NeighEntry struct {
	IP    string
	Iface string
	MAC   string
	State string
}

type Station struct {
	MAC        string
	RxBytes    *int64
	TxBytes    *int64
	RSSI       *int
	InactiveMS *int
	ConnectedS *int
}

type RawClients struct {
	Tether   []TetherClient
	Neigh    []NeighEntry
	Stations []Station
}

// ---------------------------------------------------------------- helpers

func atoi(text string) (int, bool) {
	value, err := strconv.Atoi(strings.TrimSpace(text))
	return value, err == nil
}

func atof(text string) (float64, bool) {
	value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	return value, err == nil
}

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }
func int64Ptr(v int64) *int64     { return &v }

var (
	reBatteryKV        = regexp.MustCompile(`^\s+(.+?)\s*:\s*(.*)$`)
	reThermal          = regexp.MustCompile(`^(.+):(\d+)$`)
	reNonTempZone      = regexp.MustCompile(`(^|[-_])(vbat|ibat|bcl|vph|soc)`)
	reStorageUse       = regexp.MustCompile(`(\d+)%\s+/data`)
	reIfaceStart       = regexp.MustCompile(`^\d+:\s+([\w@.\-]+):`)
	reWifiSSID         = regexp.MustCompile(`SSID:\s*("([^"]*)"|([^,\s]+))`)
	reWifiRSSI         = regexp.MustCompile(`RSSI:\s*([-+]?\d+)`)
	reWifiLink         = regexp.MustCompile(`Link speed:\s*(\d+)Mbps`)
	reWifiFreq         = regexp.MustCompile(`Frequency:\s*(\d+)MHz`)
	reWifiState        = regexp.MustCompile(`Supplicant state:\s*(\w+)`)
	reSoftapState      = regexp.MustCompile(`mSoftApState:\s*\d+\s*\(?([A-Z_]+)\)?`)
	reSoftapSSID       = regexp.MustCompile(`(?s)SoftApConfiguration\{.*?(?:ssid|mSsid)=("([^"]*)"|([^,\s}]+))`)
	reSoftapBand       = regexp.MustCompile(`(?s)SoftApConfiguration\{.*?band=(\d)`)
	reSoftapIface      = regexp.MustCompile(`mSoftApInterfaceName:\s*(\S+)`)
	reCmdConnected     = regexp.MustCompile(`connected to\s+("([^"]*)"|([^\s,]+))`)
	reCmdRSSI          = regexp.MustCompile(`Wifi RSSI:\s*([-+]?\d+)`)
	reCmdFreq          = regexp.MustCompile(`Wifi frequency:\s*(\d+)`)
	reClientBlock      = regexp.MustCompile(`(?s)ClientInfo\{(.*?)\}`)
	reClientMac        = regexp.MustCompile(`macAddress=['"]?([0-9a-fA-F:]{17})`)
	reClientIP         = regexp.MustCompile(`ipAddress=['"]?([0-9a-fA-F:.]+)`)
	reClientHost       = regexp.MustCompile(`hostname=['"]?([^,'"]*)`)
	reClientType       = regexp.MustCompile(`tetheringType=(\w+)`)
	reNeighEntry       = regexp.MustCompile(`([\d.]+)\s+dev\s+(\S+)\s+(?:lladdr\s+([0-9a-fA-F:]{17})\s+)?(\w+)`)
	reStationRx        = regexp.MustCompile(`rx bytes:\s*(\d+)`)
	reStationTx        = regexp.MustCompile(`tx bytes:\s*(\d+)`)
	reStationSignal    = regexp.MustCompile(`signal:\s*([-+]?\d+)`)
	reStationInactive  = regexp.MustCompile(`inactive time:\s*(\d+)`)
	reStationConnected = regexp.MustCompile(`connected time:\s*(\d+)`)
	reSignalLevel      = regexp.MustCompile(`level=(\d)`)
	reDataNetwork      = regexp.MustCompile(`mDataNetworkType=(\w+)`)
)

var ouiVendor = map[string]string{
	"f0:18:98": "Apple", "8c:85:90": "Apple", "a4:83:e7": "Apple",
	"f4:f5:d8": "Apple", "dc:2c:6e": "Apple",
	"34:a3:95": "Samsung", "78:1f:db": "Samsung", "8c:77:12": "Samsung",
	"bc:14:85": "Samsung", "f8:04:2e": "Samsung",
	"00:e0:fc": "Huawei", "48:46:fb": "Huawei", "78:f5:fd": "Huawei",
	"34:ce:00": "Xiaomi", "64:b4:73": "Xiaomi", "78:11:dc": "Xiaomi",
	"30:5a:3a": "OPPO", "94:65:2d": "OPPO",
	"00:1b:21": "Intel", "34:13:e8": "Intel",
	"50:c7:bf": "TP-Link", "14:cc:20": "TP-Link",
	"00:e0:4c": "Realtek", "00:0c:43": "MediaTek", "00:03:7f": "Qualcomm",
	"b8:27:eb": "Raspberry Pi", "dc:a6:32": "Raspberry Pi", "e4:5f:01": "Raspberry Pi",
	"00:1a:11": "Google", "3c:5a:b4": "Google",
}

func vendorOf(mac string) string {
	if len(mac) < 8 {
		return ""
	}
	return ouiVendor[strings.ToLower(mac[:8])]
}

func signalBars(rssi *int) *int {
	if rssi == nil {
		return nil
	}
	bars := 0
	switch {
	case *rssi >= -55:
		bars = 4
	case *rssi >= -67:
		bars = 3
	case *rssi >= -78:
		bars = 2
	case *rssi >= -88:
		bars = 1
	}
	return &bars
}

func bandLabel(bandCode *int, freqMHz *int) string {
	if bandCode != nil {
		switch *bandCode {
		case 1:
			return "2.4 GHz"
		case 2:
			return "5 GHz"
		case 3:
			return "6 GHz"
		}
	}
	if freqMHz != nil {
		switch {
		case *freqMHz < 2500:
			return "2.4 GHz"
		case *freqMHz < 5925:
			return "5 GHz"
		default:
			return "6 GHz"
		}
	}
	return ""
}

var batteryStatus = map[int]string{1: "未知", 2: "充电中", 3: "放电中", 4: "未充电", 5: "已充满"}

// ---------------------------------------------------------------- parsers

func parseBattery(text string) Battery {
	fields := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if match := reBatteryKV.FindStringSubmatch(line); match != nil {
			fields[strings.TrimSpace(match[1])] = strings.TrimSpace(match[2])
		}
	}

	bat := Battery{}
	if level, ok := atoi(fields["level"]); ok {
		scale, okScale := atoi(fields["scale"])
		if !okScale || scale == 0 {
			scale = 100
		}
		bat.Percent = intPtr(level * 100 / scale)
	}
	if temp, ok := atof(fields["temperature"]); ok {
		if temp > 100 {
			temp /= 10
		}
		bat.Temperature = floatPtr(round1(temp))
	}
	if volt, ok := atoi(fields["voltage"]); ok {
		bat.VoltageMV = intPtr(volt)
	}
	if code, ok := atoi(fields["status"]); ok {
		bat.Status = batteryStatus[code]
	}
	if fields["AC powered"] == "true" || fields["USB powered"] == "true" || fields["Wireless powered"] == "true" {
		bat.Charging = boolPtr(true)
	} else if fields["AC powered"] == "false" || fields["USB powered"] == "false" {
		bat.Charging = boolPtr(false)
	}
	return bat
}

func boolPtr(v bool) *bool { return &v }

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}

func parseMeminfo(text string) Memory {
	mem := Memory{}
	var totalKB, availKB int
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) > 1 {
				totalKB, _ = atoi(fields[1])
			}
		}
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) > 1 {
				availKB, _ = atoi(fields[1])
			}
		}
	}
	if totalKB <= 0 {
		return mem
	}
	usedKB := totalKB - availKB
	mem.TotalMB = intPtr(totalKB / 1024)
	mem.UsedMB = intPtr(usedKB / 1024)
	mem.AvailMB = intPtr(availKB / 1024)
	mem.Percent = floatPtr(round1(float64(usedKB) * 100 / float64(totalKB)))
	return mem
}

func parseLoadavg(text string) Load {
	load := Load{}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) >= 1 {
		fields := strings.Fields(lines[0])
		if len(fields) >= 3 {
			if v, ok := atof(fields[0]); ok {
				load.Load1 = floatPtr(v)
			}
			if v, ok := atof(fields[1]); ok {
				load.Load5 = floatPtr(v)
			}
			if v, ok := atof(fields[2]); ok {
				load.Load15 = floatPtr(v)
			}
		}
	}
	if len(lines) >= 2 {
		fields := strings.Fields(lines[1])
		if len(fields) >= 1 {
			if v, ok := atof(fields[0]); ok {
				load.UptimeS = int64Ptr(int64(v))
			}
		}
	}
	return load
}

func parseCPU(text string) CPU {
	cpu := CPU{}
	var mhz []int
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if khz, err := strconv.Atoi(line); err == nil && khz > 0 {
			mhz = append(mhz, khz/1000)
		}
	}
	if len(mhz) == 0 {
		return cpu
	}
	cpu.Cores = len(mhz)
	cpu.PerCoreMHz = mhz
	sum := 0
	max := 0
	for _, v := range mhz {
		sum += v
		if v > max {
			max = v
		}
	}
	cpu.AvgMHz = intPtr(sum / len(mhz))
	cpu.MaxMHz = intPtr(max)
	return cpu
}

func parseThermal(text string) Thermal {
	thermal := Thermal{}
	for _, line := range strings.Split(text, "\n") {
		match := reThermal.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		// 这批 zone 名是电池的电压/电流/电量档位（vbat / ibat / bcl / vph / soc），
		// 值根本不是温度：ppm8150b-vbat-lvl0 的 3836 若按温度除以 10 就成了
		// 383.6℃，soc=74 还会被当成 74℃ 抢走「最高温」。
		if reNonTempZone.MatchString(strings.ToLower(match[1])) {
			continue
		}
		raw, err := strconv.ParseFloat(match[2], 64)
		if err != nil || raw < 0 {
			continue
		}
		temp := raw
		switch {
		case raw >= 10000:
			temp = raw / 1000
		case raw >= 200:
			temp = raw / 10
		}
		// 手机任何一颗传感器的合理区间都是 -40~120℃；
		// 单位猜错的值（例：3836→383.6）在这里被挡掉，避免污染最高温。
		if temp < -40 || temp > 120 {
			continue
		}
		thermal.Zones = append(thermal.Zones, ThermalZone{Zone: match[1], Temp: round1(temp)})
	}
	if len(thermal.Zones) == 0 {
		return thermal
	}
	hot := thermal.Zones[0]
	for _, zone := range thermal.Zones {
		if zone.Temp > hot.Temp {
			hot = zone
		}
	}
	thermal.Max = floatPtr(hot.Temp)
	thermal.Hottest = hot.Zone
	if len(thermal.Zones) > 8 {
		thermal.Zones = thermal.Zones[:8]
	}
	return thermal
}

// parseStorage 不认挂载点。大部分机型 `df -k /data` 的 Mounted on 是 /data，
// 但 overlay / A-B 分区或改过挂载的 ROM 会显示别的路径（真机上出现过
// /system/etc/hosts），按 "/data" 匹配就会得到空值。这里只认数据行本身：
// 第一列是 /dev/ 设备、六个字段以上、第五列带 %。
func parseStorage(text string) Storage {
	storage := Storage{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || !strings.HasPrefix(fields[0], "/dev/") {
			continue
		}
		totalKB, okTotal := atoi(fields[1])
		usedKB, okUsed := atoi(fields[2])
		percent, okPct := atoi(strings.TrimSuffix(fields[4], "%"))
		if !okTotal || !okUsed || !okPct || totalKB <= 0 {
			continue
		}
		storage.TotalGB = floatPtr(round1(float64(totalKB) / 1024 / 1024))
		storage.UsedGB = floatPtr(round1(float64(usedKB) / 1024 / 1024))
		storage.Percent = intPtr(percent)
		return storage
	}
	// 兜底：老式一行一条、Mounted on 就是 /data 的 df 输出
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, "/data") {
			continue
		}
		match := reStorageUse.FindStringSubmatch(line)
		fields := strings.Fields(line)
		if match == nil || len(fields) < 4 {
			continue
		}
		totalKB, _ := atoi(fields[1])
		usedKB, _ := atoi(fields[2])
		storage.TotalGB = floatPtr(round1(float64(totalKB) / 1024 / 1024))
		storage.UsedGB = floatPtr(round1(float64(usedKB) / 1024 / 1024))
		percent, _ := atoi(match[1])
		storage.Percent = intPtr(percent)
		return storage
	}
	return storage
}

func parseProcNetDev(text string) map[string]Counter {
	result := map[string]Counter{}
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, ":") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		name := strings.TrimSpace(parts[0])
		if name == "" || name == "lo" || strings.Contains(parts[0], "|") {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) < 16 {
			continue
		}
		rx, _ := strconv.ParseInt(fields[0], 10, 64)
		tx, _ := strconv.ParseInt(fields[8], 10, 64)
		result[name] = Counter{RxBytes: rx, TxBytes: tx}
	}
	return result
}

func parseIpSLink(text string) map[string]Counter {
	result := map[string]Counter{}
	lines := strings.Split(text, "\n")
	cur := ""
	for i, line := range lines {
		if match := reIfaceStart.FindStringSubmatch(line); match != nil {
			cur = match[1]
			result[cur] = Counter{}
			continue
		}
		if cur == "" || i+1 >= len(lines) {
			continue
		}
		stat := result[cur]
		if strings.HasPrefix(line, "RX:") && stat.RxBytes == 0 {
			fields := strings.Fields(lines[i+1])
			if len(fields) >= 2 {
				value, _ := strconv.ParseInt(fields[0], 10, 64)
				stat.RxBytes = value
				result[cur] = stat
			}
		}
		if strings.HasPrefix(line, "TX:") && stat.TxBytes == 0 {
			fields := strings.Fields(lines[i+1])
			if len(fields) >= 2 {
				value, _ := strconv.ParseInt(fields[0], 10, 64)
				stat.TxBytes = value
				result[cur] = stat
			}
		}
	}
	return result
}

func parseWifiInfo(text string) WifiUp {
	info := WifiUp{}
	if match := reWifiSSID.FindStringSubmatch(text); match != nil {
		ssid := match[2]
		if ssid == "" {
			ssid = match[3]
		}
		info.SSID = strings.TrimSpace(ssid)
	}
	if match := reWifiRSSI.FindStringSubmatch(text); match != nil {
		if v, ok := atoi(match[1]); ok {
			info.RSSI = intPtr(v)
		}
	}
	if match := reWifiLink.FindStringSubmatch(text); match != nil {
		if v, ok := atoi(match[1]); ok {
			info.LinkMbps = intPtr(v)
		}
	}
	if match := reWifiFreq.FindStringSubmatch(text); match != nil {
		if v, ok := atoi(match[1]); ok {
			info.FreqMHz = intPtr(v)
		}
	}
	low := strings.ToLower(text)
	if strings.Contains(low, "wifi is enabled") {
		info.Enabled = boolPtr(true)
	} else if strings.Contains(low, "wifi is disabled") {
		info.Enabled = boolPtr(false)
	}
	info.Band = bandLabel(nil, info.FreqMHz)
	return info
}

func parseSoftap(text string) (state string, ssid string, bandCode *int, iface string) {
	if match := reSoftapState.FindStringSubmatch(text); match != nil {
		state = strings.ToUpper(match[1])
	}
	if match := reSoftapSSID.FindStringSubmatch(text); match != nil {
		ssid = match[2]
		if ssid == "" {
			ssid = match[3]
		}
		ssid = strings.TrimSpace(ssid)
	}
	if match := reSoftapBand.FindStringSubmatch(text); match != nil {
		if v, ok := atoi(match[1]); ok {
			bandCode = intPtr(v)
		}
	}
	if match := reSoftapIface.FindStringSubmatch(text); match != nil {
		iface = match[1]
	}
	return
}

var (
	reSoftapBlock      = regexp.MustCompile(`(?s)SoftApConfiguration\s*\{`)
	reSoftapQuotedSSID = regexp.MustCompile(`(?:ssid|mSsid|wifiSsid)=("([^"]*)"|([^,\s}]+))`)
	reSoftapHidden     = regexp.MustCompile(`hidden=(true|false)`)
	reSoftapChannel    = regexp.MustCompile(`channel=(\d+)`)
	reSoftapMaxClients = regexp.MustCompile(`maxNumberOfClients=(\d+)`)
	reSoftapPass       = regexp.MustCompile(`(?:passphrase|wpa2Passphrase|wpa3Passphrase)=([^,\s}]+)`)
	reSoftapSecType    = regexp.MustCompile(`securityType=(\d+)`)
)

// 真机（Android 11 厂商 ROM）把 SoftAp 配置打成逐行 key: value，例如：
//
//	mApConfig.SoftApConfiguration.SSID: lilikuaihuijia2
//	mApConfig.SoftApConfiguration.mBand: 1
//	mCurrentSoftApInfo SoftApInfo{bandwidth= 2,frequency= 2462}
//
// 这种格式里没有密码，但 SSID / 频段 / 信道是准的，比什么都没有强。
var (
	reLineSSID   = regexp.MustCompile(`(?m)^\s*mApConfig\.SoftApConfiguration\.SSID:\s*(.+?)\s*$`)
	reLineBand   = regexp.MustCompile(`(?m)^\s*mApConfig\.SoftApConfiguration\.mBand:\s*(\d+)`)
	reLineHidden = regexp.MustCompile(`(?m)^\s*mApConfig\.SoftApConfiguration\.hiddenSSID:\s*(true|false)`)
	reLineSec    = regexp.MustCompile(`(?m)^\s*mApConfig\.SoftApConfiguration\.(?:mSecurityType|SecurityType):\s*(\d+)`)
	reLineFreq   = regexp.MustCompile(`SoftApInfo\{[^}]*?frequency=\s*(\d+)`)
	reLineMax    = regexp.MustCompile(`max_num_clients_setting_in_softap_configuration=(\d+)`)

	reXMLStr  = regexp.MustCompile(`<string name="([^"]+)">([^<]*)</string>`)
	reXMLInt  = regexp.MustCompile(`<int name="([^"]+)" value="(-?\d+)"\s*/>`)
	reXMLLong = regexp.MustCompile(`<long name="([^"]+)" value="(-?\d+)"\s*/>`)
	reXMLBool = regexp.MustCompile(`<boolean name="([^"]+)" value="(true|false)"\s*/>`)
)

// softapXMLPaths 是真机热点配置的明文落点。Android 11 起在 apexdata 下，
// 老版本在 /data/misc/wifi，厂商定制偶尔放 /data/vendor/wifi。
var softapXMLPaths = []string{
	"/data/misc/apexdata/com.android.wifi/WifiConfigStoreSoftAp.xml",
	"/data/misc/wifi/WifiConfigStoreSoftAp.xml",
	"/data/vendor/wifi/WifiConfigStoreSoftAp.xml",
}

// securityLabel 把 AOSP 的 SecurityType 整数翻成面板标识。
// 映射：0=OPEN 1=WPA2_PSK 2=WPA3_SAE 3=WPA3_SAE_TRANSITION 4=OWE 5=OWE_TRANSITION。
// 真机实测 SecurityType=1 且带 Passphrase，就是 WPA2——旧实现把 1 当 wpa3，是错的。
func securityLabel(code int, hasPass bool) string {
	switch code {
	case 2:
		return "wpa3"
	case 3:
		return "wpa3-transition"
	case 4:
		return "owe"
	case 5:
		return "owe-transition"
	}
	if hasPass {
		return "wpa2"
	}
	return "open"
}

// freqToChannel 把中心频率换算成信道号：2462MHz -> 11。
// freqToChannel 把中心频率换算成信道号。
//
// 5GHz 原来写成 (freq-5180)/5+1，5180 算出信道 1（应该是 36），
// 整个 5G 段全部偏了 35 个信道；6GHz 也一起补上。
func freqToChannel(freq int) int {
	switch {
	case freq >= 2412 && freq <= 2472:
		return (freq - 2407) / 5
	case freq == 2484:
		return 14
	case freq >= 5000 && freq <= 5895:
		return (freq - 5000) / 5
	case freq >= 5955 && freq <= 7115:
		return (freq - 5950) / 5
	}
	return 0
}

// parseSoftapXML 解析 WifiConfigStoreSoftAp.xml。
// 这是最准的一路：SSID、密码明文、频段、最大客户端、自动关闭全都在里面。
func parseSoftapXML(raw string) *SoftapDetail {
	if !strings.Contains(raw, "<SoftAp>") {
		return nil
	}
	strs := map[string]string{}
	nums := map[string]int{}
	bools := map[string]bool{}
	for _, m := range reXMLStr.FindAllStringSubmatch(raw, -1) {
		strs[m[1]] = m[2]
	}
	for _, m := range reXMLInt.FindAllStringSubmatch(raw, -1) {
		if v, ok := atoi(m[2]); ok {
			nums[m[1]] = v
		}
	}
	for _, m := range reXMLLong.FindAllStringSubmatch(raw, -1) {
		if v, ok := atoi(m[2]); ok {
			nums[m[1]] = v
		}
	}
	for _, m := range reXMLBool.FindAllStringSubmatch(raw, -1) {
		bools[m[1]] = m[2] == "true"
	}

	d := &SoftapDetail{Source: "xml"}
	d.SSID = strs["SSID"]
	d.BandCode = nums["ApBand"]
	d.Band = bandLabel(intPtr(d.BandCode), nil)
	d.Channel = nums["Channel"]
	d.Hidden = bools["HiddenSSID"]
	d.MaxClients = nums["MaxNumberOfClients"]
	d.AutoShutdown = bools["AutoShutdownEnabled"]
	d.ShutdownSec = int64(nums["ShutdownTimeoutMillis"]) / 1000
	d.SecCode = nums["SecurityType"]
	d.Pass = strs["Passphrase"]
	d.HasPass = d.Pass != ""
	d.Security = securityLabel(d.SecCode, d.HasPass)
	if d.HasPass {
		sum := sha256.Sum256([]byte(d.Pass))
		d.Fingerprint = hex.EncodeToString(sum[:4])
	}
	if d.SSID == "" && d.Band == "" {
		return nil
	}
	return d
}

// parseSoftapLines 解析真机 dumpsys wifi 的逐行格式。
func parseSoftapLines(text string) *SoftapDetail {
	m := reLineSSID.FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	d := &SoftapDetail{Source: "lines", SSID: strings.TrimSpace(m[1])}
	if mm := reLineBand.FindStringSubmatch(text); mm != nil {
		d.BandCode, _ = atoi(mm[1])
		d.Band = bandLabel(intPtr(d.BandCode), nil)
	}
	if mm := reLineHidden.FindStringSubmatch(text); mm != nil {
		d.Hidden = mm[1] == "true"
	}
	if mm := reLineFreq.FindStringSubmatch(text); mm != nil {
		if freq, ok := atoi(mm[1]); ok {
			d.Channel = freqToChannel(freq)
			if d.Band == "" {
				d.Band = bandLabel(nil, intPtr(freq))
			}
		}
	}
	for _, mm := range reLineMax.FindAllStringSubmatch(text, -1) {
		if v, _ := atoi(mm[1]); v > 0 && d.MaxClients == 0 {
			d.MaxClients = v
		}
	}
	if mm := reLineSec.FindStringSubmatch(text); mm != nil {
		d.SecCode, _ = atoi(mm[1])
	}
	d.Security = securityLabel(d.SecCode, false)
	_ = d.Channel
	return d
}

// parseSoftapBlock 解析 AOSP 原生的大块格式 SoftApConfiguration{ssid=..., band=...}。
func parseSoftapBlock(text string) *SoftapDetail {
	loc := reSoftapBlock.FindStringIndex(text)
	if loc == nil {
		return nil
	}
	body := text[loc[0]:]
	if close := strings.Index(body, "}"); close > 0 {
		body = body[:close+1]
	}
	if len(body) > 4000 {
		body = body[:4000]
	}

	d := &SoftapDetail{Source: "block"}
	if m := reSoftapQuotedSSID.FindStringSubmatch(body); m != nil {
		d.SSID = strings.TrimSpace(m[2])
		if d.SSID == "" {
			d.SSID = strings.TrimSpace(m[3])
		}
	}
	if m := reSoftapBand.FindStringSubmatch(body); m != nil {
		if v, ok := atoi(m[1]); ok {
			d.BandCode = v
			d.Band = bandLabel(intPtr(v), nil)
		}
	}
	if m := reSoftapHidden.FindStringSubmatch(body); m != nil {
		d.Hidden = m[1] == "true"
	}
	if m := reSoftapChannel.FindStringSubmatch(body); m != nil {
		d.Channel, _ = atoi(m[1])
	}
	if m := reSoftapMaxClients.FindStringSubmatch(body); m != nil {
		d.MaxClients, _ = atoi(m[1])
	}
	if m := reSoftapPass.FindStringSubmatch(body); m != nil && m[1] != "" && m[1] != "null" {
		d.HasPass = true
		d.Pass = m[1]
		sum := sha256.Sum256([]byte(m[1]))
		d.Fingerprint = hex.EncodeToString(sum[:4])
	}
	if m := reSoftapSecType.FindStringSubmatch(body); m != nil {
		d.SecCode, _ = atoi(m[1])
	}
	d.Security = securityLabel(d.SecCode, d.HasPass)
	if d.SSID == "" && d.Band == "" && d.Security == "" {
		return nil
	}
	return d
}

// parseSoftapDetail 是纯文本兜底入口：先当大块格式，再当逐行格式。
// XML 优先的那一路在 collector 里（要读文件）。
func parseSoftapDetail(text string) *SoftapDetail {
	if d := parseSoftapBlock(text); d != nil {
		return d
	}
	return parseSoftapLines(text)
}

func parseTetherState(text string) *bool {
	low := strings.ToLower(text)
	if strings.Contains(low, "tethering_none") && !strings.Contains(low, "tethering_wifi") {
		return boolPtr(false)
	}
	if strings.Contains(low, "tethering_wifi") || strings.Contains(low, "tetheringtype=wifi") {
		return boolPtr(true)
	}
	return nil
}

func parseTetherClients(text string) []TetherClient {
	var rows []TetherClient
	for _, match := range reClientBlock.FindAllStringSubmatch(text, -1) {
		body := match[1]
		macMatch := reClientMac.FindStringSubmatch(body)
		if macMatch == nil {
			continue
		}
		row := TetherClient{MAC: strings.ToLower(macMatch[1])}
		if ipMatch := reClientIP.FindStringSubmatch(body); ipMatch != nil {
			row.IP = ipMatch[1]
		}
		if hostMatch := reClientHost.FindStringSubmatch(body); hostMatch != nil {
			host := strings.TrimSpace(hostMatch[1])
			if host != "null" && host != "none" {
				row.Hostname = host
			}
		}
		if typeMatch := reClientType.FindStringSubmatch(body); typeMatch != nil {
			row.Type = typeMatch[1]
		}
		rows = append(rows, row)
	}
	return rows
}

func parseNeigh(text string) []NeighEntry {
	var rows []NeighEntry
	for _, line := range strings.Split(text, "\n") {
		match := reNeighEntry.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		ip := match[1]
		if !isPrivateIP(ip) {
			continue
		}
		rows = append(rows, NeighEntry{
			IP:    ip,
			Iface: match[2],
			MAC:   strings.ToLower(match[3]),
			State: strings.ToUpper(match[4]),
		})
	}
	return rows
}

func parseStation(text string) []Station {
	var rows []Station
	blocks := strings.Split(text, "Station ")
	for _, block := range blocks[1:] {
		if len(block) < 17 {
			continue
		}
		mac := strings.ToLower(strings.TrimSpace(block[:17]))
		if len(mac) != 17 || strings.Count(mac, ":") != 5 {
			continue
		}
		row := Station{MAC: mac}
		if match := reStationRx.FindStringSubmatch(block); match != nil {
			if v, err := strconv.ParseInt(match[1], 10, 64); err == nil {
				row.RxBytes = int64Ptr(v)
			}
		}
		if match := reStationTx.FindStringSubmatch(block); match != nil {
			if v, err := strconv.ParseInt(match[1], 10, 64); err == nil {
				row.TxBytes = int64Ptr(v)
			}
		}
		if match := reStationSignal.FindStringSubmatch(block); match != nil {
			if v, ok := atoi(match[1]); ok {
				row.RSSI = intPtr(v)
			}
		}
		if match := reStationInactive.FindStringSubmatch(block); match != nil {
			if v, ok := atoi(match[1]); ok {
				row.InactiveMS = intPtr(v)
			}
		}
		if match := reStationConnected.FindStringSubmatch(block); match != nil {
			if v, ok := atoi(match[1]); ok {
				row.ConnectedS = intPtr(v)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func parseCellular(getpropText string) Cellular {
	cell := Cellular{}
	lines := strings.Split(strings.TrimSpace(getpropText), "\n")
	if len(lines) >= 1 && !isNullProp(lines[0]) {
		cell.NetworkType = cleanMultiSim(lines[0])
	}
	if len(lines) >= 2 && !isNullProp(lines[1]) {
		cell.Operator = cleanMultiSim(lines[1])
	}
	return cell
}

// cleanMultiSim 收拾双卡机型的 getprop 值。
//
// `getprop gsm.network.type` 在双卡上是 "LTE,Unknown"（第二路没插卡就是
// Unknown/空），运营商是 "CHN-UNICOM,"。原样显示就是"LTE,Unknown"和末尾
// 挂个逗号，面板上看着像 bug。这里按逗号拆开、丢掉空值和 Unknown，再去重。
func cleanMultiSim(raw string) string {
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if isNullProp(p) || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return strings.Join(out, ",")
}

func isNullProp(value string) bool {
	value = strings.TrimSpace(strings.ToLower(value))
	return value == "" || value == "null" || value == "unknown" || value == "unavailable"
}

// sanitizeDbm 拦掉"没有信号"时的哨兵值。
//
// 安卓 SignalStrength 在没有测量值时给的是 Integer.MAX_VALUE（2147483647），
// 6~7 位数字直接漏到面板上就是 "SINR 2147483647 dB" 这种鬼东西。
// dBm 只可能是负数，所以凡是 >=0 的一律当成"没测到"。
func sanitizeDbm(v int) int {
	if v >= 0 {
		return -1
	}
	return v
}

// sanitizeSinr 同理，但 SINR 是正数（dB），只能靠"大得离谱"识别哨兵。
// 实测好的时候 20~30 dB，2147483647 是没测到。
func sanitizeSinr(v int) int {
	if v > 100 {
		return -1
	}
	return v
}

func parseSignalLevel(text string) (*int, *int) {
	var level *int
	var dbm *int
	if match := reSignalLevel.FindStringSubmatch(text); match != nil {
		if v, ok := atoi(match[1]); ok {
			level = intPtr(v)
		}
	}
	for _, key := range []string{"rsrp", "rssi", "ss", "dbm"} {
		pattern := regexp.MustCompile(key + `=(-?\d+)`)
		if match := pattern.FindStringSubmatch(text); match != nil {
			if v, ok := atoi(match[1]); ok && v < 0 {
				dbm = intPtr(v)
				break
			}
		}
	}
	return level, dbm
}
