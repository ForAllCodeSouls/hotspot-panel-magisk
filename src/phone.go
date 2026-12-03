package main

import (
	"fmt"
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
	if !pluggedAny {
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
	Raw         string `json:"raw,omitempty"`
	Err         string `json:"error,omitempty"`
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
		s.Rsrp = atoiSafe(m[1])
	}
	if m := reSigRsrq.FindStringSubmatch(seg); m != nil {
		s.Rsrq = atoiSafe(m[1])
	}
	if m := reSigRssi.FindStringSubmatch(seg); m != nil {
		s.Rssi = atoiSafe(m[1])
	}
	if m := reSigSinr.FindStringSubmatch(seg); m != nil {
		s.Sinr = atoiSafe(m[1])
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
	s.Operator = strings.TrimSpace(runText("getprop gsm.operator.alpha", 4*time.Second))
	if s.Operator == "" {
		s.Operator = strings.TrimSpace(runText("getprop gsm.sim.operator.alpha", 4*time.Second))
	}
	s.NetworkType = strings.TrimSpace(runText("getprop gsm.network.type", 4*time.Second))
	s.DataState = strings.TrimSpace(runText("getprop gsm.data.state", 4*time.Second))
	s.SimState = strings.TrimSpace(runText("getprop gsm.sim.state", 4*time.Second))
	if s.Operator == "" && s.SimState == "" && s.NetworkType == "" && !s.OK {
		s.Err = "当前环境读不到移动网络信息（可能是模拟器或 WiFi 平板）"
	}
	s.Raw = ""
	return s
}

// ---------------------------------------------------------------- APN

// APN 是一条运营商接入点配置。
type APN struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	APN     string `json:"apn"`
	Type    string `json:"type"`
	Mcc     string `json:"mcc"`
	Mnc     string `json:"mnc"`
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
			ID:   atoiSafe(fields["_id"]),
			Name: fields["name"],
			APN:  fields["apn"],
			Type: fields["type"],
			Mcc:  fields["mcc"],
			Mnc:  fields["mnc"],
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

// listAPNs 只列当前 SIM 的 mcc/mnc（安卓 10 之后跨运营商查询会被拒）。
func listAPNs() ([]APN, string) {
	mcc := strings.TrimSpace(runText("getprop gsm.operator.numeric", 4*time.Second))
	plmn := ""
	if len(mcc) >= 5 {
		plmn = mcc
	}

	query := "content query --uri content://telephony/carriers"
	if len(plmn) == 5 {
		query += fmt.Sprintf(" --where \"mcc='%s' AND mnc='%s'\"", plmn[:3], plmn[3:])
	}
	query += " --projection _id:name:apn:type:mcc:mnc"
	res := runCmd(query, 8*time.Second)
	if res.Denied() {
		return nil, "没有读取 APN 列表的权限（需要 root 或 MODIFY_APN 权限）"
	}
	list := parseAPNs(res.Out)
	if len(list) == 0 {
		if res.Text() == "" {
			return nil, "查询 APN 没有返回内容"
		}
		return nil, "查询 APN 没有返回可解析的行"
	}

	currentID := currentAPNID()
	for i := range list {
		if currentID > 0 && list[i].ID == currentID {
			list[i].Current = true
		}
	}
	return list, ""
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

// currentSubID 取当前数据卡的 subscription id（多卡机器切换 APN 必须带它）。
func currentSubID() int {
	if res := runCmd("content query --uri content://telephony/siminfo --projection _id:sim_id:display_name", 6*time.Second); res.OK() {
		for _, line := range strings.Split(res.Out, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "Row:") {
				continue
			}
			if m := reRowField.FindStringSubmatch(line); m != nil {
				if id := atoiSafe(m[2]); id > 0 {
					return id
				}
			}
		}
	}
	if v := strings.TrimSpace(runText("settings get global multi_sim_data_call", 4*time.Second)); v != "" && v != "null" {
		return atoiSafe(v)
	}
	return 0
}

// restartData 重启数据连接，多数 ROM 只有这一步之后才会重读 APN。
func restartData() {
	_ = runCmd("svc data disable", 6*time.Second)
	_ = runCmd("svc data enable", 6*time.Second)
}

// switchAPN 切首选 APN：按四条路径依次试，每步都用 currentAPNID 回读校验。
// 写完不校验等于没写——很多 ROM 的 content update 返回 0 行却什么也没改。
func switchAPN(id int) (string, []APNAttempt, error) {
	if id <= 0 {
		return "", nil, fmt.Errorf("APN id 不合法")
	}

	attempts := []APNAttempt{}
	strategies := []struct{ name, cmd string }{
		{"update preferapn",
			fmt.Sprintf("content update --uri content://telephony/carriers/preferapn --bind apn_id:i:%d", id)},
		{"insert preferapn",
			fmt.Sprintf("content insert --uri content://telephony/carriers/preferapn --bind apn_id:i:%d", id)},
	}
	if subID := currentSubID(); subID > 0 {
		strategies = append(strategies, struct{ name, cmd string }{
			fmt.Sprintf("update preferapn(subId=%d)", subID),
			fmt.Sprintf("content update --uri content://telephony/carriers/preferapn/subId/%d --bind apn_id:i:%d", subID, id),
		})
	}
	strategies = append(strategies, struct{ name, cmd string }{
		"settings put preferred_apn",
		fmt.Sprintf("settings put global preferred_apn %d", id),
	})

	for _, st := range strategies {
		res := runCmd(st.cmd, 10*time.Second)
		attempts = append(attempts, APNAttempt{
			Strategy: st.name,
			Command:  st.cmd,
			Code:     res.Code,
			OK:       res.OK(),
			Output:   firstLine(res.Text()),
		})
		if !res.OK() {
			continue
		}
		// 命令成功不代表生效，回读一次再决定是否收工
		if cur := currentAPNID(); cur == id {
			restartData()
			time.Sleep(1200 * time.Millisecond)
			if cur2 := currentAPNID(); cur2 == id {
				return fmt.Sprintf("已切换 APN（id=%d，路径「%s」）并重启数据连接", id, st.name), attempts, nil
			}
		}
	}

	restartData()
	time.Sleep(1500 * time.Millisecond)
	cur := currentAPNID()

	hint := ""
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].Output != "" {
			hint = attempts[i].Strategy + "：" + attempts[i].Output
			break
		}
	}
	if hint == "" {
		hint = "四条路径都没能写入首选 APN"
	}
	return "", attempts, fmt.Errorf("切换 APN 失败（目标 id=%d，系统当前 id=%d，%s）。点「诊断」看完整命令输出", id, cur, hint)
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

	d.SubID = currentSubID()

	if res := runCmd("content query --uri content://telephony/carriers/preferapn", 6*time.Second); res.OK() {
		d.PreferRaw = firstN(res.Out, 6)
	} else {
		d.PreferRaw = "查询失败：" + firstLine(res.Text())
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
		d.Hints = append(d.Hints, "preferapn 表是空的：先试 content insert 一条 apn_id，再重启数据")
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
	mock     bool
	mu       sync.Mutex
	at       time.Time
	data     map[string]any
	node     chargeNode
	nodeOK   bool
	nodeOnce sync.Once
	stopped  bool
	alerts   *alerter
	mockAPN  int
}

