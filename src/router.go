package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 这一版把面板往「路由器」的方向推：每一台客人到底用了多少流量、
// 谁能连谁不能连、客人之间能不能互访、外网端口怎么映射进来、
// DNS 交给谁解析——这些才是路由器后台真正被打开的理由。
//
// 全部能力都落在 iptables 上，因为安卓的热点转发是路由式的（不是桥接），
// 客户端流量一定会经过 FORWARD，所以按 IP 计数、按 MAC 拦截都是真的生效的。
const (
	countChain = "HSP_CNT" // 按客户端 IP 双向计数
	isoChain   = "HSP_ISO" // 客户端互相隔离
	aclChain   = "HSP_ACL" // 白/黑名单
	fwdChain   = "HSP_FWD" // 端口转发 + DNS 劫持（nat 表）
	schChain   = "HSP_SCH" // 定时断网：到点封设备
)

const (
	maxSchedules = 8
)

// ---------------------------------------------------------------- 策略

// ForwardRule 是一条端口转发：外网访问 热点IP:Port 时转到内网某台设备。
type ForwardRule struct {
	Proto  string `json:"proto"` // tcp / udp / both
	Port   int    `json:"port"`
	ToIP   string `json:"to_ip"`
	ToPort int    `json:"to_port"`
	Note   string `json:"note,omitempty"`
}

// DNSPolicy 把客户端的 53 端口劫持到自己指定的解析服务器。
// 用途很实在：上游运营商 DNS 抽风、或者想让孩子走家庭 DNS 过滤。
type DNSPolicy struct {
	Enabled bool   `json:"enabled"`
	Server  string `json:"server"`
}

// Schedule 是「定时断网」的一条时段规则：在 days 的 from→to 之间封掉这台设备。
// from > to 表示跨零点（比如 22:00→07:00），此时 days 指的是**开始那天**。
type Schedule struct {
	MAC     string `json:"mac"`
	From    string `json:"from"` // HH:MM
	To      string `json:"to"`
	Days    []int  `json:"days"` // 0=周日 … 6=周六
	Enabled bool   `json:"enabled"`
}

// RouterPolicy 是「路由器策略」的全部可调项，随配置一起落盘。
type RouterPolicy struct {
	Isolation   bool                 `json:"isolation"` // 客户端隔离：禁止客人之间互相访问
	ACLMode     string               `json:"acl_mode"`  // off / black / white
	Allowed     []string             `json:"allowed"`   // 白名单里的 MAC（也是黑名单之外的只读视图）
	Forwards    []ForwardRule        `json:"forwards"`
	DNS         DNSPolicy            `json:"dns"`
	NotifyJoin  bool                 `json:"notify_join"`      // 新设备接入时推通知
	NotifyLeave bool                 `json:"notify_leave"`     // 设备断开时推通知
	MaxClients  int                  `json:"max_clients"`      // 热点最多同时在线几台，0 = 不限
	KickIdle    bool                 `json:"kick_idle"`        // 超员时踢最久没流量的那台
	Schedules   []Schedule           `json:"schedules"`        // 定时断网
	Quotas      map[string]QuotaSpec `json:"quotas,omitempty"` // 单设备日流量配额
}

// parseHM 把 "22:00" / "7:5" 这类写法解析成当天的分钟数。
func parseHM(v string) (int, error) {
	parts := strings.Split(strings.TrimSpace(v), ":")
	if len(parts) != 2 {
		return 0, fmt.Errorf("时间格式应为 HH:MM：%s", v)
	}
	h, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil || h < 0 || h > 23 {
		return 0, fmt.Errorf("小时不合法：%s", v)
	}
	m, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil || m < 0 || m > 59 {
		return 0, fmt.Errorf("分钟不合法：%s", v)
	}
	return h*60 + m, nil
}

func formatHM(min int) string {
	return fmt.Sprintf("%02d:%02d", min/60, min%60)
}

// normalizeSchedule 校验并整理一条时段规则；days 为空视为每天都生效。
func normalizeSchedule(sc Schedule) (Schedule, error) {
	if !validMAC(sc.MAC) {
		return sc, fmt.Errorf("MAC 不合法")
	}
	from, err := parseHM(sc.From)
	if err != nil {
		return sc, err
	}
	to, err := parseHM(sc.To)
	if err != nil {
		return sc, err
	}
	if from == to {
		return sc, fmt.Errorf("开始与结束不能相同")
	}
	days := make([]int, 0, 7)
	seen := map[int]bool{}
	if len(sc.Days) == 0 {
		for i := 0; i < 7; i++ {
			days = append(days, i)
		}
	} else {
		for _, d := range sc.Days {
			if d < 0 || d > 6 || seen[d] {
				continue
			}
			seen[d] = true
			days = append(days, d)
		}
		if len(days) == 0 {
			return sc, fmt.Errorf("没有有效星期")
		}
	}
	sort.Ints(days)
	return Schedule{
		MAC: strings.ToLower(sc.MAC), From: formatHM(from), To: formatHM(to),
		Days: days, Enabled: sc.Enabled,
	}, nil
}

