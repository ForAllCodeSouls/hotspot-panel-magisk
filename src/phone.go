package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------- 电量

// PhoneBattery 是 dumpsys battery 解析后的结果。
type PhoneBattery struct {
	OK         bool    `json:"ok"`
	Level      int     `json:"level"`
	Scale      int     `json:"scale"`
	Status     int     `json:"status"`
	StatusText string  `json:"status_text"`
	Health     string  `json:"health"`
	TempC      float64 `json:"temp_c"`
	VoltageMV  int     `json:"voltage_mv"`
	Plugged    string  `json:"plugged"`
	Present    bool    `json:"present"`
	Technology string  `json:"technology"`
	Err        string  `json:"error,omitempty"`
}

var batteryStatusText = map[int]string{
	1: "未知",
	2: "充电中",
	3: "放电中",
	4: "未充电",
	5: "已充满",
}

var batteryHealthText = map[int]string{
	1: "未知",
	2: "良好",
	3: "过热",
	4: "损坏",
	5: "过压",
	6: "温度异常",
	7: "故障",
}

var (
	reBatteryKey = regexp.MustCompile(`^(AC powered|USB powered|Wireless powered|Dock powered|status|health|present|level|scale|voltage|temperature|technology):\s*(.+)$`)
	reBatteryInt = regexp.MustCompile(`-?\d+`)
)

// parsePhoneBattery 解析 dumpsys battery 的文本。
func parsePhoneBattery(text string) PhoneBattery {
	b := PhoneBattery{OK: false, Scale: 100, Level: -1}
	if strings.TrimSpace(text) == "" {
		b.Err = "没有读到 dumpsys battery 输出"
		return b
	}

	pluggedAny := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// "AC powered: false" 这类行先处理
		if idx := strings.Index(line, ":"); idx > 0 {
			key := strings.TrimSpace(line[:idx])
			val := strings.TrimSpace(line[idx+1:])
			switch key {
			case "AC powered":
				if val == "true" {
					b.Plugged = "ac"
					pluggedAny = true
				}
			case "USB powered":
				if val == "true" {
					b.Plugged = "usb"
					pluggedAny = true
				}
			case "Wireless powered":
				if val == "true" {
					b.Plugged = "wireless"
					pluggedAny = true
				}
			case "status":
				b.Status = atoiSafe(val)
				b.StatusText = batteryStatusText[b.Status]
			case "health":
				b.Health = batteryHealthText[atoiSafe(val)]
			case "present":
				b.Present = val == "true"
			case "level":
				b.Level = atoiSafe(val)
			case "scale":
				if s := atoiSafe(val); s > 0 {
					b.Scale = s
				}
			case "voltage":
				b.VoltageMV = atoiSafe(val)
			case "temperature":
				// 单位是 0.1℃，321 表示 32.1℃
				b.TempC = float64(atoiSafe(val)) / 10.0
			case "technology":
				b.Technology = val
			}
		}
	}
	switch {
	case pluggedAny:
		// AC / USB / 无线有一项为真，已经填好了
	case b.Status == 2 || b.Status == 5:
		// 真机上遇到过：状态明摆着在充电（status=2），三个 powered 却全是 false
		// （有些 ROM 只更新 status 不更新 powered）。这时候要是还判成"未充电"，
		// 插拔通知就永远发不出来，充电保护也会以为没接电源。
		b.Plugged = "unknown"
	default:
		b.Plugged = "none"
	}
	if b.Health == "" {
		b.Health = "未知"
	}
	if b.StatusText == "" {
		b.StatusText = "未知"
	}
	if b.Level < 0 {
		b.Err = "没有解析出电量"
		return b
	}
	b.OK = true
	return b
}

func atoiSafe(s string) int {
	if m := reBatteryInt.FindString(s); m != "" {
		if v, err := strconv.Atoi(m); err == nil {
			return v
		}
	}
	return 0
}

// collectBattery 在真机上取一次电量。
func collectBattery() PhoneBattery {
	res := runCmd("dumpsys battery", 6*time.Second)
	if res.Text() == "" {
		return PhoneBattery{Level: -1, Err: "dumpsys battery 无输出"}
	}
	if res.Denied() {
		return PhoneBattery{Level: -1, Err: "没有读取电量的权限"}
	}
	return parsePhoneBattery(res.Out)
}

// ---------------------------------------------------------------- 信号

// Signal 是当前移动网络的信号与注册状态。
type Signal struct {
	OK          bool   `json:"ok"`
	Level       int    `json:"level"` // 0~4（安卓的 level 分级）
	Rsrp        int    `json:"rsrp"`
	Rsrq        int    `json:"rsrq"`
	Rssi        int    `json:"rssi"`
	Sinr        int    `json:"sinr"`
	Operator    string `json:"operator"`
	NetworkType string `json:"network_type"`
	DataState   string `json:"data_state"`
	SimState    string `json:"sim_state"`
	// 以下来自 mServiceState / mCellIdentity：光有 RSRP 说明不了问题，
	// "在哪个小区、哪个频段、是不是 5G 锚点、有没有漫游"才解释得了网慢。
	DataReg   string `json:"data_reg,omitempty"`  // IN_SERVICE / OUT_OF_SERVICE / …
	VoiceReg  string `json:"voice_reg,omitempty"` // 同上，语音侧
	Roaming   string `json:"roaming,omitempty"`   // NOT_ROAMING / ROAMING
	Radio     string `json:"radio,omitempty"`     // LTE / NR / UNKNOWN
	CellID    int64  `json:"cell_id,omitempty"`   // mCi
	Pci       int    `json:"pci,omitempty"`       // 物理小区号
	Tac       int    `json:"tac,omitempty"`       // 跟踪区
	Band      string `json:"band,omitempty"`      // 频段（B3 / n78 …）
	Bandwidth int    `json:"bandwidth_khz,omitempty"`
	NrState   string `json:"nr_state,omitempty"` // NONE / CONNECTED / …
	NrAvail   bool   `json:"nr_available,omitempty"`
	Hint      string `json:"hint,omitempty"`
	Raw       string `json:"raw,omitempty"`
	Err       string `json:"error,omitempty"`
}

var (
	reSigLevel = regexp.MustCompile(`level=(\d+)`)
	reSigRsrp  = regexp.MustCompile(`rsrp=(-?\d+)`)
	reSigRsrq  = regexp.MustCompile(`rsrq=(-?\d+)`)
	reSigRssi  = regexp.MustCompile(`rssi=(-?\d+)`)
	reSigSinr  = regexp.MustCompile(`(?:rssnr|ss_sinr|sinr)=(-?\d+)`)
)

// parseSignal 解析 dumpsys telephony.registry 中的信号行。
func parseSignal(registry string) Signal {
	s := Signal{Level: -1, Rsrp: -1, Rsrq: -1, Rssi: -1, Sinr: -1}
	line := ""
	for _, candidate := range strings.Split(registry, "\n") {
		if strings.Contains(candidate, "mSignalStrength") {
			line = candidate
			// 有些版本把明细折到下一行，一并带上
			break
		}
	}
	if line == "" {
		s.Err = "没有读到 mSignalStrength"
		return s
	}
	// 一行里同时有 cdma/gsm/lte 三段，各段的 level/rssi 值不同，
	// 直接抓第一个会拿到 CDMA 的空值（level=0, rssi=-1），所以有 LTE 就只看 LTE 段
	seg := line
	if idx := strings.Index(line, "mLte="); idx >= 0 {
		seg = line[idx:]
	} else if idx := strings.Index(line, "mWcdma="); idx >= 0 {
		seg = line[idx:]
	}
	if m := reSigLevel.FindStringSubmatch(seg); m != nil {
		s.Level = atoiSafe(m[1])
	} else if m := reSigLevel.FindStringSubmatch(line); m != nil {
		s.Level = atoiSafe(m[1])
	}
	if m := reSigRsrp.FindStringSubmatch(seg); m != nil {
		s.Rsrp = sanitizeDbm(atoiSafe(m[1]))
	}
	if m := reSigRsrq.FindStringSubmatch(seg); m != nil {
		s.Rsrq = sanitizeDbm(atoiSafe(m[1]))
	}
	if m := reSigRssi.FindStringSubmatch(seg); m != nil {
		s.Rssi = sanitizeDbm(atoiSafe(m[1]))
	}
	if m := reSigSinr.FindStringSubmatch(seg); m != nil {
		s.Sinr = sanitizeSinr(atoiSafe(m[1]))
	}
	if s.Level < 0 && s.Rsrp == -1 && s.Rssi == -1 {
		s.Err = "信号字段没解析出来"
		return s
	}
	if s.Level < 0 {
		s.Level = levelFromRsrp(s.Rsrp, s.Rssi)
	}
	s.OK = true
	return s
}

// levelFromRsrp 把 dBm 换算成安卓的 0~4 级，用于部分机型不报 level 的情况。
func levelFromRsrp(rsrp, rssi int) int {
	dbm := rsrp
	if dbm < 0 && dbm > -200 {
		// 有效 rsrp
	} else {
		dbm = rssi
	}
	switch {
	case dbm >= -85:
		return 4
	case dbm >= -95:
		return 3
	case dbm >= -105:
		return 2
	case dbm >= -115:
		return 1
	case dbm < -200:
		return -1
	default:
		return 0
	}
}

var (
	reSvcDataReg   = regexp.MustCompile(`mDataRegState=(\d+)\(([^)]*)\)`)
	reSvcVoiceReg  = regexp.MustCompile(`mVoiceRegState=(\d+)\(([^)]*)\)`)
	reSvcRoaming   = regexp.MustCompile(`roamingType=([A-Z_]+)`)
	reSvcDataRadio = regexp.MustCompile(`getRilDataRadioTechnology=\d+\(([^)]*)\)`)
	reSvcCellMci   = regexp.MustCompile(`mCi=(\d+)`)
	reSvcCellPci   = regexp.MustCompile(`mPci=(\d+)`)
	reSvcCellTac   = regexp.MustCompile(`mTac=(\d+)`)
	reSvcCellBands = regexp.MustCompile(`mBands=\[([0-9,]+)\]`)
	reSvcCellBw    = regexp.MustCompile(`mBandwidth=(\d+)`)
	reSvcNrState   = regexp.MustCompile(`nrState=([A-Z_]+)`)
	reSvcNrAvail   = regexp.MustCompile(`isNrAvailable = (true|false)`)
)

// bandName 把 mBands 里的编号写成人话：LTE 是 B3，5G 是 n78。
func bandName(band string, radio string) string {
	band = strings.TrimSpace(band)
	if band == "" {
		return ""
	}
	if strings.Contains(strings.ToUpper(radio), "NR") {
		return "n" + band
	}
	return "B" + band
}

