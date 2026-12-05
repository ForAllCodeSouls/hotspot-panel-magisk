package main

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 自动场景：让热点跟着「什么时候、在哪、连了哪个网」自己开关。
//
// 这块的设计原则是"可解释"——面板上必须能回答两个问题：
// 现在为什么是开/关的？是哪条规则在起作用？
// 所以每一轮都算出一个带优先级的投票集合，选票里写清楚理由，
// 面板原样显示，不猜、不糊。
//
// 优先级从高到低：
//   4 定时规则（明确说了几点开几点关，最硬）
//   3 定位围栏（人到底在不在家）
//   2 WiFi 触发（连上家里/公司 WiFi 就算到家）
//   1 兜底（配了"开"时段但当前都不匹配 → 关，也就是"出门关热点"）
// 同优先级里"关"赢，因为漏关比漏开更费电。

const (
	maxSceneRules = 12

	modeOn  = "on"
	modeOff = "off"

	// 定位围栏的动作语义
	geoHome = "home" // 围栏内开、围栏外关（家）
	geoAway = "away" // 围栏内关、围栏外开（反向，比如公司）

	// CPU 档位
	profilePerf     = "perf"
	profileBalanced = "balanced"
	profileSaver    = "saver"
	profileUltra    = "ultra"
)

// SceneRule 是一条定时规则：在 days 的 from→to 之间把热点设成 mode。
// from > to 表示跨零点（22:00→08:00），此时 days 指的是**开始那天**。
type SceneRule struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	// Enabled 用指针：调用方没传就是"启用"。
	// 用 bool 的话，少传一个字段就会得到一条静默失效的规则——面板上看得到、
	// 实际永远不触发，这种坑排查起来最费时间。
	Enabled *bool  `json:"enabled"`
	Days    []int  `json:"days"` // 0=周日 … 6=周六；空 = 每天
	From    string `json:"from"`
	To      string `json:"to"`
	Mode    string `json:"mode"` // on / off
	Speak   bool   `json:"speak"`
}

// GeoFence 是定位围栏：离家 50 米就关热点，回到范围内再开。
type GeoFence struct {
	Enabled     bool    `json:"enabled"`
	Lat         float64 `json:"lat"`
	Lon         float64 `json:"lon"`
	RadiusM     int     `json:"radius_m"`
	HysteresisM int     `json:"hysteresis_m"`
	Mode        string  `json:"mode"` // home / away
	MaxAgeMin   int     `json:"max_age_min"`
	AutoEnable  bool    `json:"auto_enable"` // 定位开关关着时自动打开
	Speak       bool    `json:"speak"`
	Label       string  `json:"label"`
}

// WiFiTrigger 是"连上某个 WiFi 就开热点"，比定位稳得多，室内首选。
type WiFiTrigger struct {
	Enabled  bool     `json:"enabled"`
	SSIDs    []string `json:"ssids"`
	Mode     string   `json:"mode"` // 目前只有 on：连上就开
	DelaySec int      `json:"delay_sec"`
	Speak    bool     `json:"speak"`
}

// BootRule 是开机自启热点。
type BootRule struct {
	Enabled  bool `json:"enabled"`
	DelaySec int  `json:"delay_sec"`
	Speak    bool `json:"speak"`
}

// SceneConfig 是全部自动场景参数，跟配置一起落盘。
type SceneConfig struct {
	Schedules     []SceneRule `json:"schedules"`
	Geo           GeoFence    `json:"geo"`
	WiFi          WiFiTrigger `json:"wifi"`
	Boot          BootRule    `json:"boot"`
	EnforceOnWin  bool        `json:"enforce_on_window"`
	ManualHoldMin int         `json:"manual_hold_min"`
	SpeakOn       bool        `json:"speak_on"`
	SpeakOff      bool        `json:"speak_off"`
}

// PowerConfig 是省电/性能策略。
type PowerConfig struct {
	Enabled          bool   `json:"enabled"`
	Profile          string `json:"profile"` // perf / balanced / saver / ultra
	AutoSaverBelow   int    `json:"auto_saver_below"`
	AutoRestoreAbove int    `json:"auto_restore_above"`
	TempLimitC       int    `json:"temp_limit_c"`
	KeepForClients   bool   `json:"keep_for_clients"` // 有客户端在线时不用 ultra
}

// ---------------------------------------------------------------- 纯函数（可单测）