func NewPhoneHub(mock bool) *PhoneHub {
	h := &PhoneHub{mock: mock, alerts: newAlerter(), mockAPN: 1}
	return h
}

// Snapshot 带 3 秒缓存，避免每次 /api/state 都拉 dumpsys。
func (h *PhoneHub) Snapshot(cfg *Config) map[string]any {
	h.mu.Lock()
	at, cached := h.at, h.data
	h.mu.Unlock()
	if cached != nil && time.Since(at) < 3*time.Second {
		return cached
	}
	return h.Refresh(cfg)
}

// Refresh 强制重新采集一次。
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
	out := map[string]any{
		"enabled":   guard.Enabled,
		"stop_at":   guard.StopAt,
		"resume_at": guard.ResumeAt,
		"node":      node,
		"stopped":   h.isStopped(),
		"supported": node != "",
	}
	if node == "" {
		out["hint"] = "本机没有可写的停充节点，充电保护不可用"
	}
	return out
}

// Tick 由后台循环调用：执行充电保护，同时判断电量告警。
func (h *PhoneHub) Tick(cfg *Config) {
	b := h.readBattery()
	if !b.OK {
		return
	}
	h.applyChargeGuard(cfg, b)
	h.fireAlerts(cfg.PhoneAlertsCopy(), b)
}