// parseServiceState 从 mServiceState 里取注册状态、漫游、小区和 5G 标志。
//
// Android 11 的 telephony.registry 是所有 subscription 的记录连在一起，
// 第一段经常是没插卡/没注册的那一路（OUT_OF_SERVICE、mCi 全空）。所以优先
// 找 mDataRegState=0(IN_SERVICE) 的那一段，找不到再用第一段兜底。
func parseServiceState(registry string) (ServiceState, bool) {
	var st ServiceState
	lines := strings.Split(registry, "\n")
	at := -1
	for i, l := range lines {
		if !strings.Contains(l, "mServiceState=") {
			continue
		}
		if at < 0 {
			at = i
		}
		if strings.Contains(l, "mDataRegState=0(") {
			at = i
			break
		}
	}
	if at < 0 {
		return st, false
	}
	line := lines[at]
	// 有些版本把 NetworkRegistrationInfo 折到下一行
	if strings.Count(line, "NetworkRegistrationInfo{") > 0 && !strings.Contains(line, "dataSpecificInfo") && at+1 < len(lines) {
		line += " " + lines[at+1]
	}
	st.OK = true
	if m := reSvcDataReg.FindStringSubmatch(line); m != nil {
		st.DataReg = m[2]
	}
	if m := reSvcVoiceReg.FindStringSubmatch(line); m != nil {
		st.VoiceReg = m[2]
	}
	if m := reSvcRoaming.FindStringSubmatch(line); m != nil {
		st.Roaming = m[1]
	}
	if m := reSvcDataRadio.FindStringSubmatch(line); m != nil {
		st.Radio = strings.ToUpper(m[1])
	}
	if m := reSvcCellMci.FindStringSubmatch(line); m != nil {
		st.CellID, _ = strconv.ParseInt(m[1], 10, 64)
	}
	if m := reSvcCellPci.FindStringSubmatch(line); m != nil {
		st.Pci = atoiSafe(m[1])
	}
	if m := reSvcCellTac.FindStringSubmatch(line); m != nil {
		st.Tac = atoiSafe(m[1])
	}
	if m := reSvcCellBands.FindStringSubmatch(line); m != nil {
		bands := strings.Split(m[1], ",")
		st.Band = bandName(bands[0], st.Radio)
	}
	if m := reSvcCellBw.FindStringSubmatch(line); m != nil {
		st.Bandwidth, _ = strconv.Atoi(m[1])
	}
	if m := reSvcNrState.FindStringSubmatch(line); m != nil {
		st.NrState = m[1]
	}
	if m := reSvcNrAvail.FindStringSubmatch(line); m != nil {
		st.NrAvail = m[1] == "true"
	}
	if st.Radio != "" {
		st.Radio = strings.ReplaceAll(st.Radio, "LTE", "LTE")
	}
	return st, true
}

// ServiceState 是 parseServiceState 的结果，给 Signal 兜底用。
type ServiceState struct {
	OK        bool
	DataReg   string
	VoiceReg  string
	Roaming   string
	Radio     string
	CellID    int64
	Pci       int
	Tac       int
	Band      string
	Bandwidth int
	NrState   string
	NrAvail   bool
}

// collectSignal 在真机上取一次信号，运营商/网络类型走 getprop 兜底。
func collectSignal() Signal {
	reg := runCmd("dumpsys telephony.registry", 8*time.Second)
	if reg.Denied() {
		return Signal{Level: -1, Err: "没有读取信号的权限"}
	}
	s := parseSignal(reg.Out)
	if !s.OK {
		// 少数机型 dumpsys 拿不到，退到 getprop 的 ss
		props := runText("getprop | grep -E 'gsm.signalstrength|gsm.network.type|gsm.operator.alpha'", 5*time.Second)
		raw := regexp.MustCompile(`gsm.signalstrength: \[([^\]]*)\]`).FindStringSubmatch(props)
		if raw != nil {
			if m := reSigLevel.FindStringSubmatch(raw[1]); m != nil {
				s.Level = atoiSafe(m[1])
				s.OK = true
				s.Err = ""
			}
		}
	}
	// 原来这里一口气跑 5 次 getprop，每次都要 fork 一个 sh，
	// 加起来 300~500ms——面板首页每次刷新都要付这个钱。
	// 改成一次把 gsm.* 全读回来，再在内存里挑。
	props := gsmProps()
	s.Operator = firstProp(props["gsm.operator.alpha"])
	if s.Operator == "" {
		s.Operator = firstProp(props["gsm.sim.operator.alpha"])
	}
	s.NetworkType = firstProp(props["gsm.network.type"])
	s.DataState = firstProp(props["gsm.data.state"])
	s.SimState = firstProp(props["gsm.sim.state"])

	// gsm.data.state 这个属性在一加 8T / Android 11 上根本不存在，
	// 面板的"数据"那一行一直是空的。真正可靠的是 mServiceState 里的
	// mDataRegState，顺手把小区的信息一起取出来。
	if st, ok := parseServiceState(reg.Out); ok && st.OK {
		if s.DataState == "" {
			s.DataState = st.DataReg
		}
		s.DataReg = st.DataReg
		s.VoiceReg = st.VoiceReg
		s.Roaming = st.Roaming
		if st.Radio != "" && st.Radio != "UNKNOWN" {
			s.Radio = st.Radio
			if !strings.Contains(strings.ToUpper(s.NetworkType), st.Radio) {
				s.NetworkType = st.Radio
			}
		}
		s.CellID, s.Pci, s.Tac = st.CellID, st.Pci, st.Tac
		s.Band, s.Bandwidth = st.Band, st.Bandwidth
		s.NrState, s.NrAvail = st.NrState, st.NrAvail
	}
	// 没有信号时安卓给的是哨兵值（已在上面的 sanitizeDbm 拦掉），
	// 面板上不该只剩一堆 0，应该一句话讲清为什么：没服务。
	if s.DataReg == "OUT_OF_SERVICE" || s.VoiceReg == "OUT_OF_SERVICE" {
		if s.Rsrp == -1 && s.Rssi == -1 && s.Sinr == -1 {
			s.Hint = "当前没有服务：数据/语音都没注册上（没信号、被停机或飞行模式）"
			s.Level = 0
		}
	}
	if s.Operator == "" && s.SimState == "" && s.NetworkType == "" && !s.OK {
		s.Err = "当前环境读不到移动网络信息（可能是模拟器或 WiFi 平板）"
	}
	s.Raw = ""
	return s
}

// gsmProps 一次把 gsm.* 属性全读回来。
// getprop 的输出形如 [gsm.network.type]: [LTE]，这里只认这个格式，
// 顺手把方括号里的值取出来。读失败返回空表，调用方按"读不到"处理。
func gsmProps() map[string]string {
	out := runText("getprop", 5*time.Second)
	props := make(map[string]string, 32)
	if out == "" {
		return props
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "[gsm.") {
			continue
		}
		idx := strings.Index(line, "]: [")
		if idx < 0 {
			continue
		}
		key := line[1:idx]
		value := strings.TrimSuffix(line[idx+4:], "]")
		if _, ok := props[key]; !ok {
			props[key] = value
		}
	}
	return props
}

// firstProp 取多卡属性的第一个有效值。
// 安卓把每张卡的同一属性按逗号并成一个字符串：三卡机 getprop gsm.operator.alpha
// 返回 "CHN-UNICOM,,"，gsm.network.type 返回 "LTE,Unknown"，直接 TrimSpace
// 会把逗号和空槽一起塞进界面（手机上就显示成「CHN-UNICOM,」）。
func firstProp(value string) string {
	value = strings.TrimSpace(strings.Trim(strings.TrimSpace(value), "[]"))
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		// 用 isNullProp 而不是硬比 "unknown"：真机上 gsm.network.type 给的是
		// 首字母大写的 "Unknown"，大小写敏感的比较漏掉它，面板上就显示"网络 Unknown"。
		if isNullProp(part) {
			continue
		}
		return part
	}
	return ""
}

// ---------------------------------------------------------------- APN

// APN 是一条运营商接入点配置。
// 多卡机必须带 SubID：同一个 numeric 可能对应多张卡，不区分就会切错卡。
type APN struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	APN     string `json:"apn"`
	Type    string `json:"type"`
	Mcc     string `json:"mcc"`
	Mnc     string `json:"mnc"`
	Numeric string `json:"numeric"`
	SubID   int    `json:"sub_id"`
	SubName string `json:"sub_name"`
	Current bool   `json:"current"`
}

var reRowField = regexp.MustCompile(`(\w+)=([^,]*)`)

// parseAPNs 解析 content query telephony/carriers 的输出。
// 输出形如：Row: 0 _id=1234, name=CMNET, apn=cmnet, type=default, mcc=460, mnc=00
func parseAPNs(text string) []APN {
	list := []APN{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "Row:") {
			continue
		}
		fields := map[string]string{}
		for _, kv := range reRowField.FindAllStringSubmatch(line, -1) {
			fields[strings.ToLower(kv[1])] = strings.TrimSpace(kv[2])
		}
		apn := APN{
			ID:      atoiSafe(fields["_id"]),
			Name:    fields["name"],
			APN:     fields["apn"],
			Type:    fields["type"],
			Mcc:     fields["mcc"],
			Mnc:     fields["mnc"],
			Numeric: fields["numeric"],
			SubID:   atoiSafe(fields["sub_id"]),
		}
		if apn.ID == 0 && apn.APN == "" {
			continue
		}
		list = append(list, apn)
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Current != list[j].Current {
			return list[i].Current
		}
		return list[i].ID < list[j].ID
	})
	return list
}

// rowFields 把 content query 的一行拆成字段表。
func rowFields(line string) map[string]string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "Row:") {
		return nil
	}
	m := map[string]string{}
	for _, kv := range reRowField.FindAllStringSubmatch(line, -1) {
		m[strings.ToLower(kv[1])] = strings.TrimSpace(kv[2])
	}
	return m
}

// simEntry 是一张 SIM 卡的基本信息。
type simEntry struct {
	ID      int
	Name    string
	Numeric string
}

// simEntries 读 siminfo，拿到每张卡的 subId、卡名与运营商编码。
func simEntries() []simEntry {
	out := []simEntry{}
	res := runCmd("content query --uri content://telephony/siminfo --projection _id:display_name:mcc:mnc", 6*time.Second)
	if !res.OK() {
		return out
	}
	for _, line := range strings.Split(res.Out, "\n") {
		f := rowFields(line)
		if f == nil {
			continue
		}
		id := atoiSafe(f["_id"])
		if id <= 0 {
			continue
		}
		e := simEntry{ID: id, Name: f["display_name"], Numeric: normPLMN(f["mcc"] + f["mnc"])}
		if e.Name == "" {
			e.Name = fmt.Sprintf("卡%d", id)
		}
		out = append(out, e)
	}
	return out
}