// scheduleActive 判断某条规则在这一刻是否应当断网。
func scheduleActive(sc Schedule, now time.Time) bool {
	if !sc.Enabled {
		return false
	}
	from, err1 := parseHM(sc.From)
	to, err2 := parseHM(sc.To)
	if err1 != nil || err2 != nil || from == to {
		return false
	}
	minNow := now.Hour()*60 + now.Minute()
	day := int(now.Weekday())
	if from < to {
		return containsDay(sc.Days, day) && minNow >= from && minNow < to
	}
	// 跨零点：今天 from 之后，或昨天 to 之前（昨天开的窗一直管到今天早上）
	if minNow >= from && containsDay(sc.Days, day) {
		return true
	}
	if minNow < to && containsDay(sc.Days, (day+6)%7) {
		return true
	}
	return false
}

func containsDay(days []int, d int) bool {
	for _, x := range days {
		if x == d {
			return true
		}
	}
	return false
}

// activeScheduleMACs 返回此刻需要断网的 MAC 集合（去重，稳定顺序）。
func activeScheduleMACs(list []Schedule, now time.Time) []string {
	set := map[string]bool{}
	var out []string
	for _, sc := range list {
		if !scheduleActive(sc, now) {
			continue
		}
		mac := strings.ToLower(sc.MAC)
		if set[mac] {
			continue
		}
		set[mac] = true
		out = append(out, mac)
	}
	sort.Strings(out)
	return out
}

func normalizeACLMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "black", "blacklist":
		return "black"
	case "white", "whitelist":
		return "white"
	}
	return "off"
}

// validACLMode 判断传进来的模式认不认。
// 以前不认的值会被 normalizeACLMode 悄悄当成 off——调用方（包括面板、
// curl 脚本、第三方）拿到 200 却什么都没改，排查时得翻源码才知道拼错。
func validACLMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "off", "black", "blacklist", "white", "whitelist":
		return true
	}
	return false
}

// normalizeForward 校验一条端口转发，挡掉会写进 iptables 的非法值。
func normalizeForward(r ForwardRule) (ForwardRule, error) {
	proto := strings.ToLower(strings.TrimSpace(r.Proto))
	switch proto {
	case "tcp", "udp":
	case "both", "":
		proto = "both"
	default:
		return r, fmt.Errorf("协议只支持 tcp / udp / both")
	}
	if r.Port < 1 || r.Port > 65535 {
		return r, fmt.Errorf("外网端口要在 1~65535 之间")
	}
	if r.ToPort == 0 {
		r.ToPort = r.Port
	}
	if r.ToPort < 1 || r.ToPort > 65535 {
		return r, fmt.Errorf("内网端口要在 1~65535 之间")
	}
	if !validIP(r.ToIP) {
		return r, fmt.Errorf("内网地址不合法")
	}
	r.Proto = proto
	r.Note = strings.TrimSpace(r.Note)
	if len([]rune(r.Note)) > 24 {
		r.Note = string([]rune(r.Note)[:24])
	}
	return r, nil
}

// ---------------------------------------------------------------- 流量账本

// TrafficItem 是一台客人的流量账：今天用了多少、一共用了多少。
// 单位都是字节；Up = 客人的上行（它发出去的），Down = 它的下行（发给它的）。
type TrafficItem struct {
	MAC       string `json:"mac"`
	Name      string `json:"name,omitempty"`
	UpToday   int64  `json:"up_today"`
	DownToday int64  `json:"down_today"`
	UpTotal   int64  `json:"up_total"`
	DownTotal int64  `json:"down_total"`
	UpBps     int64  `json:"up_bps"`
	DownBps   int64  `json:"down_bps"`
	LastAt    int64  `json:"last_at"`
}

// HistPoint 是「这一分钟内」的流量总量，面板拿它画曲线。
// 存分钟桶而不是每秒点：24 小时只有 1440 个点，JSON 才几十 KB，
// 但足够看出「几点开始有人下载」。
type HistPoint struct {
	T    int64 `json:"t"`
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
	N    int   `json:"n"`
}

type trafficFile struct {
	Date  string                  `json:"date"`
	Items map[string]*TrafficItem `json:"items"`
	Hist  []HistPoint             `json:"hist,omitempty"`
}

// TrafficStore 把 iptables 的累计计数采成「今天/累计」两套账。
// 计数链一旦重建（客户端换 IP），内核计数就从 0 开始，所以要记 baseline，
// 重建后的第一次采样只记基线、不累加，否则会把上一轮的计数重复记一遍。
type TrafficStore struct {
	mu        sync.Mutex
	path      string
	date      string
	items     map[string]*TrafficItem
	last      map[string]int64
	baseline  bool
	sig       string
	lastAt    time.Time
	lastSave  time.Time
	installed bool
	readErr   string

	// 诊断用：最近一轮 Apply/Sample 的真实结果。面板 /api/router 会带出来，
	// 出问题时不用再猜"到底哪一步断了"。
	dbgN     int
	dbgCode  int
	dbgText  string
	dbgBytes int
	dbgKeys  int

	// 分钟级历史：histMin 是当前桶的分钟起点，histUp/histDown 是桶内累计，
	// histMAC 记录这一分钟里有哪些设备活动过（算"并发数"用）。
	hist     []HistPoint
	histMin  int64
	histUp   int64
	histDown int64
	histMAC  map[string]bool
}

func NewTrafficStore(dir string) *TrafficStore {
	t := &TrafficStore{
		path:    filepath.Join(dir, "traffic.json"),
		items:   map[string]*TrafficItem{},
		last:    map[string]int64{},
		histMAC: map[string]bool{},
		date:    time.Now().Format("2006-01-02"),
	}
	t.load()
	return t
}