// ruleDaysMatch 判断某天是否命中规则的 days（空列表视为每天）。
// 跨零点的规则用"开始那天"判断，这样周五 22:00→02:00 不会算到周六头上。
func ruleDaysMatch(days []int, d time.Weekday) bool {
	if len(days) == 0 {
		return true
	}
	for _, v := range days {
		if v == int(d) {
			return true
		}
	}
	return false
}

// ruleWindowMinutes 把规则解成当天的 [start,end) 分钟区间。
func ruleWindow(r SceneRule) (int, int, error) {
	f, err := parseHM(r.From)
	if err != nil {
		return 0, 0, fmt.Errorf("开始时间不对：%v", err)
	}
	t, err := parseHM(r.To)
	if err != nil {
		return 0, 0, fmt.Errorf("结束时间不对：%v", err)
	}
	return f, t, nil
}

// isEnabled 把 nil 当启用。
func (r SceneRule) isEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// ruleActive 判断规则在这一刻是否生效。
func ruleActive(r SceneRule, now time.Time) bool {
	if !r.isEnabled() {
		return false
	}
	f, t, err := ruleWindow(r)
	if err != nil || f == t {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if f < t {
		return ruleDaysMatch(r.Days, now.Weekday()) && cur >= f && cur < t
	}
	// 跨零点：今天 >= f 用今天判断；今天 < t 则算昨天开始的那一段
	if cur >= f {
		return ruleDaysMatch(r.Days, now.Weekday())
	}
	if cur < t {
		return ruleDaysMatch(r.Days, now.Weekday()-1)
	}
	return false
}

// haversine 返回两点间的米数。
func haversine(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371000.0
	rad := math.Pi / 180
	dLat := (lat2 - lat1) * rad
	dLon := (lon2 - lon1) * rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * r * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

// sceneVote 是一张"要不要开热点"的选票。
type sceneVote struct {
	On   bool   `json:"on"`
	Prio int    `json:"prio"`
	Why  string `json:"why"`
}

// SceneDecision 是一轮判断的结果。Desired 为 nil 表示"没意见，别动"。
type SceneDecision struct {
	Desired *bool
	Why     string
	Votes   []sceneVote
	Held    bool // 手动操作冷却中，暂不干预
}

// decideScene 把定时、定位、WiFi 合成一个结论。纯函数，方便单测。
//
// geoDist < 0 表示没有可用定位；geoFresh=false 表示定位太旧不能用。
func decideScene(now time.Time, sc SceneConfig, active bool, geoDist float64, geoFresh bool, curSSIDs []string) SceneDecision {
	d := SceneDecision{}
	if sc.ManualHoldMin > 0 && heldByManual(sc, now) {
		d.Held = true
		d.Why = "刚在面板上手动开关过，先让它自己待着"
		return d
	}

	var votes []sceneVote
	hasOnRule := false

	for _, r := range sc.Schedules {
		if !r.isEnabled() || r.Mode == "" {
			continue
		}
		if r.Mode == modeOn {
			hasOnRule = true
		}
		if !ruleActive(r, now) {
			continue
		}
		name := r.Name
		if name == "" {
			name = r.From + "–" + r.To
		}
		if r.Mode == modeOff {
			votes = append(votes, sceneVote{On: false, Prio: 4, Why: fmt.Sprintf("定时规则「%s」要求关闭", name)})
		} else {
			votes = append(votes, sceneVote{On: true, Prio: 4, Why: fmt.Sprintf("定时规则「%s」要求开启", name)})
		}
	}

	if sc.Geo.Enabled && geoFresh && geoDist >= 0 {
		inside := geoDist <= float64(sc.Geo.RadiusM)
		// 回差：进来要 <= radius，出去要 > radius+hysteresis，避免在边界上抖
		if !inside && geoDist <= float64(sc.Geo.RadiusM+sc.Geo.HysteresisM) && active {
			inside = true
		}
		label := sc.Geo.Label
		if label == "" {
			label = "围栏"
		}
		on := inside
		if sc.Geo.Mode == geoAway {
			on = !inside
		}
		why := fmt.Sprintf("%s %.0f 米，%s", label, geoDist, map[bool]string{true: "在范围内", false: "在范围外"}[inside])
		if on {
			why += " → 开热点"
		} else {
			why += " → 关热点"
		}
		votes = append(votes, sceneVote{On: on, Prio: 3, Why: why})
	}

	if sc.WiFi.Enabled && len(sc.WiFi.SSIDs) > 0 {
		for _, s := range curSSIDs {
			if s == "" {
				continue
			}
			for _, want := range sc.WiFi.SSIDs {
				if strings.EqualFold(strings.TrimSpace(want), s) {
					on := sc.WiFi.Mode != modeOff
					votes = append(votes, sceneVote{On: on, Prio: 2, Why: fmt.Sprintf("已连上 WiFi「%s」", s)})
					break
				}
			}
		}
	}

	// 兜底：配了"开"时段但当前都不在时段内 → 关（出门关热点）
	if sc.EnforceOnWin && hasOnRule && len(votes) == 0 {
		votes = append(votes, sceneVote{On: false, Prio: 1, Why: "不在任何「开启」时段内（出门模式）"})
	}

	d.Votes = votes
	if len(votes) == 0 {
		return d
	}

	best := votes[0]
	for _, v := range votes[1:] {
		if v.Prio > best.Prio {
			best = v
			continue
		}
		// 同优先级：关赢
		if v.Prio == best.Prio && !v.On && best.On {
			best = v
		}
	}
	on := best.On
	d.Desired = &on
	d.Why = best.Why
	return d
}

// heldByManual 判断是否还在"手动操作冷却期"里。冷却期只活在内存里，
// 因为它表达的是"这个进程最近被人手动按过"，重启后没必要继续压着。
var sceneManualUntil time.Time
var sceneManualMu sync.Mutex

func markSceneManual(now time.Time, minutes int) {
	if minutes <= 0 {
		minutes = 15
	}
	sceneManualMu.Lock()
	sceneManualUntil = now.Add(time.Duration(minutes) * time.Minute)
	sceneManualMu.Unlock()
}

func heldByManual(_ SceneConfig, now time.Time) bool {
	sceneManualMu.Lock()
	defer sceneManualMu.Unlock()
	return now.Before(sceneManualUntil)
}

// ---------------------------------------------------------------- 定位 / WiFi 读取

// locFix 是一次定位读数。
type locFix struct {
	OK       bool    `json:"ok"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	AccM     float64 `json:"acc_m"`
	Provider string  `json:"provider"`
	AgeS     int     `json:"age_s"`
	Err      string  `json:"error,omitempty"`
}

var (
	reElapsed  = regexp.MustCompile(`\+(\d+)d(\d+)h(\d+)m([\d.]+)s`)
	reLastLoc  = regexp.MustCompile(`last location=Location\[(\w+) (-?\d+\.\d+),(-?\d+\.\d+) hAcc=([\d.]+)`)
	reLastLocE = regexp.MustCompile(`^last location=Location\[\w+ [^]]*et=\+([0-9dhms.]+)`)
	reLocET    = regexp.MustCompile(`et=\+([0-9dhms.]+)`)
)

// parseElapsed 把 "+2d4h57m50s588ms" 解成秒。
func parseElapsed(v string) (float64, bool) {
	m := reElapsed.FindStringSubmatch(v)
	if m == nil {
		return 0, false
	}
	d, _ := strconv.Atoi(m[1])
	h, _ := strconv.Atoi(m[2])
	mi, _ := strconv.Atoi(m[3])
	s, _ := strconv.ParseFloat(m[4], 64)
	return float64(d*86400+h*3600+mi*60) + s, true
}

// parseLocationDump 从 dumpsys location 里挑出最合适的那条定位。
//
// Android 11 的 dumpsys 不给"当前坐标"接口，只给各 provider 的 last location，
// 所以这里同时读当前 elapsed 和每条自带的 et（elapsed 时间戳），
// 算出"这条定位是多少秒之前的"。过期了就当没有，宁可不动也不瞎动。
func parseLocationDump(text string) locFix {
	var f locFix
	cur, okCur := 0.0, false
	if line := firstLineWith(text, "Current Elapsed Time"); line != "" {
		if v, ok := parseElapsed(line); ok {
			cur, okCur = v, true
		}
	}
	bestScore := -1.0
	for _, line := range strings.Split(text, "\n") {
		m := reLastLoc.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		lat, err1 := strconv.ParseFloat(m[2], 64)
		lon, err2 := strconv.ParseFloat(m[3], 64)
		acc, _ := strconv.ParseFloat(m[4], 64)
		if err1 != nil || err2 != nil || (lat == 0 && lon == 0) {
			continue
		}
		et := -1.0
		if em := reLocET.FindStringSubmatch(line); em != nil {
			if v, ok := parseElapsed("+" + em[1]); ok {
				et = v
			}
		}
		age := -1.0
		if et >= 0 && okCur {
			age = cur - et
		}
		// 选点规则：先看新旧，再看精度。
		//
		// 一开始我按"gps 优先"打分，结果一块 1 天前的 GPS 缓存压过了 30 分钟前
		// 的 network 定位——围栏拿这种坐标会把人判到几公里外。对"人在不在家"
		// 这件事，8 米精度但昨天的时间戳毫无价值，新鲜度必须占主导。
		score := 0.0
		if age >= 0 {
			// 按分钟计龄，最多差 500 分（约 8 小时封顶），保证"新"的一定压过"准"
			score = 500 - math.Min(age/60, 500)
		} else {
			score = 40 // 不知道多旧，排在有时间戳的后面
		}
		if acc > 0 {
			score += 20 - math.Min(acc, 20)
		}
		if m[1] == "gps" {
			score += 5
		}
		if score > bestScore {
			bestScore = score
			f = locFix{
				OK:       true,
				Lat:      lat,
				Lon:      lon,
				AccM:     acc,
				Provider: m[1],
				AgeS:     int(age),
			}
		}
	}
	if !f.OK {
		f.Err = "读不到任何定位（可能是定位总开关关着）"
	}
	return f
}

func firstLineWith(text, needle string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	return ""
}

var reWifiConnected = regexp.MustCompile(`Wifi is connected to "(.+)"`)

// parseWifiStatus 解析 cmd wifi status，返回是否开启、连着的 SSID。
func parseWifiStatus(text string) (enabled bool, ssid string) {
	enabled = strings.Contains(text, "Wifi is enabled")
	if m := reWifiConnected.FindStringSubmatch(text); m != nil {
		ssid = m[1]
	}
	return enabled, ssid
}

// ---------------------------------------------------------------- 场景中枢

// SceneAction 是"场景动过手"的一条记录，面板直接列出来。
type SceneAction struct {
	At     string `json:"at"`
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
	OK     bool   `json:"ok"`
}

type SceneHub struct {
	cfg  *Config
	svc  *Service
	mock bool
	now  func() time.Time
	exec func(string, time.Duration) cmdResult

	mu         sync.Mutex
	startedAt  time.Time
	booted     bool
	lastKey    string
	log        []SceneAction
	geo        locFix
	geoAt      time.Time
	override   *locFix
	overrideAt time.Time
	wifiSSID   string
	wifiOk     bool
	wifiAt     time.Time
	lastApply  map[string]time.Time
}

func NewSceneHub(cfg *Config, svc *Service, mock bool) *SceneHub {
	return &SceneHub{
		cfg:       cfg,
		svc:       svc,
		mock:      mock,
		now:       time.Now,
		exec:      runCmd,
		startedAt: time.Now(),
		lastApply: map[string]time.Time{},
	}
}

func (h *SceneHub) pushLog(rule, detail string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log = append(h.log, SceneAction{
		At:     h.now().Format("2006-01-02 15:04:05"),
		Rule:   rule,
		Detail: detail,
		OK:     ok,
	})
	if len(h.log) > 24 {
		h.log = h.log[len(h.log)-24:]
	}
}

// HotspotActive 问服务当前热点开着没。mock 下读内存标志。
func (h *SceneHub) HotspotActive() bool {
	if h.svc == nil {
		return false
	}
	return h.svc.HotspotActive()
}

// setHotspot 真的去开/关，并把结果写进动作记录。
func (h *SceneHub) setHotspot(on bool, rule, why string) bool {
	if on {
		hc := h.svc.CurrentHotspotConfig()
		if strings.TrimSpace(hc.SSID) == "" {
			h.pushLog(rule, why+"；开启失败：面板里还没有热点名称，系统也读不到，请先在「热点配置」里填一个", false)
			return false
		}
		_, err := h.svc.StartHotspot(hc)
		if err != nil {
			h.pushLog(rule, why+"；开启失败："+firstLine(err.Error()), false)
			return false
		}
		if h.cfg != nil {
			h.cfg.AdoptHotspot(hc)
		}
		h.pushLog(rule, why, true)
		return true
	}
	_, err := h.svc.StopHotspot()
	if err != nil {
		h.pushLog(rule, why+"；关闭失败："+firstLine(err.Error()), false)
		return false
	}
	h.pushLog(rule, why, true)
	return true
}

// announce 播一句场景播报。没装 App 时只能响提示音，不影响开关本身。
func (h *SceneHub) announce(text string) {
	if h.svc == nil || h.svc.chime == nil || text == "" {
		return
	}
	speak := true
	_, _, _, _ = h.svc.chime.Speak(SpeechRequest{Text: text, Speak: &speak})
}

// Speak 无条件念一句（不看不看 SpeakOn/SpeakOff），给"定时关闭前提醒"这类
// 明确要求出声的地方用。异步，别拖慢调用方。
func (h *SceneHub) Speak(text string) {
	if text == "" {
		return
	}
	go h.announce(text)
}

// AnnounceManual 手动开关热点时也念一句。场景自己调 setHotspot 时不会走这里，
// 所以不会和场景播报重复。异步跑，别让广播/播报拖慢 HTTP 响应。
func (h *SceneHub) AnnounceManual(on bool) {
	sc := h.cfg.SceneCopy()
	if on && !sc.SpeakOn {
		return
	}
	if !on && !sc.SpeakOff {
		return
	}
	text := "热点已关闭"
	if on {
		text = "热点已开启"
	}
	go h.announce(text)
}

func (h *SceneHub) hotspotLabel() string {
	ssid := h.cfg.Hotspot.SSID
	if ssid == "" {
		ssid = "热点"
	}
	return ssid
}

// ReadLocation 读一次定位：先看面板/App 上报的坐标，再看系统缓存。
func (h *SceneHub) ReadLocation() locFix {
	sc := h.cfg.SceneCopy()
	now := h.now()

	h.mu.Lock()
	override, overrideAt := h.override, h.overrideAt
	cached, cachedAt := h.geo, h.geoAt
	h.mu.Unlock()

	if override != nil && override.OK && now.Sub(overrideAt) < time.Duration(sc.Geo.MaxAgeMin)*time.Minute {
		f := *override
		f.AgeS = int(now.Sub(overrideAt).Seconds())
		return f
	}
	if cached.OK && now.Sub(cachedAt) < 20*time.Second {
		return cached
	}

	if h.mock {
		f := locFix{OK: true, Lat: 22.9786, Lon: 113.9818, AccM: 8, Provider: "mock", AgeS: 3}
		h.mu.Lock()
		h.geo, h.geoAt = f, now
		h.mu.Unlock()
		return f
	}

	out := h.exec(`dumpsys location 2>/dev/null | grep -E "Current Elapsed Time|last location=" | head -60`, 12*time.Second).Text()
	f := parseLocationDump(out)
	if f.OK && sc.Geo.MaxAgeMin > 0 && f.AgeS > sc.Geo.MaxAgeMin*60 {
		f.OK = false
		f.Err = fmt.Sprintf("最近一条定位是 %d 分钟前的，已过期（阈值 %d 分钟）", f.AgeS/60, sc.Geo.MaxAgeMin)
	}
	if f.OK {
		if sc.Geo.AutoEnable {
			enabled := !strings.Contains(h.exec("dumpsys location 2>/dev/null | head -8", 8*time.Second).Text(), "Location Enabled: false")
			if !enabled {
				h.exec("cmd location set-location-enabled true", 8*time.Second)
			}
		}
	}
	h.mu.Lock()
	h.geo, h.geoAt = f, now
	h.mu.Unlock()
	return f
}

// ReadWiFi 读一次 WiFi 状态（shell 权限就够，不需要 root）。
func (h *SceneHub) ReadWiFi() (bool, string) {
	now := h.now()
	h.mu.Lock()
	if !h.wifiAt.IsZero() && now.Sub(h.wifiAt) < 15*time.Second {
		a, b := h.wifiOk, h.wifiSSID
		h.mu.Unlock()
		return a, b
	}
	h.mu.Unlock()

	if h.mock {
		h.mu.Lock()
		h.wifiOk, h.wifiSSID, h.wifiAt = true, "lilikuaihuijia", now
		h.mu.Unlock()
		return true, "lilikuaihuijia"
	}
	out := h.exec("cmd wifi status 2>/dev/null | head -6", 8*time.Second).Text()
	en, ssid := parseWifiStatus(out)
	h.mu.Lock()
	h.wifiOk, h.wifiSSID, h.wifiAt = en, ssid, now
	h.mu.Unlock()
	return en, ssid
}

// SetOverride 接受外部（App / 手机浏览器）上报的实时坐标。
func (h *SceneHub) SetOverride(lat, lon, acc float64) {
	f := locFix{OK: true, Lat: lat, Lon: lon, AccM: acc, Provider: "reported", AgeS: 0}
	h.mu.Lock()
	h.override = &f
	h.overrideAt = h.now()
	h.mu.Unlock()
}

// Tick 是场景引擎的一轮：开机规则 → 合成决策 → 必要时动手 → 播报。
func (h *SceneHub) Tick(now time.Time) {
	sc := h.cfg.SceneCopy()
	active := h.HotspotActive()

	// 1) 开机开启热点：只在进程启动后的第一条 tick 上判，且等够 delay
	h.mu.Lock()
	booted := h.booted
	h.mu.Unlock()
	// 用设备 uptime 而不是本进程启动时长：面板手动启动一次，进程"存活"时间
	// 比开机时间短得多，按进程算会把"开机 25 秒后开热点"永远判成还没到。
	//
	// 但也要看"这个进程是不是开机时就起来的"：模块开机自启时 进程时长 ≈ 开机时长；
	// 用户中午手动重启一次面板，uptime 早已大于 delay，若不区分就会把热点直接打开——
	// 那不是"开机自动开"，是把用户刚关掉的热点又顶回去。
	if !booted && startedNearBoot(now.Sub(h.startedAt)) && sysUptimeSec() >= float64(sc.Boot.DelaySec) {
		h.mu.Lock()
		h.booted = true
		h.mu.Unlock()
		if sc.Boot.Enabled && !active {
			if h.setHotspot(true, "开机", fmt.Sprintf("开机 %d 秒后自动开热点", sc.Boot.DelaySec)) && sc.Boot.Speak {
				h.announce("热点已自动开启，" + h.hotspotLabel())
			}
			return
		}
	}

	// 2) 定位
	geoDist := -1.0
	geoFresh := false
	if sc.Geo.Enabled {
		if sc.Geo.Lat == 0 && sc.Geo.Lon == 0 {
			geoFresh = false
		} else {
			f := h.ReadLocation()
			if f.OK {
				geoFresh = true
				geoDist = haversine(f.Lat, f.Lon, sc.Geo.Lat, sc.Geo.Lon)
			}
		}
	}

	// 3) WiFi
	var ssids []string
	if sc.WiFi.Enabled {
		if _, ssid := h.ReadWiFi(); ssid != "" {
			ssids = append(ssids, ssid)
		}
	}

	// 4) 决策
	d := decideScene(now, sc, active, geoDist, geoFresh, ssids)
	if d.Held {
		h.announceOnce("held", d.Why)
		return
	}
	if d.Desired == nil {
		h.mu.Lock()
		h.lastKey = ""
		h.mu.Unlock()
		return
	}
	if *d.Desired == active {
		h.mu.Lock()
		h.lastKey = ""
		h.mu.Unlock()
		return
	}

	key := fmt.Sprintf("%t|%s", *d.Desired, d.Why)
	h.mu.Lock()
	if h.lastKey == key {
		h.mu.Unlock()
		return
	}
	h.lastKey = key
	h.mu.Unlock()

	ok := h.setHotspot(*d.Desired, "场景", d.Why)
	if !ok {
		return
	}
	if *d.Desired {
		if sc.SpeakOn || (sc.Geo.Enabled && sc.Geo.Speak) || (sc.WiFi.Enabled && sc.WiFi.Speak) {
			h.announce("热点已开启，" + h.hotspotLabel())
		}
	} else {
		if sc.SpeakOff || (sc.Geo.Enabled && sc.Geo.Speak) {
			h.announce("热点已关闭")
		}
	}
}

// announceOnce 同一类播报 10 分钟内只念一遍，别在冷却期里反复吵人。
func (h *SceneHub) announceOnce(kind, text string) {
	h.mu.Lock()
	last := h.lastApply[kind]
	if !last.IsZero() && h.now().Sub(last) < 10*time.Minute {
		h.mu.Unlock()
		return
	}
	h.lastApply[kind] = h.now()
	h.mu.Unlock()
	h.announce(text)
}

// Snapshot 给面板的完整场景状态。
func (h *SceneHub) Snapshot() map[string]any {
	sc := h.cfg.SceneCopy()
	now := h.now()
	active := h.HotspotActive()

	// 定位总是读一次（内部有 20 秒缓存），面板上没开围栏时也能看到当前点，
	// 不然用户没法判断"要不要开围栏"。
	f := h.ReadLocation()
	dist := -1.0
	if f.OK && sc.Geo.Enabled && (sc.Geo.Lat != 0 || sc.Geo.Lon != 0) {
		dist = haversine(f.Lat, f.Lon, sc.Geo.Lat, sc.Geo.Lon)
	}
	wifiOn, ssid := h.ReadWiFi()

	h.mu.Lock()
	logs := make([]SceneAction, len(h.log))
	copy(logs, h.log)
	lastKey := h.lastKey
	h.mu.Unlock()

	d := decideScene(now, sc, active, dist, f.OK, []string{ssid})

	nextRules := make([]map[string]any, 0, len(sc.Schedules))
	for _, r := range sc.Schedules {
		on := ruleActive(r, now)
		nextRules = append(nextRules, map[string]any{
			"id":     r.ID,
			"name":   r.Name,
			"active": on,
			"next":   nextRuleTime(r, now),
		})
	}

	return map[string]any{
		"config":   sc,
		"active":   active,
		"location": f,
		"distance": dist,
		"wifi":     map[string]any{"enabled": wifiOn, "ssid": ssid},
		"decision": map[string]any{
			"desired": desiredValue(d),
			"why":     d.Why,
			"held":    d.Held,
			"votes":   d.Votes,
		},
		"rules":    nextRules,
		"actions":  logs,
		"last_key": lastKey,
		// time.Duration 是 int64 纳秒，直接 int() 出来是纳秒数（曾把 13.7 秒显示成 137 亿秒）
		"boot_in_s": bootInSeconds(sc.Boot.DelaySec),
	}
}

func desiredValue(d SceneDecision) any {
	if d.Desired == nil {
		return nil
	}
	return *d.Desired
}

// nextRuleTime 算出这条规则下一次切换的时刻，面板显示用。
func nextRuleTime(r SceneRule, now time.Time) string {
	if !r.isEnabled() {
		return ""
	}
	f, t, err := ruleWindow(r)
	if err != nil || f == t {
		return ""
	}
	base := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for i := 0; i < 8*24*60/30; i++ {
		cand := base.Add(time.Duration(i) * 30 * time.Minute)
		if !cand.After(now) {
			continue
		}
		prev := cand.Add(-30 * time.Minute)
		if ruleActive(r, cand) != ruleActive(r, prev) {
			return cand.Format("01-02 15:04")
		}
	}
	return ""
}

// SetConfig 校验并保存场景参数。
func (h *SceneHub) SetConfig(sc SceneConfig) error {
	n, err := normalizeScene(sc)
	if err != nil {
		return err
	}
	h.cfg.SetScene(n)
	return nil
}

func normalizeScene(sc SceneConfig) (SceneConfig, error) {
	if len(sc.Schedules) > maxSceneRules {
		return sc, fmt.Errorf("定时规则最多 %d 条", maxSceneRules)
	}
	ids := map[int]bool{}
	clean := make([]SceneRule, 0, len(sc.Schedules))
	for _, r := range sc.Schedules {
		if r.Mode != modeOn && r.Mode != modeOff {
			return sc, fmt.Errorf("规则「%s」的动作只能是 on/off", r.Name)
		}
		if _, _, err := ruleWindow(r); err != nil {
			return sc, err
		}
		if r.From == r.To {
			return sc, fmt.Errorf("规则「%s」的开始和结束时间不能相同", r.Name)
		}
		if r.ID <= 0 || ids[r.ID] {
			r.ID = nextRuleID(ids)
		}
		ids[r.ID] = true
		for _, d := range r.Days {
			if d < 0 || d > 6 {
				return sc, fmt.Errorf("规则「%s」的星期取值应在 0~6", r.Name)
			}
		}
		if r.Name == "" {
			r.Name = r.From + "–" + r.To
		}
		if r.Enabled == nil {
			r.Enabled = boolPtr(true)
		}
		clean = append(clean, r)
	}
	sc.Schedules = clean

	if sc.Geo.RadiusM <= 0 {
		sc.Geo.RadiusM = 50
	}
	if sc.Geo.RadiusM < 5 || sc.Geo.RadiusM > 5000 {
		return sc, fmt.Errorf("围栏半径应在 5~5000 米")
	}
	if sc.Geo.HysteresisM < 0 || sc.Geo.HysteresisM > 1000 {
		return sc, fmt.Errorf("围栏回差应在 0~1000 米")
	}
	if sc.Geo.Mode != geoHome && sc.Geo.Mode != geoAway {
		sc.Geo.Mode = geoHome
	}
	if sc.Geo.MaxAgeMin <= 0 {
		sc.Geo.MaxAgeMin = 10
	}
	if sc.Geo.MaxAgeMin > 720 {
		return sc, fmt.Errorf("定位过期阈值应在 1~720 分钟")
	}
	if sc.Geo.Enabled && sc.Geo.Lat == 0 && sc.Geo.Lon == 0 {
		return sc, fmt.Errorf("要先给围栏一个中心点（可以点「用当前位置」）")
	}
	if sc.WiFi.Mode != modeOff {
		sc.WiFi.Mode = modeOn
	}
	if sc.WiFi.DelaySec < 0 || sc.WiFi.DelaySec > 600 {
		return sc, fmt.Errorf("WiFi 触发延迟应在 0~600 秒")
	}
	if sc.Boot.DelaySec < 0 || sc.Boot.DelaySec > 600 {
		sc.Boot.DelaySec = 30
	}
	if sc.ManualHoldMin < 0 || sc.ManualHoldMin > 720 {
		return sc, fmt.Errorf("手动冷却应在 0~720 分钟")
	}
	return sc, nil
}

func nextRuleID(used map[int]bool) int {
	for i := 1; i <= maxSceneRules+1; i++ {
		if !used[i] {
			return i
		}
	}
	return 1
}

// AddRule 从面板提交的一条规则（op=save / delete）。
func (h *SceneHub) UpsertRule(r SceneRule, remove bool) (SceneConfig, error) {
	sc := h.cfg.SceneCopy()
	if remove {
		// 按 ID 删；没带 ID 时退回"名字 + 时间段"匹配，方便 curl 和 App 用。
		// 一条都没删掉必须报错：以前这里直接返回 nil，接口回"规则已删除"、
		// 配置里那条规则还在，看着像删除失效。
		out := make([]SceneRule, 0, len(sc.Schedules))
		removed := false
		for _, x := range sc.Schedules {
			match := false
			if r.ID != 0 {
				match = x.ID == r.ID
			} else if r.Name != "" {
				match = x.Name == r.Name &&
					(r.From == "" || x.From == r.From) &&
					(r.To == "" || x.To == r.To)
			}
			if match {
				removed = true
				continue
			}
			out = append(out, x)
		}
		if !removed {
			return sc, fmt.Errorf("没找到要删的规则：id=%d name=%q", r.ID, r.Name)
		}
		sc.Schedules = out
	} else {
		found := false
		for i, x := range sc.Schedules {
			if x.ID == r.ID {
				sc.Schedules[i] = r
				found = true
				break
			}
		}
		if !found {
			if len(sc.Schedules) >= maxSceneRules {
				return sc, fmt.Errorf("定时规则最多 %d 条，先删一条", maxSceneRules)
			}
			r.ID = 0
			sc.Schedules = append(sc.Schedules, r)
		}
	}
	n, err := normalizeScene(sc)
	if err != nil {
		return sc, err
	}
	h.cfg.SetScene(n)
	return n, nil
}

// resetManualHold 清掉手动冷却，单测用。
func resetManualHold() {
	sceneManualMu.Lock()
	sceneManualUntil = time.Time{}
	sceneManualMu.Unlock()
}

// startedNearBoot 判断本进程是否在开机后不久启动（默认 3 分钟内）。
// 只有这种情形才认"开机规则"，避免手动重启面板时误开热点。
func startedNearBoot(processAge time.Duration) bool {
	return nearBoot(sysUptimeSec(), processAge.Seconds())
}

// nearBoot 是纯函数版本，方便单测：开机时刻 = uptime - 进程年龄。
func nearBoot(uptimeSec, ageSec float64) bool {
	if uptimeSec <= 0 {
		return true // 读不到 uptime 就别拦着，宁可按开机处理
	}
	return uptimeSec-ageSec < 180
}

// sysUptimeSec 读 /proc/uptime，拿设备开机以来的秒数。
// 读不到就退回进程运行时长——总比拿 0 当"刚开机"好。
func sysUptimeSec() float64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0
	}
	return v
}

// bootInSeconds：距"开机 delay 秒后可执行"还有多少秒，已经过了就是 0。
func bootInSeconds(delay int) int {
	left := float64(delay) - sysUptimeSec()
	if left <= 0 {
		return 0
	}
	return int(left)
}