// listAPNs 按卡分别查 APN 表。
// 多卡机不能只查一个 numeric：同运营商的两张卡会混在一起，用户一选就切错卡。
func listAPNs() ([]APN, string) {
	cards := simEntries()
	if len(cards) == 0 {
		// 拿不到 siminfo 就退回默认数据卡的运营商编码
		if num := strings.TrimSpace(runText("getprop gsm.operator.numeric", 4*time.Second)); len(num) >= 5 {
			cards = []simEntry{{ID: 0, Numeric: num}}
		}
	}
	if len(cards) == 0 {
		return nil, "读不到 SIM 卡信息，无法定位 APN"
	}

	// carriers 表是「全运营商共享的模板库」，一加 8T 上整表 4000+ 行。
	// 原来按卡拼 `--where numeric=46006` 查，但这个 where 在部分 ROM 的
	// telephony provider 上会被直接忽略，把整表原样吐回来——面板一次列四千
	// 个 APN 就是这么来的。所以这里不再依赖 SQL 过滤：一次查全表，在 Go 里
	// 按本机卡筛，再按「APN 名+类型」去重。
	res := runCmd("content query --uri content://telephony/carriers --projection _id:numeric:name:apn:type:mcc:mnc:current:sub_id", 20*time.Second)
	if res.Denied() {
		return nil, "没有读取 APN 列表的权限（需要 root 或 MODIFY_APN 权限）"
	}
	all := parseAPNs(res.Out)
	if len(all) == 0 {
		return nil, "查询 APN 没有返回可解析的行"
	}

	nums := map[string]bool{}
	ids := map[int]bool{}
	for _, c := range cards {
		if len(c.Numeric) >= 5 {
			nums[c.Numeric] = true
		}
		if c.ID > 0 {
			ids[c.ID] = true
		}
	}

	// 第一轮：只留 sub_id 指向本机已知卡、且运营商编码对得上的行。
	merged := []APN{}
	for _, a := range all {
		if a.SubID <= 0 || !ids[a.SubID] {
			continue
		}
		if len(nums) > 0 && !nums[apnNumeric(a)] {
			continue
		}
		merged = append(merged, a)
	}
	// 有的 ROM 把真实 APN 也写成 sub_id=-1，这时退回只按运营商编码挑，
	// 后面那一步去重会把模板里重复的同名 APN 压成一条。
	if len(merged) == 0 {
		for _, a := range all {
			if len(nums) > 0 && !nums[apnNumeric(a)] {
				continue
			}
			merged = append(merged, a)
		}
	}
	merged = dedupeAPNs(merged)
	if len(merged) == 0 {
		return nil, "该运营商编码下没有可用的 APN"
	}

	names := map[int]string{}
	for _, c := range cards {
		names[c.ID] = c.Name
	}
	curID := currentAPNID()
	for i := range merged {
		if n, ok := names[merged[i].SubID]; ok {
			merged[i].SubName = n
		} else if merged[i].SubID > 0 {
			merged[i].SubName = fmt.Sprintf("卡%d", merged[i].SubID)
		}
		if curID > 0 && merged[i].ID == curID {
			merged[i].Current = true
		}
	}
	sort.SliceStable(merged, func(i, j int) bool {
		if merged[i].Current != merged[j].Current {
			return merged[i].Current
		}
		if merged[i].SubID != merged[j].SubID {
			return merged[i].SubID < merged[j].SubID
		}
		return merged[i].ID < merged[j].ID
	})
	return merged, ""
}

// apnNumeric 返回一行 APN 的运营商编码：优先 numeric 字段，
// 缺了再用 mcc+mnc 拼——模板行常常只有 mcc/mnc。
func apnNumeric(a APN) string {
	if n := strings.TrimSpace(a.Numeric); n != "" {
		return normPLMN(n)
	}
	return normPLMN(a.Mcc + a.Mnc)
}

// normPLMN 把运营商编码补成标准 PLMN（MCC 3 位 + MNC 2 位）。
//
// 这是个真机上踩出来的坑：siminfo 的 mnc 字段经常被去掉前导零
// （联通 460/06 存成 "6"、460/01 存成 "1"），拼出来是 4 位的 "4606"；
// 而 telephony/carriers 表里的 numeric 是 5 位的 "46006"。两边永远对不上，
// 结果就是「当前正在用的 APN 不出现在列表里、所有条目 current 都是 false」。
// 所以两侧一律过这个函数再比较。
func normPLMN(s string) string {
	s = strings.TrimSpace(s)
	switch len(s) {
	case 4:
		// MCC(3) + 1 位 MNC，补一个前导零
		return s[:3] + "0" + s[3:]
	case 5, 6:
		return s
	default:
		return s
	}
}

// dedupeAPNs 把模板里重复的同一档 APN 压掉。
// 判重键是「运营商编码 + APN 接入点 + 类型」，名字不同的保留——
// 用户自己加的 "联通优选" 和系统自带的 "3GNET" 指向同一个接点但名字不同，
// 两个都得留着让人挑。current=1 的那条优先作为代表。
func dedupeAPNs(list []APN) []APN {
	type key struct{ num, apn, typ, name string }
	out := []APN{}
	idx := map[key]int{}
	for _, a := range list {
		k := key{
			num:  apnNumeric(a),
			apn:  strings.ToLower(strings.TrimSpace(a.APN)),
			typ:  strings.ToLower(strings.TrimSpace(a.Type)),
			name: strings.ToLower(strings.TrimSpace(a.Name)),
		}
		if k.apn == "" {
			// 少数模板行没有 apn 字段，退回用名字当键，别全部并成一条
			k.apn = k.name
		}
		if pos, ok := idx[k]; ok {
			if a.Current && !out[pos].Current {
				out[pos] = a
			}
			continue
		}
		idx[k] = len(out)
		out = append(out, a)
	}
	return out
}

// currentAPNID 读当前生效的 APN id。
func currentAPNID() int {
	if res := runCmd("content query --uri content://telephony/carriers/preferapn --projection _id", 6*time.Second); res.OK() {
		if strings.Contains(res.Out, "Row:") {
			if m := reRowField.FindStringSubmatch(res.Out); m != nil {
				if id := atoiSafe(m[2]); id > 0 {
					return id
				}
			}
		}
	}
	// 老系统或部分 ROM 用 settings 存
	if v := strings.TrimSpace(runText("settings get global preferred_apn", 4*time.Second)); v != "" && v != "null" {
		return atoiSafe(v)
	}
	return 0
}

// APNAttempt 是一次切换尝试的记录。失败时把它整段甩给用户看，
// 而不是只回一句「切换失败」——不然在真机上根本没法查。
type APNAttempt struct {
	Strategy string `json:"strategy"`
	Command  string `json:"command"`
	Code     int    `json:"code"`
	OK       bool   `json:"ok"`
	Output   string `json:"output"`
}

// currentSubID 取当前数据卡的 subId。
// 直接从 preferapn 行读：siminfo 的第一行不一定是数据卡，三卡机上这样取必错
// （真机实测：siminfo 第一行是电信 subId=1，实际数据卡是联通 subId=3）。
func currentSubID() int {
	res := runCmd("content query --uri content://telephony/carriers/preferapn --projection sub_id", 6*time.Second)
	if res.OK() {
		for _, line := range strings.Split(res.Out, "\n") {
			if f := rowFields(line); f != nil {
				if id := atoiSafe(f["sub_id"]); id > 0 {
					return id
				}
			}
		}
	}
	return 0
}

// restartData 重启数据连接，多数 ROM 只有这一步之后才会按新 APN 重拨。
func restartData() {
	_ = runCmd("svc data disable", 6*time.Second)
	time.Sleep(2 * time.Second)
	_ = runCmd("svc data enable", 6*time.Second)
}

// APNRow 是 carriers 表里一行的字段。切换时要把目标行照抄进 preferapn 那一行。
type APNRow struct {
	ID              int
	APN             string
	Name            string
	Type            string
	User            string
	Password        string
	Proxy           string
	Port            string
	Server          string
	Protocol        string
	RoamingProtocol string
	SubID           int
}

// readAPNFieldRaw 用单字段投影读一个字段，把 = 之后的全部内容当成值。
//
// carriers 的行是 `_id=4058, name=5gnet-pro, type=default,supl` 这种逗号分隔文本，
// 按字段正则切会得到 type=default，把后面的 supl 丢掉。type / protocol 这类
// 多值字段必须单独查一次（单字段投影时整行只有一个 k=v，逗号全属于值）。
func readAPNFieldRaw(id int, field string) string {
	cmd := fmt.Sprintf("content query --uri content://telephony/carriers --projection %s --where _id=%d", field, id)
	res := runCmd(cmd, 8*time.Second)
	if !res.OK() {
		return ""
	}
	for _, line := range strings.Split(res.Out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "Row:") {
			continue
		}
		if i := strings.Index(line, field+"="); i >= 0 {
			return strings.TrimSpace(line[i+len(field)+1:])
		}
	}
	return ""
}

// queryAPNRow 读 carriers 表里指定 id 的一行。
func queryAPNRow(id int) (*APNRow, error) {
	res := runCmd(fmt.Sprintf("content query --uri content://telephony/carriers --where _id=%d", id), 8*time.Second)
	if !res.OK() {
		return nil, fmt.Errorf("查询 APN %d 失败：%s", id, firstLine(res.Text()))
	}
	for _, line := range strings.Split(res.Out, "\n") {
		f := rowFields(line)
		if f == nil || atoiSafe(f["_id"]) != id {
			continue
		}
		row := &APNRow{
			ID:              id,
			APN:             f["apn"],
			Name:            f["name"],
			Type:            f["type"],
			User:            f["user"],
			Password:        f["password"],
			Proxy:           f["proxy"],
			Port:            f["port"],
			Server:          f["server"],
			Protocol:        f["protocol"],
			RoamingProtocol: f["roaming_protocol"],
			SubID:           atoiSafe(f["sub_id"]),
		}
		// 多值字段单独再读一次，别把 "default,supl" 截成 "default"
		if v := readAPNFieldRaw(id, "type"); v != "" {
			row.Type = v
		}
		return row, nil
	}
	return nil, fmt.Errorf("APN %d 在 carriers 表里查不到", id)
}

// buildAPNCopyArgs 拼出「把目标行抄进当前行」的 --bind 参数。
// 只抄数据连接会读的字段；含冒号/空格的字段跳过（--bind 本身用冒号分隔）。
func buildAPNCopyArgs(t *APNRow) []string {
	pairs := [][2]string{
		{"apn", t.APN},
		{"name", t.Name},
		{"type", t.Type},
		{"protocol", t.Protocol},
		{"roaming_protocol", t.RoamingProtocol},
		{"user", t.User},
		{"password", t.Password},
		{"proxy", t.Proxy},
		{"port", t.Port},
		{"server", t.Server},
	}
	args := []string{}
	for _, p := range pairs {
		v := p[1]
		if v == "" || strings.ContainsAny(v, ": ") {
			continue
		}
		args = append(args, "--bind", p[0]+":s:"+v)
	}
	return args
}