func (t *TrafficStore) load() {
	data, err := os.ReadFile(t.path)
	if err != nil {
		return
	}
	var f trafficFile
	if json.Unmarshal(data, &f) != nil {
		return
	}
	if f.Items == nil {
		return
	}
	t.items = f.Items
	t.hist = f.Hist
	if f.Date != "" {
		t.date = f.Date
	}
	t.rollDate(time.Now())
}

func (t *TrafficStore) saveLocked() {
	now := time.Now()
	if now.Sub(t.lastSave) < 30*time.Second {
		return
	}
	t.lastSave = now
	if err := os.MkdirAll(filepath.Dir(t.path), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(trafficFile{Date: t.date, Items: t.items, Hist: t.hist}, "", "  ")
	if err != nil {
		return
	}
	tmp := t.path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, t.path)
	}
}

func (t *TrafficStore) rollDate(now time.Time) {
	today := now.Format("2006-01-02")
	if t.date == today {
		return
	}
	// 跨零点：今日账清零，累计账保留
	for _, item := range t.items {
		item.UpToday = 0
		item.DownToday = 0
	}
	t.date = today
	// 曲线也是"今天"的，跨零点一起清；不清的话昨天的峰会把今天压平。
	t.hist = nil
	t.histMin, t.histUp, t.histDown = 0, 0, 0
	t.histMAC = map[string]bool{}
	t.lastSave = time.Time{} // 强制立刻落盘
	t.saveLocked()
	log.Printf("流量账跨日，今日用量已清零（%s）", today)
}

func (t *TrafficStore) item(mac string) *TrafficItem {
	if it, ok := t.items[mac]; ok {
		return it
	}
	it := &TrafficItem{MAC: mac}
	t.items[mac] = it
	return it
}

// Sign 把「接口 + 每台设备 IP」拍成一个指纹，变了才需要重建计数规则。
func trafficSignature(iface string, clients []Client) string {
	var parts []string
	for _, c := range clients {
		if validMAC(c.MAC) && validIP(c.IP) {
			parts = append(parts, c.MAC+"="+c.IP)
		}
	}
	sort.Strings(parts)
	return iface + "|" + strings.Join(parts, ",")
}

// Apply 按当前客户端表重建计数规则。IP 集合没变时直接返回，不碰 iptables。
func (t *TrafficStore) Apply(iface string, clients []Client) []string {
	t.mu.Lock()
	defer t.mu.Unlock()

	sig := trafficSignature(iface, clients)
	if sig == t.sig {
		return nil
	}
	if !validIface(iface) {
		// 不能把 sig 记下来：热点接口读空只是这一次采集的瞬时状态，
		// 记住之后下一轮签名相同就会直接 return，installed 永远回不来。
		t.installed = false
		// 热点没开时 iptables 链要么不存在、要么没接口，这不是故障：
		// 面板上别写"未挂载"，看着像坏了。开热点后下一轮会自动重建。
		t.readErr = "热点没开，流量计数暂停（开热点后自动恢复）"
		return nil
	}

	var errs []string
	var cmds []string
	cmds = append(cmds,
		"iptables -w -N "+countChain+" 2>/dev/null",
		"iptables -w -F "+countChain+" 2>/dev/null",
		"iptables -w -C FORWARD -j "+countChain+" 2>/dev/null || iptables -w -I FORWARD 1 -j "+countChain,
	)
	n := 0
	for _, c := range clients {
		if !validMAC(c.MAC) {
			continue
		}
		t.item(c.MAC)
		if !validIP(c.IP) {
			continue
		}
		// 规则挂在 FORWARD 最前面，命中后 RETURN 原路返回到 FORWARD 的下一条，
		// 只计数、不改任何转发结果。
		up := fmt.Sprintf("iptables -w -A %s -i %s -s %s -m comment --comment %s -j RETURN",
			countChain, iface, c.IP, shellQuote("u:"+c.MAC))
		down := fmt.Sprintf("iptables -w -A %s -o %s -d %s -m comment --comment %s -j RETURN",
			countChain, iface, c.IP, shellQuote("d:"+c.MAC))
		cmds = append(cmds, up, down)
		n++
	}
	// 一条命令下发全表，避免 N 台设备 × 2 条规则 × 一次 fork
	res := runCmd(strings.Join(cmds, "; "), 20*time.Second)
	if res.Code != 0 && !res.Denied() {
		errs = append(errs, res.Fail())
	}

	t.sig = sig
	t.dbgN = n
	t.dbgCode = res.Code
	t.dbgText = res.Text()
	if t.dbgText == "" {
		t.dbgText = "ok"
	} else {
		t.dbgText = firstLine(t.dbgText)
	}
	t.installed = n > 0
	t.last = map[string]int64{}
	t.lastAt = time.Time{}
	t.baseline = true
	if n == 0 {
		if len(clients) == 0 {
			// 热点开着但一台设备都没接：这不是故障，别用"未挂载"吓人。
			t.readErr = "暂无接入设备，还没有可计的流量"
		} else {
			t.readErr = "没有可计数的客户端（缺 IPv4 地址）"
		}
	}
	if len(errs) > 0 {
		t.readErr = strings.Join(errs, "; ")
		t.installed = false
	}
	return errs
}

var reCounterComment = regexp.MustCompile(`/\*\s*([ud]:[0-9a-fA-F:]{17})\s*\*/`)

// parseCounterDump 解析 `iptables -L HSP_CNT -v -n -x` 的行。
// 必须带 -x，否则 iptables 会把大数显示成 1234K/5M，精度直接丢掉。
func parseCounterDump(text string) map[string]int64 {
	out := map[string]int64{}
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[2] != "RETURN" {
			continue
		}
		// 注释在行尾，形如 /* u:aa:bb:cc:dd:ee:ff */
		m := reCounterComment.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		bytes, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		out[m[1]] = bytes
	}
	return out
}