func (h *PhoneHub) applyChargeGuard(cfg *Config, b PhoneBattery) {
	guard := cfg.ChargeGuardCopy()
	if !guard.Enabled {
		if h.isStopped() {
			h.mu.Lock()
			stopped := h.stopped
			h.mu.Unlock()
			if stopped && h.nodeOK && !h.mock {
				_ = writeChargeNode(h.node, false)
			}
			h.mu.Lock()
			h.stopped = false
			h.mu.Unlock()
		}
		return
	}
	if !h.nodeOK {
		return
	}

	stopped := h.isStopped()
	if b.Level >= guard.StopAt && !stopped {
		if !h.mock {
			if err := writeChargeNode(h.node, true); err != nil {
				h.alerts.record(time.Now(), "充电保护", "停止充电失败："+err.Error())
				return
			}
		}
		h.mu.Lock()
		h.stopped = true
		h.mu.Unlock()
		h.alerts.record(time.Now(), "充电保护", fmt.Sprintf("电量 %d%%，已停止充电（上限 %d%%）", b.Level, guard.StopAt))
		return
	}
	if b.Level <= guard.ResumeAt && stopped {
		if !h.mock {
			if err := writeChargeNode(h.node, false); err != nil {
				h.alerts.record(time.Now(), "充电保护", "恢复充电失败："+err.Error())
				return
			}
		}
		h.mu.Lock()
		h.stopped = false
		h.mu.Unlock()
		h.alerts.record(time.Now(), "充电保护", fmt.Sprintf("电量 %d%%，恢复充电（下限 %d%%）", b.Level, guard.ResumeAt))
	}
}

func (h *PhoneHub) fireAlerts(cfg PhoneAlerts, b PhoneBattery) {
	should, title, body, lv := h.alerts.next(b, cfg, time.Now())
	h.alerts.setLevel(lv)
	if !should {
		return
	}
	if h.mock {
		return
	}
	if err := notifyAndroid(title, body); err != nil {
		h.alerts.record(time.Now(), "通知失败", err.Error())
	}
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
	return listAPNs()
}

// SwitchAPN 切换首选 APN，返回逐条尝试记录方便排障。
func (h *PhoneHub) SwitchAPN(id int) (string, []APNAttempt, error) {
	if h.mock {
		if id <= 0 {
			return "", nil, fmt.Errorf("APN id 不合法")
		}
		h.mu.Lock()
		h.mockAPN = id
		h.mu.Unlock()
		return fmt.Sprintf("已切换 APN（id=%d，mock 模式不重启数据）", id), nil, nil
	}
	return switchAPN(id)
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
func (h *PhoneHub) SetChargeGuard(cfg *Config, enabled bool, stopAt, resumeAt int) error {
	if stopAt < 20 || stopAt > 100 {
		return fmt.Errorf("停止充电的电量上限应在 20~100 之间")
	}
	if resumeAt < 10 || resumeAt >= stopAt {
		return fmt.Errorf("恢复充电的电量下限应在 10~%d 之间", stopAt-1)
	}
	cfg.SetChargeGuard(ChargeGuard{Enabled: enabled, StopAt: stopAt, ResumeAt: resumeAt})
	h.applyChargeGuard(cfg, h.readBattery())
	return nil
}

// TestNotify 发一条测试通知，用来验证手机上通知权限是否正常。
func (h *PhoneHub) TestNotify(cfg PhoneAlerts) (string, error) {
	if h.mock {
		return "mock 模式：跳过真实通知", nil
	}
	if err := notifyAndroid("热点管理面板", "这是一条测试通知：电量告警与充电保护都走这个通道"); err != nil {
		return "", err
	}
	return "测试通知已发送", nil
}

// chargeNodePath 返回探测到的停充节点路径，没有则为空串。
func (h *PhoneHub) chargeNodePath() string {
	_ = h.chargeNode()
	if !h.nodeOK {
		return ""
	}
	return h.node.Node
}