// dataConnExtra 从 dumpsys connectivity 里抠出当前蜂窝网络实际拨号用的 APN。
// 真机输出形如：extra: 5gnet, failover: false。
func dataConnExtra() string {
	res := runCmd("dumpsys connectivity", 10*time.Second)
	if !res.OK() {
		return ""
	}
	for _, line := range strings.Split(res.Out, "\n") {
		if !strings.Contains(line, "type: MOBILE") || !strings.Contains(line, "extra: ") {
			continue
		}
		rest := line[strings.Index(line, "extra: ")+len("extra: "):]
		if i := strings.Index(rest, ","); i > 0 {
			return strings.TrimSpace(rest[:i])
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

// switchAPN 切首选 APN。
//
// 真机实测（一加 8T / ColorOS / Android 11）推翻了原来的四条路径：
//   - update/insert content://telephony/carriers/preferapn：静默丢弃，无输出、无异常、数据不变
//   - settings put global preferred_apn：该机 preferapn 为 null，系统根本不读
//   - content call --method setPreferredApn：返回 null
//   - 改 current 字段：DataConnection 运行时立刻改回来
//
// 唯一真正生效的做法：preferapn 就是 carriers 表里 current=1 的那一行，
// 把目标 APN 的字段抄进这一行即可，preferapn 立刻跟着变；再 svc data disable/enable
// 触发重拨，dumpsys connectivity 的 extra 会显示新 APN。
func switchAPN(id int) (string, []APNAttempt, error) {
	if id <= 0 {
		return "", nil, fmt.Errorf("APN id 不合法")
	}
	attempts := []APNAttempt{}

	curID := currentAPNID()
	if curID <= 0 {
		return "", attempts, fmt.Errorf("读不到当前首选 APN（preferapn 为空），无法切换")
	}
	if curID == id {
		return fmt.Sprintf("当前已经是 APN id=%d，无需切换", id), attempts, nil
	}

	target, err := queryAPNRow(id)
	if err != nil {
		return "", attempts, err
	}
	if target.APN == "" {
		return "", attempts, fmt.Errorf("APN id=%d 的 apn 字段为空，拒绝切换", id)
	}

	bindArgs := buildAPNCopyArgs(target)
	cmd := fmt.Sprintf("content update --uri content://telephony/carriers --where _id=%d %s",
		curID, strings.Join(bindArgs, " "))
	res := runCmd(cmd, 12*time.Second)
	attempts = append(attempts, APNAttempt{
		Strategy: "copy into preferapn row",
		Command:  cmd,
		Code:     res.Code,
		OK:       res.OK(),
		Output:   firstLine(res.Text()),
	})

	// 回读校验：preferapn 那一行的 apn 必须已经等于目标 apn
	cur, _ := queryAPNRow(curID)
	if cur == nil || cur.APN != target.APN {
		curAPN := ""
		if cur != nil {
			curAPN = cur.APN
		}
		return "", attempts, fmt.Errorf("切换 APN 失败：目标 %s，写后当前行仍是 %s。这台 ROM 可能锁了 APN 写入", target.APN, curAPN)
	}

	restartData()
	deadline := time.Now().Add(15 * time.Second)
	state := ""
	for {
		state = dataConnExtra()
		if state == target.APN || time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	attempts = append(attempts, APNAttempt{
		Strategy: "verify after data restart",
		Command:  "dumpsys connectivity | extra:",
		OK:       state == target.APN,
		Output:   "拨号 APN：" + state,
	})
	if state == target.APN {
		return fmt.Sprintf("已切换 APN 为 %s（id=%d，改的是 preferapn 行 id=%d）并重拨成功", target.APN, id, curID), attempts, nil
	}
	return fmt.Sprintf("数据库里已切换为 %s，但拨号仍显示 %s，稍等一会再看", target.APN, state), attempts, nil
}

// snapshotAPN 把 carriers 表里指定 id 的一行整行取下来做备份。
func snapshotAPN(id int) *APNBackup {
	row, err := queryAPNRow(id)
	if err != nil || row == nil || row.APN == "" {
		return nil
	}
	return &APNBackup{
		ID:              row.ID,
		APN:             row.APN,
		Name:            row.Name,
		Type:            row.Type,
		User:            row.User,
		Password:        row.Password,
		Proxy:           row.Proxy,
		Port:            row.Port,
		Server:          row.Server,
		Protocol:        row.Protocol,
		RoamingProtocol: row.RoamingProtocol,
		SubID:           row.SubID,
		At:              time.Now().Format("2006-01-02 15:04"),
	}
}

// restoreAPN 把备份写回 preferapn 行，相当于「撤销切换」。
func restoreAPN(b *APNBackup) (string, []APNAttempt, error) {
	if b == nil || b.APN == "" {
		return "", nil, fmt.Errorf("还没有备份过原始 APN（第一次切换时才会自动备份）")
	}
	// 写到当前 preferapn 行上：用户可能换过卡，备份里那个 id 已经不代表当前数据卡。
	dst := currentAPNID()
	if dst <= 0 {
		dst = b.ID
	}
	if dst <= 0 {
		return "", nil, fmt.Errorf("读不到当前首选 APN，无法还原")
	}
	row := &APNRow{
		ID:              dst,
		APN:             b.APN,
		Name:            b.Name,
		Type:            b.Type,
		User:            b.User,
		Password:        b.Password,
		Proxy:           b.Proxy,
		Port:            b.Port,
		Server:          b.Server,
		Protocol:        b.Protocol,
		RoamingProtocol: b.RoamingProtocol,
		SubID:           b.SubID,
	}
	args := buildAPNCopyArgs(row)
	cmd := fmt.Sprintf("content update --uri content://telephony/carriers --where _id=%d %s", dst, strings.Join(args, " "))
	res := runCmd(cmd, 12*time.Second)
	attempts := []APNAttempt{{
		Strategy: "restore original row",
		Command:  cmd,
		Code:     res.Code,
		OK:       res.OK(),
		Output:   firstLine(res.Text()),
	}}

	cur, _ := queryAPNRow(dst)
	if cur == nil || cur.APN != b.APN {
		got := ""
		if cur != nil {
			got = cur.APN
		}
		return "", attempts, fmt.Errorf("还原失败：目标是 %s，写后这一行是 %s", b.APN, got)
	}

	restartData()
	deadline := time.Now().Add(15 * time.Second)
	state := ""
	for {
		state = dataConnExtra()
		if state == b.APN || time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	attempts = append(attempts, APNAttempt{
		Strategy: "verify after data restart",
		Command:  "dumpsys connectivity | extra:",
		OK:       state == b.APN,
		Output:   "拨号 APN：" + state,
	})
	if state == b.APN {
		return fmt.Sprintf("已还原为 %s（备份时间 %s）并重拨成功", b.APN, b.At), attempts, nil
	}
	return fmt.Sprintf("数据库里已还原为 %s，但拨号仍显示 %s，稍等再看", b.APN, state), attempts, nil
}

// APNDiag 是 APN 排障快照：每一行都是真机上跑出来的原文。
type APNDiag struct {
	Root         bool         `json:"root"`
	Uid          string       `json:"uid"`
	Numeric      string       `json:"numeric"`
	SubID        int          `json:"sub_id"`
	PreferRaw    string       `json:"prefer_raw"`
	SettingsVal  string       `json:"settings_value"`
	SimInfo      []string     `json:"sim_info"`
	CarrierCount int          `json:"carrier_count"`
	CarrierErr   string       `json:"carrier_err"`
	DataState    string       `json:"data_state"`
	Hints        []string     `json:"hints"`
	Attempts     []APNAttempt `json:"attempts,omitempty"`
}

// DiagnoseAPN 收集 APN 切换所需的全部现场信息。
func DiagnoseAPN() APNDiag {
	d := APNDiag{}
	idOut := strings.TrimSpace(runText("id", 4*time.Second))
	d.Uid = firstLine(idOut)
	d.Root = strings.Contains(idOut, "uid=0")
	d.Numeric = strings.TrimSpace(runText("getprop gsm.operator.numeric", 4*time.Second))
	if d.Numeric == "" {
		d.Numeric = strings.TrimSpace(runText("getprop gsm.sim.operator.numeric", 4*time.Second))
	}
	// 没服务时这个 getprop 会给 "," 或空串（双卡拼接留下的逗号），
	// 直接显示出来就像面板抽风。退回 preferapn 行里的 numeric / mcc+mnc。
	numFromProp := plmnOK(d.Numeric)

	d.SubID = currentSubID()

	if res := runCmd("content query --uri content://telephony/carriers/preferapn", 6*time.Second); res.OK() {
		d.PreferRaw = firstN(res.Out, 6)
	} else {
		d.PreferRaw = "查询失败：" + firstLine(res.Text())
	}

	if !numFromProp {
		raw := d.Numeric
		if n := plmnFromRow(d.PreferRaw); plmnOK(n) {
			d.Numeric = n
			if raw != "" && raw != n {
				d.Hints = append(d.Hints, fmt.Sprintf("getprop 的 operator.numeric 是 %q（没服务时的占位），改用当前 APN 行的 %s", raw, n))
			}
		} else {
			d.Numeric = ""
			d.Hints = append(d.Hints, fmt.Sprintf("operator.numeric 是 %q，APN 行也拼不出运营商编码：当前卡没注册上，先确认有信号", raw))
		}
	}

	if v := strings.TrimSpace(runText("settings get global preferred_apn", 4*time.Second)); v != "" {
		d.SettingsVal = v
	}

	if res := runCmd("content query --uri content://telephony/siminfo --projection _id:sim_id:display_name:number", 6*time.Second); res.OK() {
		d.SimInfo = splitLines(firstN(res.Out, 8))
	}

	list, errText := listAPNs()
	d.CarrierCount = len(list)
	d.CarrierErr = errText

	if res := runCmd("dumpsys telephony.registry", 10*time.Second); res.OK() {
		for _, line := range strings.Split(res.Out, "\n") {
			trim := strings.TrimSpace(line)
			if strings.HasPrefix(trim, "mDataConnectionState=") || strings.HasPrefix(trim, "mServiceState=") {
				d.DataState = firstLine(trim)
				break
			}
		}
	}

	switch {
	case !d.Root:
		d.Hints = append(d.Hints, "当前不是 root：content update 基本会被拒，请用模块或 su 启动 hotspotd")
	case d.PreferRaw == "" || strings.Contains(d.PreferRaw, "Row: 0 _id=0") || strings.Contains(d.PreferRaw, "No result found"):
		d.Hints = append(d.Hints, "preferapn 读不到内容：确认数据卡已启用，APN 表才有行")
	}
	if d.PreferRaw != "" && !strings.Contains(d.PreferRaw, "No result found") {
		d.Hints = append(d.Hints, "切换原理：改 preferapn 指向那一行的字段（preferapn 本身是只读视图，直接 update 会被静默丢弃）")
	}
	if d.SettingsVal == "null" {
		d.Hints = append(d.Hints, "settings.preferred_apn 为 null：这台 ROM 不靠 settings 记 APN，切 APN 不要走 settings 路径")
	}
	if d.SettingsVal != "null" && d.SettingsVal != "" {
		if cur := currentAPNID(); cur > 0 && atoiSafe(d.SettingsVal) != cur {
			d.Hints = append(d.Hints, fmt.Sprintf("settings(=%s) 与 preferapn(=%d) 不一致：这台 ROM 可能只认其中一处", d.SettingsVal, cur))
		}
	}
	if d.CarrierCount == 0 && d.CarrierErr != "" {
		d.Hints = append(d.Hints, "carriers 列表读不到："+d.CarrierErr+"（双卡机要先按 mcc/mnc 过滤）")
	}
	if d.SubID > 0 {
		d.Hints = append(d.Hints, fmt.Sprintf("检测到 subId=%d，切换会额外走 preferapn/subId 这条路径", d.SubID))
	}
	return d
}

// firstN 取前 n 行，避免把 provider 的整页输出塞进日志。
func firstN(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

func splitLines(text string) []string {
	out := []string{}
	for _, line := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ---------------------------------------------------------------- 充电控制

type chargeNode struct {
	Node   string
	Label  string
	Stop   string // 停止充电时写入的值
	Resume string // 恢复充电时写入的值
}

var chargeNodeCandidates = []chargeNode{
	{"/sys/class/power_supply/battery/charging_enabled", "charging_enabled（0=停）", "0", "1"},
	{"/sys/class/power_supply/battery/input_suspend", "input_suspend（1=停）", "1", "0"},
	{"/sys/class/power_supply/battery/batt_slate_mode", "batt_slate_mode（1=停）", "1", "0"},
	{"/sys/class/power_supply/battery/charge_disable", "charge_disable（1=停）", "1", "0"},
}

// detectChargeNode 探测本机可写的停充节点。
func detectChargeNode() (chargeNode, bool) {
	for _, cand := range chargeNodeCandidates {
		if !fileExists(cand.Node) {
			continue
		}
		current := strings.TrimSpace(runText("cat "+shellQuote(cand.Node), 4*time.Second))
		if current == "" {
			continue
		}
		// 能读出来当前值，再写回同一个值验证可写，不动实际状态
		res := runCmd(fmt.Sprintf("echo %s > %s", shellQuote(current), shellQuote(cand.Node)), 4*time.Second)
		if res.Code != 0 {
			continue
		}
		return cand, true
	}
	return chargeNode{}, false
}

func writeChargeNode(node chargeNode, stop bool) error {
	val := node.Resume
	if stop {
		val = node.Stop
	}
	res := runCmd(fmt.Sprintf("echo %s > %s", shellQuote(val), shellQuote(node.Node)), 4*time.Second)
	if res.Code != 0 {
		text := res.Text()
		if text == "" {
			text = "写入失败"
		}
		return fmt.Errorf("写 %s 失败：%s", node.Node, firstLine(text))
	}
	return nil
}

// ---------------------------------------------------------------- 通知

// notifyAndroid 走系统的 cmd notification，模块/App 都不需要常驻通知通道。
func notifyAndroid(title, body string) error {
	tag := "hotspot_panel"
	cmd := fmt.Sprintf("cmd notification post -S bigtext -t %s %s %s",
		shellQuote(title), shellQuote(tag), shellQuote(body))
	res := runCmd(cmd, 6*time.Second)
	if res.Code != 0 {
		text := res.Text()
		if text == "" {
			text = "cmd notification 不可用"
		}
		return fmt.Errorf("%s", firstLine(text))
	}
	return nil
}

// ---------------------------------------------------------------- 告警状态机

type alertLevel int

const (
	alertOK alertLevel = iota
	alertLow
	alertCritical
	alertEmergency
)

func (l alertLevel) String() string {
	switch l {
	case alertLow:
		return "low"
	case alertCritical:
		return "critical"
	case alertEmergency:
		return "emergency"
	default:
		return "ok"
	}
}

// alerter 决定"什么时候该发通知"：跨档必发，同档按间隔重复。
type alerter struct {
	mu       sync.Mutex
	level    alertLevel
	lastAt   time.Time
	lastBody string
	history  []string
}

func newAlerter() *alerter {
	return &alerter{level: alertOK}
}

// decide 返回是否要发通知，以及标题正文。纯函数部分方便单测。
func batteryAlertLevel(level int, cfg PhoneAlerts) alertLevel {
	if !cfg.Enabled || level < 0 {
		return alertOK
	}
	switch {
	case level <= cfg.Emergency:
		return alertEmergency
	case level <= cfg.Critical:
		return alertCritical
	case level <= cfg.Warn:
		return alertLow
	default:
		return alertOK
	}
}

func batteryAlertText(level int, lv alertLevel, plugged string) (string, string) {
	charging := ""
	if plugged != "" && plugged != "none" {
		charging = "（正在充电）"
	}
	switch lv {
	case alertEmergency:
		return "电量告急", fmt.Sprintf("电量只剩 %d%%，马上要关机了%s，赶紧插电", level, charging)
	case alertCritical:
		return "电量很低", fmt.Sprintf("电量 %d%%%s，撑不了多久了", level, charging)
	case alertLow:
		return "电量偏低", fmt.Sprintf("电量 %d%%%s，记得充电", level, charging)
	}
	return "", ""
}

// next 根据当前电量决定是否通知。返回 (是否通知, 标题, 正文, 当前档)。
func (a *alerter) next(b PhoneBattery, cfg PhoneAlerts, now time.Time) (bool, string, string, alertLevel) {
	a.mu.Lock()
	defer a.mu.Unlock()

	lv := batteryAlertLevel(b.Level, cfg)

	if lv == alertOK {
		if a.level != alertOK {
			// 从告警档恢复，发一次"恢复"提示
			prev := a.level
			a.level = alertOK
			a.lastAt = now
			a.lastBody = ""
			txt := fmt.Sprintf("电量回到 %d%%，告警解除", b.Level)
			a.record(now, "恢复", txt)
			if prev >= alertCritical {
				return true, "电量恢复", txt, alertOK
			}
			return false, "", "", alertOK
		}
		return false, "", "", alertOK
	}

	interval := time.Duration(cfg.RenotifyMin) * time.Minute
	if interval < time.Minute {
		interval = time.Minute
	}
	if lv == alertEmergency && interval > 5*time.Minute {
		interval = 5 * time.Minute
	}

	changed := lv != a.level
	due := now.Sub(a.lastAt) >= interval

	if changed || due {
		t, body := batteryAlertText(b.Level, lv, b.Plugged)
		a.level = lv
		a.lastAt = now
		a.lastBody = body
		a.record(now, t, body)
		return true, t, body, lv
	}
	return false, "", "", lv
}

func (a *alerter) record(now time.Time, title, body string) {
	line := fmt.Sprintf("%s %s：%s", now.Format("01-02 15:04"), title, body)
	a.history = append(a.history, line)
	if len(a.history) > 30 {
		a.history = a.history[len(a.history)-30:]
	}
}

func (a *alerter) historyCopy() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, len(a.history))
	copy(out, a.history)
	return out
}

func (a *alerter) currentLevel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.level.String()
}

func (a *alerter) silentLevel() alertLevel {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.level
}

func (a *alerter) setLevel(lv alertLevel) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.level = lv
}

// ---------------------------------------------------------------- 汇总枢纽

// PhoneHub 负责采集手机状态、执行充电保护、触发告警。
type PhoneHub struct {
	mock            bool
	mu              sync.Mutex
	at              time.Time
	data            map[string]any
	node            chargeNode
	nodeOK          bool
	nodeOnce        sync.Once
	stopped         bool      // 硬件当前是否处于停充
	holdLevel       bool      // 电量保护要求停充
	holdTemp        bool      // 温控要求停充
	holdSmart       bool      // 智慧充电要求停充
	lastStop        time.Time // 上次电量侧真正停充的时刻
	lastResume      time.Time // 上次电量侧真正恢复的时刻
	lastTempStop    time.Time // 上次温控停充的时刻，和电量侧分开计时
	lastTempResume  time.Time // 上次温控恢复的时刻
	lastSmartStop   time.Time // 上次智慧充电停充的时刻
	lastSmartResume time.Time // 上次智慧充电回充的时刻
	lastVerify      time.Time // 上次核对节点实际值
	rewrites        int       // 系统把停充改回去、被我们重写的次数
	lastTick        time.Time // 上次轮询心跳，用于判断轮询有没有卡住
	lastPlugged     string    // 上次看到的供电状态，用于识别"插上/拔掉电源"那一刻
	deep            deepCache // 深度诊断结果缓存
	alerts          *alerter
	mockAPN         int
	refreshing      bool      // 后台正在补采一份新快照
	refreshSince    time.Time // 这次后台补采是什么时候开始的
	lastBattery     PhoneBattery
	lastBatteryAt   time.Time
	dataRev         uint64 // 生成 h.data 时的配置版本，见 Snapshot

	// APN 列表读一次要两三秒（content query + 逐条 sub_id 关系），
	// 而面板首页每次刷新都带上它。缓存 30 秒，切换/还原时主动失效。
	apnMu    sync.Mutex
	apnCache []APN
	apnErr   string
	apnAt    time.Time
	// apnFile 是 APN 列表的落盘副本。冷启动那一屏必然撞上"缓存空、要读
	// dumpsys"，真机上实测要 10 秒，下拉框只能是"读取中"；有盘上副本就先
	// 拿它顶着，后台再悄悄读一次真的。
	apnFile    string
	apnLoading bool
}

func NewPhoneHub(mock bool) *PhoneHub {
	h := &PhoneHub{mock: mock, alerts: newAlerter(), mockAPN: 1}
	return h
}

// SetCacheDir 指定 APN 落盘缓存的位置（只有真机模式用）。
func (h *PhoneHub) SetCacheDir(dir string) {
	if h.mock || dir == "" {
		return
	}
	h.apnMu.Lock()
	h.apnFile = filepath.Join(dir, "apn_cache.json")
	h.apnMu.Unlock()
	h.loadAPNDisk()
}

type apnDiskFile struct {
	At   int64 `json:"at"`
	List []APN `json:"list"`
}

func (h *PhoneHub) loadAPNDisk() {
	h.apnMu.Lock()
	path := h.apnFile
	h.apnMu.Unlock()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var f apnDiskFile
	if json.Unmarshal(data, &f) != nil || len(f.List) == 0 {
		return
	}
	h.apnMu.Lock()
	// 只要内存里还没有更新鲜的数据就用盘上的
	if h.apnCache == nil {
		h.apnCache = f.List
		h.apnAt = time.Unix(f.At, 0)
	}
	h.apnMu.Unlock()
}

func (h *PhoneHub) saveAPNDisk(list []APN) {
	h.apnMu.Lock()
	path := h.apnFile
	h.apnMu.Unlock()
	if path == "" || list == nil {
		return
	}
	data, err := json.Marshal(apnDiskFile{At: time.Now().Unix(), List: list})
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// Snapshot 带 3 秒缓存，避免每次 /api/state 都拉 dumpsys。
// 缓存同时绑配置版本号：配置一改（哪怕只改了个开关），下一次必然重采，
// 否则面板会先显示旧值、几秒后才跳成新值。
func (h *PhoneHub) Snapshot(cfg *Config) map[string]any {
	rev := cfg.Rev()
	h.mu.Lock()
	at, cached, cachedRev := h.at, h.data, h.dataRev
	h.mu.Unlock()
	if cached != nil && cachedRev == rev && time.Since(at) < 3*time.Second {
		return cached
	}
	// 有旧数据就先给旧的，后台补一份新的。
	//
	// 真机上重新采集一轮要跑好几个 dumpsys（telephony / battery / …），
	// 负载高的时候能到 2~9 秒。以前这里是同步等，于是面板每隔三秒就有一
	// 次"卡住不动"，用户以为面板挂了。手机状态本来就没有"必须精确到毫秒"
	// 的需求，先给上一份、标个 age_s，比让页面转圈强。
	if cached != nil {
		// 配置刚改过（rev 变了）也照样先给旧数据，只是把"纯配置"的那几项
		// 就地覆盖成新值——告警阈值、充电档位这些都不需要跑 shell，改完
		// 立刻就能看到，电池/信号那部分等后台补。
		h.refreshAsync(cfg)
		out := make(map[string]any, len(cached)+2)
		for k, v := range cached {
			out[k] = v
		}
		h.overlayConfig(out, cfg)
		out["stale"] = true
		out["age_s"] = int(time.Since(at).Seconds())
		return out
	}
	return h.Refresh(cfg)
}

// overlayConfig 把只依赖配置的字段原地刷新一遍（不碰硬件）。
func (h *PhoneHub) overlayConfig(out map[string]any, cfg *Config) {
	alerts := cfg.PhoneAlertsCopy()
	out["alerts"] = alerts
	if ch, ok := out["charge"].(map[string]any); ok {
		g := cfg.ChargeGuardCopy()
		ch["enabled"] = g.Enabled
		ch["stop_at"] = g.StopAt
		ch["resume_at"] = g.ResumeAt
		ch["min_interval_min"] = g.MinIntervalMin
		tg := cfg.TempGuardCopy()
		if m, ok := ch["temp_guard"].(map[string]any); ok {
			m["enabled"] = tg.Enabled
			m["stop_at"] = tg.StopAt
			m["resume_at"] = tg.ResumeAt
			m["min_interval_min"] = tg.MinIntervalMin
		}
		sc := cfg.SmartChargeCopy()
		if m, ok := ch["smart_charge"].(map[string]any); ok {
			m["enabled"] = sc.Enabled
			m["target"] = sc.Target
			m["from"] = sc.From
			m["to"] = sc.To
			m["fill_lead_min"] = sc.FillLeadMin
			m["hysteresis"] = sc.Hysteresis
			m["cool_down_c"] = sc.CoolDownC
		}
	}
}

// refreshAsync 起一个后台补采，已经在跑就不重复起。
//
// 面板轮询密度再高，同一时刻也只有一个采集在跑，不会因为几个人同时开
// 面板把手机 shell 打满。
func (h *PhoneHub) refreshAsync(cfg *Config) {
	h.mu.Lock()
	if h.refreshing {
		// 卡住超过 30 秒就当它丢了，允许再起一个（Refresh 自己都有超时，
		// 正常不会走到这里，纯保险）。
		if time.Since(h.refreshSince) < 30*time.Second {
			h.mu.Unlock()
			return
		}
	}
	h.refreshing = true
	h.refreshSince = time.Now()
	h.mu.Unlock()

	go func() {
		defer func() {
			h.mu.Lock()
			h.refreshing = false
			h.mu.Unlock()
		}()
		h.Refresh(cfg)
	}()
}

// Refresh 强制重新采集一次。
// LastBattery 返回最近一次读到的电池状态，顺手把结果缓存下来。
// 省电逻辑每轮都要电量，没必要为此多跑一次 dumpsys。
func (h *PhoneHub) LastBattery() PhoneBattery {
	h.mu.Lock()
	b, at := h.lastBattery, h.lastBatteryAt
	h.mu.Unlock()
	if b.OK && time.Since(at) < 20*time.Second {
		return b
	}
	return h.RefreshBattery()
}

// RefreshBattery 强制读一次电池并记缓存。
func (h *PhoneHub) RefreshBattery() PhoneBattery {
	b := h.readBattery()
	h.mu.Lock()
	h.lastBattery, h.lastBatteryAt = b, time.Now()
	h.mu.Unlock()
	return b
}

func (h *PhoneHub) Refresh(cfg *Config) map[string]any {
	battery := h.readBattery()
	signal := h.readSignal()

	data := map[string]any{
		"battery":     battery,
		"signal":      signal,
		"alerts":      cfg.PhoneAlertsCopy(),
		"charge":      h.chargeState(cfg, battery),
		"alert_level": h.alerts.currentLevel(),
		"alert_log":   h.alerts.historyCopy(),
		"apn_cached":  h.mock,
	}

	h.mu.Lock()
	h.data = data
	h.at = time.Now()
	h.dataRev = cfg.Rev()
	h.lastBattery, h.lastBatteryAt = battery, time.Now()
	h.mu.Unlock()
	return data
}

func (h *PhoneHub) readBattery() PhoneBattery {
	if h.mock {
		level := 46
		// mock 下电量缓慢下降，方便看告警效果
		level = 46 - int(time.Now().Unix()/180)%30
		if level < 3 {
			level = 3
		}
		b := PhoneBattery{
			OK:         true,
			Level:      level,
			Scale:      100,
			Status:     3,
			StatusText: "放电中",
			Health:     "良好",
			TempC:      31.5,
			VoltageMV:  3980,
			Plugged:    "none",
			Present:    true,
			Technology: "Li-ion",
		}
		if h.chargeNode() != "" && h.isStopped() {
			b.StatusText = "已停充（充电保护）"
		}
		return b
	}
	return collectBattery()
}

func (h *PhoneHub) readSignal() Signal {
	if h.mock {
		return Signal{
			OK:          true,
			Level:       3,
			Rsrp:        -92,
			Rsrq:        -9,
			Rssi:        -67,
			Sinr:        14,
			Operator:    "CMCC",
			NetworkType: "LTE",
			DataState:   "CONNECTED",
			SimState:    "READY",
		}
	}
	return collectSignal()
}

func (h *PhoneHub) chargeNode() string {
	h.nodeOnce.Do(func() {
		if h.mock {
			h.node = chargeNode{Node: "/sys/class/power_supply/battery/charging_enabled", Label: "charging_enabled（0=停）", Stop: "0", Resume: "1"}
			h.nodeOK = true
			return
		}
		h.node, h.nodeOK = detectChargeNode()
		// 进程重启后内存里的 stopped 是 false，但节点上可能还是上次写下的
		// "停"。不同步的话面板会显示"未停充"，而电量在 76~79 之间时又不会
		// 触发任何动作，手机就一直停在那儿充不进去，看着像保护坏了。
		if h.nodeOK {
			if val, ok := readChargeNodeValue(h.node); ok && val == h.node.Stop {
				h.mu.Lock()
				h.stopped = true
				h.lastStop = time.Now() // 保守起见给足一个冷却窗口
				h.mu.Unlock()
			}
		}
	})
	if !h.nodeOK {
		return ""
	}
	return h.node.Label
}

func (h *PhoneHub) isStopped() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stopped
}

func (h *PhoneHub) chargeState(cfg *Config, b PhoneBattery) map[string]any {
	node := h.chargeNode()
	guard := cfg.ChargeGuardCopy()

	h.mu.Lock()
	stopped := h.stopped
	holdLevel := h.holdLevel
	holdTemp := h.holdTemp
	holdSmart := h.holdSmart
	lastStop := h.lastStop
	lastResume := h.lastResume
	rewrites := h.rewrites
	lastTick := h.lastTick
	h.mu.Unlock()
	temp := cfg.TempGuardCopy()

	// 冷却剩余按"现在"算，不复用上一轮轮询留下的字符串。
	// 轮询是几秒一轮，缓存字符串在面板上会停在旧值，用户看到"还差 2 秒"
	// 挂着一分钟不动，会以为坏了。
	_, cooldown := decideCharge(guard, b.Level, stopped, time.Now(), lastStop, lastResume)

	out := map[string]any{
		"enabled":          guard.Enabled,
		"stop_at":          guard.StopAt,
		"resume_at":        guard.ResumeAt,
		"min_interval_min": guard.MinIntervalMin,
		"node":             node,
		"stopped":          stopped,
		"supported":        node != "",
		"rewrites":         rewrites,
	}
	if !lastStop.IsZero() {
		out["last_stop_at"] = lastStop.Format("15:04:05")
	}
	if !lastResume.IsZero() {
		out["last_resume_at"] = lastResume.Format("15:04:05")
	}
	if cooldown != "" {
		out["cooldown"] = cooldown
	}
	smart := cfg.SmartChargeCopy()
	out["level_hold"] = holdLevel
	out["smart_hold"] = holdSmart
	out["smart_charge"] = map[string]any{
		"enabled":       smart.Enabled,
		"target":        smart.Target,
		"effective":     effectiveTarget(smart, b.TempC),
		"from":          smart.From,
		"to":            smart.To,
		"fill_lead_min": smart.FillLeadMin,
		"hysteresis":    smart.Hysteresis,
		"cool_down_c":   smart.CoolDownC,
		"in_window":     smartWindow(smart.From, smart.To, time.Now()),
	}
	out["temp_hold"] = holdTemp
	out["temp_guard"] = map[string]any{
		"enabled":          temp.Enabled,
		"stop_at":          temp.StopAt,
		"resume_at":        temp.ResumeAt,
		"min_interval_min": temp.MinIntervalMin,
		"current_c":        b.TempC,
	}
	if !lastTick.IsZero() {
		// 轮询心跳：这个数字一直变大说明后台循环卡住了
		out["tick_ago_s"] = int(time.Since(lastTick).Seconds())
	}
	if node == "" {
		out["hint"] = "本机没有可写的停充节点，充电保护不可用"
	} else if stopped {
		switch {
		case holdSmart && !holdTemp && !holdLevel:
			out["hint"] = fmt.Sprintf("智慧充电中：保持 %d%%，%s 前再放行充满", effectiveTarget(smart, b.TempC), smart.To)
		case holdTemp && holdLevel:
			out["hint"] = fmt.Sprintf("已停充：温度要降到 %d℃ 以下、电量要降到 %d%% 以下，两边都满足才恢复", temp.ResumeAt, guard.ResumeAt)
		case holdTemp:
			out["hint"] = fmt.Sprintf("已停充（温度过高），等降到 %d℃ 且过了冷却（%d 分钟）才恢复", temp.ResumeAt, temp.MinIntervalMin)
		case holdLevel:
			out["hint"] = fmt.Sprintf("已停充（电量到上限），等电量降到 %d%% 且过了冷却（%d 分钟）才恢复", guard.ResumeAt, guard.MinIntervalMin)
		}
	}
	return out
}

// Tick 由后台循环调用：执行充电保护，同时判断电量告警。
func (h *PhoneHub) Tick(cfg *Config) {
	h.mu.Lock()
	h.lastTick = time.Now()
	h.mu.Unlock()

	b := h.readBattery()
	if !b.OK {
		return
	}
	h.notifyPlugChange(b, cfg.NotifyCopy())
	h.applyChargeGuard(cfg, b)
	h.fireAlerts(cfg.PhoneAlertsCopy(), b, cfg.NotifyCopy())
}

// notifyPlugChange 只在插上/拔掉电源那一刻发一次通知，带上当时的电量。
// 充电保护主动停充不会改变 Plugged，所以两件事不会混成一条。
func (h *PhoneHub) notifyPlugChange(b PhoneBattery, channels []NotifyChannel) {
	h.mu.Lock()
	prev := h.lastPlugged
	h.lastPlugged = b.Plugged
	h.mu.Unlock()

	// 首次只记基准：进程刚起来时不该补发一条"正在充电"。
	if prev == "" || prev == b.Plugged {
		return
	}

	plugged := b.Plugged != "" && b.Plugged != "none"
	var title, body string
	if plugged {
		title = "开始充电"
		body = fmt.Sprintf("已接上电源，当前电量 %d%%", b.Level)
	} else {
		title = "停止充电"
		body = fmt.Sprintf("电源已断开，当前电量 %d%%", b.Level)
	}
	now := time.Now()
	h.alerts.record(now, title, body)
	if h.mock {
		return
	}
	go func() {
		for _, r := range sendNotifications(channels, title, body) {
			if !r.OK {
				h.alerts.record(time.Now(), "通知失败", r.Label+"："+r.Error)
			}
		}
	}()
}

// chargeAction 是充电保护这一轮该做的事。
type chargeAction int

const (
	actNone chargeAction = iota
	actStop
	actResume
)

// decideCharge 是充电保护的全部判断逻辑，抽出来是为了能直接测。
//
// 三条约束按顺序生效：
//  1. 只有越过阈值才动作（到 StopAt 停，跌到 ResumeAt 恢复）；
//  2. 任何一次动作之后，MinIntervalMin 分钟内不再做相反动作——
//     这就是"一到阈值反复充断"的解药，给电池一个安定的窗口；
//  3. 冷却期内即使越线也只记录原因，不动硬件。
//
// 返回的 reason 用于面板显示当前为什么没动作。
func decideCharge(g ChargeGuard, level int, stopped bool,
	now, lastStop, lastResume time.Time) (chargeAction, string) {

	interval := time.Duration(g.MinIntervalMin) * time.Minute

	if !stopped && level >= g.StopAt {
		if interval > 0 && !lastResume.IsZero() {
			if left := interval - now.Sub(lastResume); left > 0 {
				return actNone, fmt.Sprintf("刚恢复充电，冷却中，还差 %s才允许再停", shortDuration(left))
			}
		}
		return actStop, ""
	}

	if stopped && level <= g.ResumeAt {
		if interval > 0 && !lastStop.IsZero() {
			if left := interval - now.Sub(lastStop); left > 0 {
				return actNone, fmt.Sprintf("刚停止充电，冷却中，还差 %s才允许恢复", shortDuration(left))
			}
		}
		return actResume, ""
	}

	return actNone, ""
}

// shortDuration 把时长写成「3 分 20 秒」这种，面板上比 200.3s 好读。
func shortDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	min := int(d / time.Minute)
	sec := int(d.Seconds()) % 60
	if sec == 0 {
		return fmt.Sprintf("%d 分钟", min)
	}
	return fmt.Sprintf("%d 分 %d 秒", min, sec)
}

// readChargeNodeValue 读节点当前值，用来确认我们写下去的停充有没有被系统改回去。
func readChargeNodeValue(node chargeNode) (string, bool) {
	if node.Node == "" {
		return "", false
	}
	val := strings.TrimSpace(runText("cat "+shellQuote(node.Node), 4*time.Second))
	if val == "" {
		return "", false
	}
	return val, true
}

func (h *PhoneHub) applyChargeGuard(cfg *Config, b PhoneBattery) {
	guard := cfg.ChargeGuardCopy()
	temp := cfg.TempGuardCopy()

	now := time.Now()
	h.mu.Lock()
	holdLevel, holdTemp, holdSmart := h.holdLevel, h.holdTemp, h.holdSmart
	stopped := h.stopped
	lastStop, lastResume := h.lastStop, h.lastResume
	lastTempStop, lastTempResume := h.lastTempStop, h.lastTempResume
	lastSmartStop, lastSmartResume := h.lastSmartStop, h.lastSmartResume
	lastVerify := h.lastVerify
	h.mu.Unlock()

	smart := cfg.SmartChargeCopy()
	levelMsg, tempMsg, smartMsg := "", "", ""

	// ---- 电量侧：沿用 decideCharge，冷却按它自己的 lastStop/lastResume 走
	if !guard.Enabled {
		holdLevel = false
	} else {
		action, _ := decideCharge(guard, b.Level, holdLevel, now, lastStop, lastResume)
		switch action {
		case actStop:
			holdLevel = true
			lastStop = now
			levelMsg = fmt.Sprintf("电量 %d%%，已停止充电（上限 %d%%）", b.Level, guard.StopAt)
		case actResume:
			holdLevel = false
			lastResume = now
			levelMsg = fmt.Sprintf("电量 %d%%，恢复充电（下限 %d%%）", b.Level, guard.ResumeAt)
		}
	}

	// ---- 温度侧：独立计时，绝不和电量侧共用冷却。
	// 共用的话会出现"因为刚按电量恢复过，所以温度 45℃ 也不许停"这种事。
	if !temp.Enabled {
		holdTemp = false
	} else {
		hold, reason := decideTemp(temp, b.TempC, holdTemp, now, lastTempStop, lastTempResume)
		if hold != holdTemp {
			tempMsg = reason
			if hold {
				lastTempStop = now
			} else {
				lastTempResume = now
			}
			holdTemp = hold
		}
	}

	// ---- 智慧充电：保护时段内守目标电量，快出门才放行充满
	if !smart.Enabled {
		holdSmart = false
	} else {
		hold, reason := decideSmart(smart, b.Level, b.TempC, holdSmart, now)
		if hold != holdSmart {
			smartMsg = reason
			if hold {
				lastSmartStop = now
			} else {
				lastSmartResume = now
			}
			holdSmart = hold
		}
	}

	// 三个控制器共用同一个开关：任一方要求停就停，恢复也必须全部松口。
	want := holdLevel || holdTemp || holdSmart

	h.mu.Lock()
	h.holdLevel, h.holdTemp, h.holdSmart = holdLevel, holdTemp, holdSmart
	h.lastStop, h.lastResume = lastStop, lastResume
	h.lastTempStop, h.lastTempResume = lastTempStop, lastTempResume
	h.lastSmartStop, h.lastSmartResume = lastSmartStop, lastSmartResume
	h.mu.Unlock()

	if want != stopped {
		if !h.mock && h.nodeOK {
			if err := writeChargeNode(h.node, want); err != nil {
				h.alerts.record(now, "充电保护", "写停充开关失败："+err.Error())
				return
			}
		}
		h.mu.Lock()
		h.stopped = want
		h.lastVerify = now
		h.mu.Unlock()

		msg := joinGuardReasons(tempMsg, smartMsg, levelMsg)
		if msg == "" {
			msg = fmt.Sprintf("当前电量 %d%%，温度 %.1f℃", b.Level, b.TempC)
		}
		title := "充电保护：已停充"
		if !want {
			title = "充电保护：已恢复充电"
		}
		h.alerts.record(now, "充电保护", msg)
		h.notifyGuard(title, msg, cfg.NotifyCopy())
		return
	}

	// ---- 状态没变：停充期间定期核对节点实际值。
	// OPPO/华为的充电服务看到"在充电但电流为 0"，有的 ROM 会自己把开关改回 1，
	// 不核对的话面板一直显示"已停充"，实际早就偷偷充到 100%。
	// 一分钟核一次足够：就算被改回，一分钟内也充不了几个百分点。
	if stopped && !h.mock && h.nodeOK && now.Sub(lastVerify) >= 60*time.Second {
		if val, ok := readChargeNodeValue(h.node); ok && val != h.node.Stop {
			if err := writeChargeNode(h.node, true); err == nil {
				h.mu.Lock()
				h.rewrites++
				h.lastVerify = now
				n := h.rewrites
				h.mu.Unlock()
				h.alerts.record(now, "充电保护",
					fmt.Sprintf("系统把停充开关改回了 %s，已重新停止（第 %d 次）", val, n))
			}
		} else {
			h.mu.Lock()
			h.lastVerify = now
			h.mu.Unlock()
		}
	}
}

// decideTemp 是温控的判断逻辑，抽出来方便单测。
// 返回 (是否要求停充, 触发原因)。未越线时保持原状态且不产生文案。
//
// 冷却的作用和电量保护一样：温度贴着阈值上下抖时，不能几秒一次地充断。
func decideTemp(g TempGuard, tempC float64, holding bool, now, lastStop, lastResume time.Time) (bool, string) {
	if !g.Enabled {
		return false, ""
	}
	interval := time.Duration(g.MinIntervalMin) * time.Minute
	if !holding && tempC >= float64(g.StopAt) {
		if interval > 0 && !lastResume.IsZero() && now.Sub(lastResume) < interval {
			return false, ""
		}
		return true, fmt.Sprintf("温度 %.1f℃，已停止充电（上限 %d℃）", tempC, g.StopAt)
	}
	if holding && tempC <= float64(g.ResumeAt) {
		if interval > 0 && !lastStop.IsZero() && now.Sub(lastStop) < interval {
			return true, ""
		}
		return false, fmt.Sprintf("温度已降到 %.1f℃，恢复充电（下限 %d℃）", tempC, g.ResumeAt)
	}
	return holding, ""
}

// joinGuardReasons 把温控与电量两边的原因合成一句。温度排前面，
// 因为温度是"必须马上停"的硬约束，电量到上限相对温和。
func joinGuardReasons(parts ...string) string {
	out := []string{}
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "；")
}

// notifyGuard 把充电保护的主动动作也推出去——用户设了保护，就该知道它什么时候动了手。
func (h *PhoneHub) notifyGuard(title, body string, channels []NotifyChannel) {
	if h.mock {
		return
	}
	go func() {
		for _, r := range sendNotifications(channels, title, body) {
			if !r.OK {
				h.alerts.record(time.Now(), "通知失败", r.Label+"："+r.Error)
			}
		}
	}()
}

func (h *PhoneHub) fireAlerts(cfg PhoneAlerts, b PhoneBattery, channels []NotifyChannel) {
	should, title, body, lv := h.alerts.next(b, cfg, time.Now())
	h.alerts.setLevel(lv)
	if !should || h.mock {
		return
	}
	go func() {
		for _, r := range sendNotifications(channels, title, body) {
			if !r.OK {
				h.alerts.record(time.Now(), "通知失败", r.Label+"："+r.Error)
			}
		}
	}()
}

// ListAPN 供 /api/phone/apn 使用。
func (h *PhoneHub) ListAPN() ([]APN, string) {
	if h.mock {
		h.mu.Lock()
		cur := h.mockAPN
		h.mu.Unlock()
		list := []APN{
			{ID: 1, Name: "CMNET", APN: "cmnet", Type: "default,supl", Mcc: "460", Mnc: "00"},
			{ID: 2, Name: "CMWAP", APN: "cmwap", Type: "default,mms", Mcc: "460", Mnc: "00"},
			{ID: 3, Name: "IMS", APN: "ims", Type: "ims", Mcc: "460", Mnc: "00"},
		}
		for i := range list {
			if list[i].ID == cur {
				list[i].Current = true
			}
		}
		return list, ""
	}
	// 缓存版：/api/phone 这种高频接口走这里，30 秒内直接给上次的列表。
	h.apnMu.Lock()
	if h.apnCache != nil {
		list, errText, age := h.apnCache, h.apnErr, time.Since(h.apnAt)
		if age < apnCacheTTL {
			h.apnMu.Unlock()
			return list, errText
		}
		// 过期了也先给旧的：真机冷启动读一次要 10 秒，让面板干等 10 秒
		// 比给一份 30 秒前的列表糟糕得多。后台补读，读到了下次自然就新了。
		h.apnMu.Unlock()
		h.refreshAPNAsync()
		return list, errText
	}
	h.apnMu.Unlock()

	list, errText := listAPNs()
	if list != nil {
		h.apnMu.Lock()
		h.apnCache, h.apnErr, h.apnAt = list, errText, time.Now()
		h.apnMu.Unlock()
		h.saveAPNDisk(list)
	}
	return list, errText
}

// refreshAPNAsync 后台补读一次 APN，读到就更新内存和盘上副本。
// 同一时刻只允许一个在读，否则面板连着刷几屏会拉起一串 dumpsys。
func (h *PhoneHub) refreshAPNAsync() {
	h.apnMu.Lock()
	if h.apnLoading {
		h.apnMu.Unlock()
		return
	}
	h.apnLoading = true
	h.apnMu.Unlock()
	go func() {
		list, errText := listAPNs()
		h.apnMu.Lock()
		h.apnLoading = false
		if list != nil {
			h.apnCache, h.apnErr, h.apnAt = list, errText, time.Now()
		}
		h.apnMu.Unlock()
		if list != nil {
			h.saveAPNDisk(list)
		}
	}()
}

// invalidateAPN 让下次读走真机（切换、还原、删除之后必须调）。
func (h *PhoneHub) invalidateAPN() {
	h.apnMu.Lock()
	h.apnCache, h.apnAt = nil, time.Time{}
	h.apnMu.Unlock()
}

const apnCacheTTL = 30 * time.Second

// SwitchAPN 切换首选 APN，返回逐条尝试记录方便排障。
//
// cfg 用来存「切换前的原始行」。这一步不能省：切换的实现是覆盖 preferapn 行，
// 用户自建的 APN 切走后在 carriers 表里就没了，没备份就永远回不去。
func (h *PhoneHub) SwitchAPN(id int, cfg *Config) (string, []APNAttempt, error) {
	if h.mock {
		if id <= 0 {
			return "", nil, fmt.Errorf("APN id 不合法")
		}
		h.mu.Lock()
		h.mockAPN = id
		h.mu.Unlock()
		return fmt.Sprintf("已切换 APN（id=%d，mock 模式不重启数据）", id), nil, nil
	}
	h.backupOriginalAPN(cfg)
	msg, attempts, err := switchAPN(id)
	h.invalidateAPN()
	return msg, attempts, err
}

// backupOriginalAPN 在首次切换前把 preferapn 行整行存进配置。
// 已经有备份、且备份的就是「当前这一行」时不动它——否则切几次之后
// 备份会被后来覆盖过的内容顶掉，那种备份没有任何意义。
func (h *PhoneHub) backupOriginalAPN(cfg *Config) {
	if cfg == nil {
		return
	}
	cur := currentAPNID()
	if cur <= 0 {
		return
	}
	if old := cfg.APNOriginalCopy(); old != nil && old.ID == cur && old.APN != "" {
		return
	}
	if b := snapshotAPN(cur); b != nil {
		cfg.SetAPNOriginal(b)
	}
}

// RestoreAPN 把备份的原 APN 写回去。
func (h *PhoneHub) RestoreAPN(cfg *Config) (string, []APNAttempt, error) {
	if h.mock {
		return "已还原原始 APN（mock）", nil, nil
	}
	if cfg == nil {
		return "", nil, fmt.Errorf("配置不可用")
	}
	msg, attempts, err := restoreAPN(cfg.APNOriginalCopy())
	h.invalidateAPN()
	return msg, attempts, err
}

// DiagnoseAPN 供 /api/phone/apn/diag 使用。
func (h *PhoneHub) DiagnoseAPN() APNDiag {
	if h.mock {
		return APNDiag{
			Root:         true,
			Uid:          "uid=0(root) gid=0(root)（mock）",
			Numeric:      "46000",
			SubID:        1,
			PreferRaw:    "Row: 0 _id=1, apn_id=1, name=CMNET",
			SettingsVal:  "1",
			CarrierCount: 3,
			DataState:    "mDataConnectionState=2(CONNECTED)",
			Hints:        []string{"mock 模式：所有命令都是假数据，切到真机才有意义"},
		}
	}
	return DiagnoseAPN()
}

// SetChargeGuard 保存并立即应用一次。
// SetTempGuard 保存温控参数并立刻按当前温度评估一次。
// SetSmartCharge 保存智慧充电参数并立刻按当前电量/温度评估一次。
func (h *PhoneHub) SetSmartCharge(cfg *Config, sc SmartCharge) error {
	clean, err := normalizeSmartCharge(sc)
	if err != nil {
		return err
	}
	cfg.SetSmartCharge(clean)
	h.applyChargeGuard(cfg, h.readBattery())
	return nil
}

func (h *PhoneHub) SetTempGuard(cfg *Config, enabled bool, stopAt, resumeAt, minIntervalMin int) error {
	if stopAt < 30 || stopAt > 70 {
		return fmt.Errorf("停充温度应在 30~70℃ 之间")
	}
	if resumeAt < 20 || resumeAt >= stopAt {
		return fmt.Errorf("恢复温度应在 20~%d℃ 之间", stopAt-1)
	}
	if minIntervalMin < 0 || minIntervalMin > 180 {
		return fmt.Errorf("最短间隔应在 0~180 分钟之间")
	}
	if minIntervalMin == 0 {
		minIntervalMin = 5 // 0 视为"用默认"，别让老客户端把冷却关掉
	}
	cfg.SetTempGuard(TempGuard{
		Enabled:        enabled,
		StopAt:         stopAt,
		ResumeAt:       resumeAt,
		MinIntervalMin: minIntervalMin,
	})
	h.applyChargeGuard(cfg, h.readBattery())
	return nil
}

func (h *PhoneHub) SetChargeGuard(cfg *Config, enabled bool, stopAt, resumeAt, minIntervalMin int) error {
	if stopAt < 20 || stopAt > 100 {
		return fmt.Errorf("停止充电的电量上限应在 20~100 之间")
	}
	if resumeAt < 10 || resumeAt >= stopAt {
		return fmt.Errorf("恢复充电的电量下限应在 10~%d 之间", stopAt-1)
	}
	if minIntervalMin < 0 || minIntervalMin > 180 {
		return fmt.Errorf("最短间隔应在 0~180 分钟之间")
	}
	if minIntervalMin == 0 {
		minIntervalMin = 10 // 0 视为"用默认"，避免老客户端把冷却关掉
	}
	cfg.SetChargeGuard(ChargeGuard{
		Enabled:        enabled,
		StopAt:         stopAt,
		ResumeAt:       resumeAt,
		MinIntervalMin: minIntervalMin,
	})
	h.applyChargeGuard(cfg, h.readBattery())
	return nil
}

// TestNotify 发一条测试通知，用来验证手机上通知权限是否正常。
func (h *PhoneHub) TestNotify(channels []NotifyChannel) (string, error) {
	if h.mock {
		return "mock 模式：跳过真实通知", nil
	}
	res := sendNotifications(channels, "热点管理面板", "这是一条测试通知：电量告警、插拔电源、充电保护都走这些通道")
	if len(res) == 0 {
		return "", fmt.Errorf("没有启用的推送通道")
	}
	for _, r := range res {
		if !r.OK {
			return "", fmt.Errorf("%s", notifySummary(res))
		}
	}
	return notifySummary(res), nil
}

// chargeNodePath 返回探测到的停充节点路径，没有则为空串。
func (h *PhoneHub) chargeNodePath() string {
	_ = h.chargeNode()
	if !h.nodeOK {
		return ""
	}
	return h.node.Node
}

// plmnOK 判断 MCC+MNC 是否像一个真的运营商编码（5~6 位数字）。
func plmnOK(v string) bool {
	v = strings.TrimSpace(v)
	if len(v) < 5 || len(v) > 6 {
		return false
	}
	for _, c := range v {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// plmnFromRow 从 content query 打出来的一行 APN 里反推运营商编码。
// 先认 numeric，没有就用 mcc+mnc 拼（模板行常常只有 mcc/mnc）。
func plmnFromRow(row string) string {
	if m := reAPNNumeric.FindStringSubmatch(row); m != nil {
		return normPLMN(m[1])
	}
	mcc := reAPNMcc.FindStringSubmatch(row)
	mnc := reAPNMnc.FindStringSubmatch(row)
	if mcc != nil && mnc != nil {
		return normPLMN(mcc[1] + mnc[1])
	}
	return ""
}

var (
	reAPNNumeric = regexp.MustCompile(`numeric=([0-9]{4,6})`)
	reAPNMcc     = regexp.MustCompile(`mcc=([0-9]{3})`)
	reAPNMnc     = regexp.MustCompile(`mnc=([0-9]{1,3})`)
)