// Sample 读一次计数并累加进账本。每次面板轮询都会调，所以只允许一条 iptables。
func (t *TrafficStore) Sample(iface string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := time.Now()
	t.rollDate(now)
	// 这里不再用 installed 当闸门。installed 只是"上一轮重建成功"的标志，
	// 一旦它因为某次瞬时失败被置 false，就再也没机会置回来——
	// 真机上表现为流量永远是 0、面板 error 却为空。宁可每轮多跑一条
	// iptables -L（约 30ms），也不能让一个布尔位把整条链路锁死。
	out := runText("iptables -w -L "+countChain+" -v -n -x 2>/dev/null", 6*time.Second)
	if out == "" {
		t.readErr = "读取流量计数失败（iptables 无输出）"
		return
	}
	t.ingestLocked(out, now)
}

// ingestLocked 把一次 iptables 计数快照折算成增量并累加。
// 拆出来是为了能脱离真机做单测：Sample 只负责"跑命令"，这里负责"算账"。
// 调用方必须持有 t.mu。
func (t *TrafficStore) ingestLocked(out string, now time.Time) {
	cur := parseCounterDump(out)
	t.dbgBytes = len(out)
	t.dbgKeys = len(cur)
	if len(cur) == 0 {
		if t.readErr == "" {
			t.readErr = "暂无流量计数（没有设备在转发）"
		}
	} else {
		t.readErr = ""
		t.installed = true
	}

	dt := now.Sub(t.lastAt).Seconds()
	if t.lastAt.IsZero() || dt <= 0 || dt > 60 {
		dt = 0
	}

	upDelta := map[string]int64{}
	downDelta := map[string]int64{}
	for key, value := range cur {
		mac := strings.TrimSpace(key[2:])
		if !validMAC(mac) {
			continue
		}
		last, seen := t.last[key]
		var delta int64
		if seen && !t.baseline && value >= last {
			delta = value - last
		}
		t.last[key] = value
		// 先建条目再判断增量：规则先挂上、流量后到的情况下，
		// 原来 delta==0 直接 continue，条目永远不出现，面板上这台设备就像没连过。
		t.item(mac)
		if delta == 0 {
			continue
		}
		if strings.HasPrefix(key, "u:") {
			upDelta[mac] += delta
		} else {
			downDelta[mac] += delta
		}
	}
	t.baseline = false
	t.lastAt = now

	if t.histMin == 0 {
		t.histMin = now.Truncate(time.Minute).Unix()
	}
	if t.histMAC == nil {
		t.histMAC = map[string]bool{}
	}

	for mac, delta := range upDelta {
		it := t.item(mac)
		t.histUp += delta
		t.histMAC[mac] = true
		it.UpToday += delta
		it.UpTotal += delta
		it.LastAt = now.Unix()
		if dt > 0 {
			it.UpBps = int64(float64(delta) / dt)
		}
	}
	for mac, delta := range downDelta {
		it := t.item(mac)
		t.histDown += delta
		t.histMAC[mac] = true
		it.DownToday += delta
		it.DownTotal += delta
		it.LastAt = now.Unix()
		if dt > 0 {
			it.DownBps = int64(float64(delta) / dt)
		}
	}
	t.saveLocked()
}

// FlushMinute 把攒够一分钟的流量结成一个点。由采集循环每轮调用，
// 只有跨过分钟边界才真的落点，所以调用频率无所谓。
func (t *TrafficStore) FlushMinute(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.histMin == 0 || now.Unix() < t.histMin+60 {
		return
	}
	t.hist = append(t.hist, HistPoint{T: t.histMin, Up: t.histUp, Down: t.histDown, N: len(t.histMAC)})
	t.histUp, t.histDown = 0, 0
	t.histMAC = map[string]bool{}
	t.histMin = now.Truncate(time.Minute).Unix()
	// 只留最近 24 小时
	cut := now.Add(-24 * time.Hour).Unix()
	drop := 0
	for drop < len(t.hist) && t.hist[drop].T < cut {
		drop++
	}
	if drop > 0 {
		t.hist = append([]HistPoint(nil), t.hist[drop:]...)
	}
}

// History 返回最近 minutes 分钟的分钟桶，外加这段时间的合计与峰值。
func (t *TrafficStore) History(minutes int) map[string]any {
	if minutes <= 0 {
		minutes = 180
	}
	if minutes > 1440 {
		minutes = 1440
	}
	now := time.Now()
	cut := now.Add(-time.Duration(minutes) * time.Minute).Unix()

	t.mu.Lock()
	points := make([]HistPoint, 0, len(t.hist)+1)
	var up, down, peakUp, peakDown int64
	for _, p := range t.hist {
		if p.T < cut {
			continue
		}
		points = append(points, p)
		up += p.Up
		down += p.Down
		if p.Up > peakUp {
			peakUp = p.Up
		}
		if p.Down > peakDown {
			peakDown = p.Down
		}
	}
	// 把还没结算的当前分钟也带上，曲线尾巴才不会永远是空的
	if t.histMin >= cut && (t.histUp > 0 || t.histDown > 0) {
		points = append(points, HistPoint{T: t.histMin, Up: t.histUp, Down: t.histDown, N: len(t.histMAC)})
		up += t.histUp
		down += t.histDown
		if t.histUp > peakUp {
			peakUp = t.histUp
		}
		if t.histDown > peakDown {
			peakDown = t.histDown
		}
	}
	t.mu.Unlock()

	return map[string]any{
		"ok":        true,
		"minutes":   minutes,
		"points":    points,
		"up":        up,
		"down":      down,
		"peak_up":   peakUp,
		"peak_down": peakDown,
	}
}

// Decay 把不在线设备的瞬时速率归零，否则断开后还显示最后一次的速率。
func (t *TrafficStore) Decay(online map[string]bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for mac, it := range t.items {
		if !online[mac] && (it.UpBps != 0 || it.DownBps != 0) {
			it.UpBps, it.DownBps = 0, 0
		}
	}
}

// Attach 把今日/累计塞进客户端结构体，设备列表直接显示。
func (t *TrafficStore) Attach(clients []Client) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range clients {
		if it, ok := t.items[clients[i].MAC]; ok {
			clients[i].TodayUp = it.UpToday
			clients[i].TodayDown = it.DownToday
			clients[i].TotalUp = it.UpTotal
			clients[i].TotalDown = it.DownTotal
		}
	}
}

// Snapshot 返回面板用的流量表（按今日下行倒序，永远把吃带宽的排前面）。
func (t *TrafficStore) Snapshot(names map[string]string) map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()

	list := make([]TrafficItem, 0, len(t.items))
	var upToday, downToday int64
	for _, it := range t.items {
		if name, ok := names[it.MAC]; ok {
			it.Name = name
		}
		list = append(list, *it)
		upToday += it.UpToday
		downToday += it.DownToday
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].DownToday+list[i].UpToday > list[j].DownToday+list[j].UpToday
	})
	if len(list) > 24 {
		list = list[:24]
	}
	return map[string]any{
		"date":       t.date,
		"items":      list,
		"up_today":   upToday,
		"down_today": downToday,
		"error":      t.readErr,
		"installed":  t.installed,
		"dbg": map[string]any{
			"n":     t.dbgN,
			"code":  t.dbgCode,
			"text":  t.dbgText,
			"bytes": t.dbgBytes,
			"keys":  t.dbgKeys,
		},
	}
}

// Reset 清掉某台设备（mac 为空则全部）的累计账。
func (t *TrafficStore) Reset(mac string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if mac == "" {
		t.items = map[string]*TrafficItem{}
	} else {
		delete(t.items, mac)
	}
	t.lastSave = time.Time{}
	t.saveLocked()
}

// ---------------------------------------------------------------- 连接记录

// Event 是一条上下线记录，路由器后台的「谁什么时候来过」。
type Event struct {
	At   int64  `json:"at"`
	MAC  string `json:"mac"`
	Name string `json:"name,omitempty"`
	IP   string `json:"ip,omitempty"`
	Kind string `json:"kind"` // join / leave
}

type EventLog struct {
	mu       sync.Mutex
	path     string
	events   []Event
	presence map[string]*presenceRec
	// pendingLeave 存「本轮新判定的离开」，由调用方 DrainLeaves 取走推送。
	// 不直接返回是为了不改 Observe 的签名（单测里已经有 5 处调用）。
	pendingLeave []Event
	seeded       bool
}

type presenceRec struct {
	IP       string
	Name     string
	JoinedAt time.Time
	LastSeen time.Time
}

// leaveGrace：设备消失多久才算「下线」。手机上 WiFi 会短暂掉线又回来，
// 2 秒的采样间隔下如果立刻记一条 leave，记录会被噪声塞满。
const leaveGrace = 45 * time.Second

const maxEvents = 300

func NewEventLog(dir string) *EventLog {
	e := &EventLog{
		path:     filepath.Join(dir, "events.json"),
		presence: map[string]*presenceRec{},
	}
	if data, err := os.ReadFile(e.path); err == nil {
		_ = json.Unmarshal(data, &e.events)
	}
	if len(e.events) > maxEvents {
		e.events = e.events[len(e.events)-maxEvents:]
	}
	return e
}

func (e *EventLog) saveLocked() {
	if err := os.MkdirAll(filepath.Dir(e.path), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(e.events, "", "  ")
	if err != nil {
		return
	}
	tmp := e.path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, e.path)
	}
}

func (e *EventLog) appendLocked(ev Event) {
	e.events = append(e.events, ev)
	if len(e.events) > maxEvents {
		e.events = e.events[len(e.events)-maxEvents:]
	}
	e.saveLocked()
}

// Observe 用当前的在线设备表推进状态机：首次出现记 join，超时不见记 leave。
// 返回本轮新接入的设备，交给上层去推通知。
func (e *EventLog) Observe(clients []Client, names map[string]string) []Event {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := time.Now()
	var joins []Event
	online := map[string]bool{}

	for _, c := range clients {
		if c.State != "online" {
			continue
		}
		online[c.MAC] = true
		name := names[c.MAC]
		if rec, ok := e.presence[c.MAC]; ok {
			rec.LastSeen = now
			if c.IP != "" {
				rec.IP = c.IP
			}
			rec.Name = name
			continue
		}
		// 首轮采样把所有已经在线的设备当成「本来就连着」，不刷一屏 join。
		if !e.seeded {
			e.presence[c.MAC] = &presenceRec{IP: c.IP, Name: name, JoinedAt: now, LastSeen: now}
			continue
		}
		ev := Event{At: now.Unix(), MAC: c.MAC, Name: name, IP: c.IP, Kind: "join"}
		e.presence[c.MAC] = &presenceRec{IP: c.IP, Name: name, JoinedAt: now, LastSeen: now}
		e.appendLocked(ev)
		joins = append(joins, ev)
	}
	e.seeded = true

	for mac, rec := range e.presence {
		if online[mac] {
			continue
		}
		if now.Sub(rec.LastSeen) < leaveGrace {
			continue
		}
		ev := Event{
			At: rec.LastSeen.Unix(), MAC: mac, Name: rec.Name, IP: rec.IP, Kind: "leave",
		}
		e.appendLocked(ev)
		e.pendingLeave = append(e.pendingLeave, ev)
		delete(e.presence, mac)
	}
	return joins
}

// DrainLeaves 取走自上次调用以来的离开事件。
func (e *EventLog) DrainLeaves() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.pendingLeave) == 0 {
		return nil
	}
	out := e.pendingLeave
	e.pendingLeave = nil
	return out
}

// Snapshot 返回最近的连接记录（新的在前）。
func (e *EventLog) Snapshot(limit int) []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	if limit <= 0 || limit > len(e.events) {
		limit = len(e.events)
	}
	out := make([]Event, 0, limit)
	for i := len(e.events) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, e.events[i])
	}
	return out
}

// Presence 返回当前在线的连接时长，给「谁连了多久」用。
func (e *EventLog) Presence() map[string]int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]int64{}
	now := time.Now()
	for mac, rec := range e.presence {
		out[mac] = int64(now.Sub(rec.JoinedAt).Seconds())
	}
	return out
}

// ---------------------------------------------------------------- 策略下发

// resetHooks 把三条链在 FORWARD 上的挂载点清掉（每条最多 5 个重复挂载）。
func resetHooksCmds() []string {
	var cmds []string
	for _, chain := range []string{countChain, aclChain, isoChain, schChain} {
		cmds = append(cmds, fmt.Sprintf(
			"for i in 1 2 3 4 5; do iptables -w -D FORWARD -j %s 2>/dev/null || break; done; true", chain))
	}
	return cmds
}

// warnNoIface 是"热点没开、接口未知"时的软提示。
// 配置照常落盘（开热点后会自动下发），所以不该回 ok:false——
// 用户会以为没保存，然后反复点，最后看到配置里明明已经打开了。
const warnNoIface = "热点没开，策略已保存，开热点后自动生效"

// softError 表示"设置成功了，但有一条不影响结果的提示"。
type softError struct{ msg string }

func (e softError) Error() string { return e.msg }

func isSoft(err error) (string, bool) {
	if se, ok := err.(softError); ok {
		return se.msg, true
	}
	return "", false
}

// applyRouterPolicy 把白/黑名单、客户端隔离、端口转发、DNS 劫持全部重建。
// 全部是「先清后建」，所以调用方不需要关心旧规则长什么样。
func (s *Service) applyRouterPolicy() []string {
	if s.mock || s.col == nil {
		return nil
	}
	iface := s.ifaceName()
	p := s.cfg.RouterCopy()

	if !validIface(iface) {
		if p.ACLMode != "off" || p.Isolation || len(p.Forwards) > 0 || p.DNS.Enabled {
			return []string{warnNoIface}
		}
		return nil
	}

	var cmds []string
	cmds = append(cmds, resetHooksCmds()...)

	// 计数链始终挂第一位：被拦下来的设备也照样记流量，否则「封了但不知道封了多少」
	cmds = append(cmds,
		"iptables -w -N "+countChain+" 2>/dev/null",
		"iptables -w -C FORWARD -j "+countChain+" 2>/dev/null || iptables -w -I FORWARD 1 -j "+countChain,
	)

	// 访问控制
	cmds = append(cmds,
		"iptables -w -N "+aclChain+" 2>/dev/null",
		"iptables -w -F "+aclChain+" 2>/dev/null",
	)
	mode := normalizeACLMode(p.ACLMode)
	switch mode {
	case "black":
		for _, mac := range s.cfg.BlockedCopy() {
			if !validMAC(mac) {
				continue
			}
			cmds = append(cmds, fmt.Sprintf(
				"iptables -w -A %s -i %s -m mac --mac-source %s -j DROP", aclChain, iface, mac))
		}
	case "white":
		for _, mac := range p.Allowed {
			if !validMAC(mac) {
				continue
			}
			cmds = append(cmds, fmt.Sprintf(
				"iptables -w -A %s -i %s -m mac --mac-source %s -j RETURN", aclChain, iface, mac))
		}
		cmds = append(cmds, fmt.Sprintf("iptables -w -A %s -i %s -j DROP", aclChain, iface))
	}
	// off 模式只要还有封禁名单也要挂链：否则用户在「关闭」状态下点封禁，
	// 只有老链 HOTSPOT_BLOCK 在拦，HSP_ACL 里一条规则都没有，面板看着像没生效。
	if mode != "off" || len(s.cfg.BlockedCopy()) > 0 {
		cmds = append(cmds, "iptables -w -C FORWARD -j "+aclChain+" 2>/dev/null || iptables -w -I FORWARD 2 -j "+aclChain)
	}
	// v1.10 之前的封禁链 HOTSPOT_BLOCK 退场：同一份 blocked 名单原来被两条链
	// 各下发一遍，谁先命中谁生效，排查时看着像"规则下发了一半"。
	cmds = append(cmds, "for i in 1 2 3; do iptables -w -D FORWARD -j "+blockChain+" 2>/dev/null || break; done; true")

	// 客户端隔离
	cmds = append(cmds,
		"iptables -w -N "+isoChain+" 2>/dev/null",
		"iptables -w -F "+isoChain+" 2>/dev/null",
	)
	if p.Isolation {
		cmds = append(cmds,
			fmt.Sprintf("iptables -w -A %s -i %s -o %s -j DROP", isoChain, iface, iface),
			"iptables -w -C FORWARD -j "+isoChain+" 2>/dev/null || iptables -w -I FORWARD 3 -j "+isoChain,
		)
	}

	// 定时断网：只把「此刻在时段内」的设备写进链。切换由 build() 每轮检查，
	// 到点/过点各重建一次，其余时候不动 iptables。
	cmds = append(cmds,
		"iptables -w -N "+schChain+" 2>/dev/null",
		"iptables -w -F "+schChain+" 2>/dev/null",
	)
	now := time.Now()
	active := activeScheduleMACs(p.Schedules, now)
	for _, mac := range active {
		cmds = append(cmds, fmt.Sprintf(
			"iptables -w -A %s -i %s -m mac --mac-source %s -j DROP", schChain, iface, mac))
	}
	if len(active) > 0 {
		cmds = append(cmds, "iptables -w -C FORWARD -j "+schChain+" 2>/dev/null || iptables -w -I FORWARD 2 -j "+schChain)
		log.Printf("定时断网生效：%d 台设备（%s）", len(active), strings.Join(active, ","))
	}

	// 端口转发 + DNS 劫持（nat 表）
	cmds = append(cmds,
		"iptables -t nat -N "+fwdChain+" 2>/dev/null",
		"iptables -t nat -F "+fwdChain+" 2>/dev/null",
	)
	if p.DNS.Enabled && validIP(p.DNS.Server) {
		for _, proto := range []string{"udp", "tcp"} {
			cmds = append(cmds, fmt.Sprintf(
				"iptables -t nat -A %s -i %s -p %s --dport 53 -j DNAT --to-destination %s:53",
				fwdChain, iface, proto, p.DNS.Server))
		}
	}
	for _, rule := range p.Forwards {
		normalized, err := normalizeForward(rule)
		if err != nil {
			continue
		}
		protos := []string{normalized.Proto}
		if normalized.Proto == "both" {
			protos = []string{"tcp", "udp"}
		}
		for _, proto := range protos {
			cmds = append(cmds, fmt.Sprintf(
				"iptables -t nat -A %s -i %s -p %s --dport %d -j DNAT --to-destination %s:%d",
				fwdChain, iface, proto, normalized.Port, normalized.ToIP, normalized.ToPort))
		}
	}
	if p.DNS.Enabled || len(p.Forwards) > 0 {
		cmds = append(cmds, fmt.Sprintf(
			"iptables -t nat -C PREROUTING -i %s -j %s 2>/dev/null || iptables -t nat -I PREROUTING 1 -i %s -j %s",
			iface, fwdChain, iface, fwdChain))
	} else {
		cmds = append(cmds, fmt.Sprintf(
			"for i in 1 2 3; do iptables -t nat -D PREROUTING -i %s -j %s 2>/dev/null || break; done; true",
			iface, fwdChain))
	}

	res := runCmd(strings.Join(cmds, "; "), 25*time.Second)
	if res.Code != 0 && !res.Denied() {
		msg := res.Fail()
		log.Printf("下发路由器策略失败：%s", msg)
		return []string{msg}
	}
	return nil
}

// ---------------------------------------------------------------- 服务侧入口

// RouterSnapshot 给面板一次性拿全：策略 + 流量账 + 连接记录。
func (s *Service) RouterSnapshot() map[string]any {
	p := s.cfg.RouterCopy()
	out := map[string]any{"policy": p}
	if s.traffic != nil {
		out["traffic"] = s.traffic.Snapshot(s.cfg.NamesCopy())
	}
	if s.events != nil {
		out["events"] = s.events.Snapshot(60)
		out["presence"] = s.events.Presence()
	}
	out["blocked"] = s.cfg.BlockedCopy()
	if leases, src := ReadLeases(); len(leases) > 0 {
		out["leases"] = leases
		out["leases_src"] = src
	} else {
		out["leases"] = []Lease{}
		out["leases_error"] = src
	}
	return out
}

// SetRouter 落盘并立即下发；返回下发时的错误，让面板能显示「策略存了但没生效」。
func (s *Service) SetRouter(p RouterPolicy) error {
	s.cfg.SetRouter(p)
	errs := s.applyRouterPolicy()
	s.invalidateSnapshot()
	var soft, hard []string
	for _, e := range errs {
		if e == warnNoIface {
			soft = append(soft, e)
			continue
		}
		hard = append(hard, e)
	}
	if len(hard) > 0 {
		s.SetErr(strings.Join(hard, "; "))
		return fmt.Errorf("%s", strings.Join(hard, "; "))
	}
	if len(soft) > 0 {
		return softError{strings.Join(soft, "; ")}
	}
	return nil
}

// SetIsolation 开关客户端隔离。
func (s *Service) SetIsolation(on bool) error {
	p := s.cfg.RouterCopy()
	p.Isolation = on
	return s.SetRouter(p)
}

// SetACLMode 切访问控制模式。白名单模式会把当前在线设备自动加进名单，
// 否则一开白名单，正在用的人立刻全断——那是很糟的体验。
func (s *Service) SetACLMode(mode string, autoAllow []string) error {
	p := s.cfg.RouterCopy()
	p.ACLMode = normalizeACLMode(mode)
	if p.ACLMode == "white" {
		for _, mac := range autoAllow {
			if validMAC(mac) {
				exists := false
				for _, a := range p.Allowed {
					if a == mac {
						exists = true
						break
					}
				}
				if !exists {
					p.Allowed = append(p.Allowed, mac)
				}
			}
		}
		sort.Strings(p.Allowed)
	}
	return s.SetRouter(p)
}

// SetAllowed 增删白名单成员。
func (s *Service) SetAllowed(mac string, allowed bool) error {
	if !validMAC(mac) {
		return fmt.Errorf("MAC 地址格式不正确")
	}
	// 黑名单模式下面板上的「拒绝」就该是真的拉黑。原来不管什么模式都往
	// 白名单里删，黑名单模式下等于什么都没做——真机上点完 HSP_ACL 是空的。
	if normalizeACLMode(s.cfg.RouterCopy().ACLMode) == "black" {
		s.cfg.SetBlocked(mac, !allowed)
		_ = s.cfg.Save()
		return s.SetRouter(s.cfg.RouterCopy())
	}
	if allowed {
		s.cfg.AddAllowed(mac)
	} else {
		s.cfg.RemoveAllowed(mac)
	}
	_ = s.cfg.Save()
	return s.SetRouter(s.cfg.RouterCopy())
}

// AddForward 增加一条端口转发。
func (s *Service) AddForward(rule ForwardRule) error {
	normalized, err := normalizeForward(rule)
	if err != nil {
		return err
	}
	p := s.cfg.RouterCopy()
	for _, old := range p.Forwards {
		if old.Port == normalized.Port && (old.Proto == normalized.Proto || old.Proto == "both" || normalized.Proto == "both") {
			return fmt.Errorf("外网端口 %d 已经有转发了", normalized.Port)
		}
	}
	if len(p.Forwards) >= 16 {
		return fmt.Errorf("最多 16 条转发规则")
	}
	p.Forwards = append(p.Forwards, normalized)
	return s.SetRouter(p)
}

// RemoveForward 按「协议 + 外网端口」删一条转发。
func (s *Service) RemoveForward(proto string, port int) error {
	p := s.cfg.RouterCopy()
	out := p.Forwards[:0]
	removed := false
	for _, old := range p.Forwards {
		if old.Port == port && (old.Proto == proto || proto == "" || proto == "both") {
			removed = true
			continue
		}
		out = append(out, old)
	}
	if !removed {
		return fmt.Errorf("没有找到这条转发")
	}
	p.Forwards = out
	return s.SetRouter(p)
}

// SetDNSPolicy 开关 DNS 劫持。
func (s *Service) SetDNSPolicy(on bool, server string) error {
	p := s.cfg.RouterCopy()
	if on && !validIP(server) {
		return fmt.Errorf("DNS 服务器地址不合法")
	}
	p.DNS.Enabled = on
	if server != "" {
		p.DNS.Server = server
	}
	return s.SetRouter(p)
}

// SetNotifyJoin 开关新设备通知。
// AddSchedule 增一条定时断网。同一台设备同一时段重复添加会覆盖（改开关用 toggle）。
func (s *Service) AddSchedule(sc Schedule) error {
	n, err := normalizeSchedule(sc)
	if err != nil {
		return err
	}
	p := s.cfg.RouterCopy()
	for i, old := range p.Schedules {
		if old.MAC == n.MAC && old.From == n.From && old.To == n.To {
			p.Schedules[i] = n
			return s.SetRouter(p)
		}
	}
	if len(p.Schedules) >= maxSchedules {
		return fmt.Errorf("最多 %d 条时段规则", maxSchedules)
	}
	// 新建的时段默认就生效。原来的默认是 enabled=false，用户在面板上
	// 加完一条规则看不出任何变化，还得再点一次开关——真机上就被当成"加了没反应"。
	n.Enabled = true
	p.Schedules = append(p.Schedules, n)
	return s.SetRouter(p)
}

// RemoveSchedule 删一条；mac 为空表示清空全部。
func (s *Service) RemoveSchedule(mac, from, to string) error {
	p := s.cfg.RouterCopy()
	if mac == "" {
		p.Schedules = nil
		return s.SetRouter(p)
	}
	out := p.Schedules[:0]
	hit := false
	for _, sc := range p.Schedules {
		if strings.EqualFold(sc.MAC, mac) && (from == "" || sc.From == from) && (to == "" || sc.To == to) {
			hit = true
			continue
		}
		out = append(out, sc)
	}
	if !hit {
		return fmt.Errorf("没有匹配的时段规则")
	}
	p.Schedules = out
	return s.SetRouter(p)
}

// ToggleSchedule 单独开关一条时段，不用删了重加。
func (s *Service) ToggleSchedule(mac, from, to string, enabled bool) error {
	p := s.cfg.RouterCopy()
	for i, sc := range p.Schedules {
		if strings.EqualFold(sc.MAC, mac) && (from == "" || sc.From == from) && (to == "" || sc.To == to) {
			p.Schedules[i].Enabled = enabled
			return s.SetRouter(p)
		}
	}
	return fmt.Errorf("没有匹配的时段规则")
}

func (s *Service) SetNotifyJoin(on bool) error {
	p := s.cfg.RouterCopy()
	p.NotifyJoin = on
	s.cfg.SetRouter(p)
	return nil
}
