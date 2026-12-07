package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 功能自检：把面板每个功能面都做一次「只读探测」，逐条给结论。
//
// 设计约束（重要）：
//   - 只读。绝不启停热点、不改配置、不发推送、不亮屏、不清账本。
//     自检是给用户点着玩的，点一下就把热点关了是绝对不能接受的。
//   - 每项都带耗时可看，慢的项要能一眼看出来是卡在哪条命令上。
//   - 结论分四档：ok / warn / fail / skip（skip = 当前环境不适用，不算错）。
//   - 输出要能整段复制给我看，所以同时生成一份纯文本日志。

const (
	stOK   = "ok"
	stWarn = "warn"
	stFail = "fail"
	stSkip = "skip"
)

// SelfTestItem 是一条自检结论。
type SelfTestItem struct {
	Group  string `json:"group"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	MS     int64  `json:"ms"`
}

type selfTestCtx struct {
	s    *Service
	cfg  *Config
	mock bool
}

// st 是一条检查的返回值。
type st struct {
	status string
	detail string
}

func okSt(format string, a ...any) st   { return st{stOK, fmt.Sprintf(format, a...)} }
func warnSt(format string, a ...any) st { return st{stWarn, fmt.Sprintf(format, a...)} }
func failSt(format string, a ...any) st { return st{stFail, fmt.Sprintf(format, a...)} }
func skipSt(format string, a ...any) st { return st{stSkip, fmt.Sprintf(format, a...)} }

type selfTestCheck struct {
	group string
	name  string
	fn    func(c *selfTestCtx) st
}

// SelfTest 跑一遍全部自检，返回可直接 JSON 化的结果。
func (s *Service) SelfTest() map[string]any {
	started := time.Now()
	c := &selfTestCtx{s: s, cfg: s.cfg, mock: s.mock}

	groups := []struct {
		name   string
		checks []selfTestCheck
	}{
		{"运行环境", runtimeChecks},
		{"热点", hotspotChecks},
		{"网络策略", routerChecks},
		{"手机", phoneChecks},
		{"场景", sceneChecks},
		{"屏幕", screenChecks},
		{"推送", notifyChecks},
		{"电源", powerChecks},
		{"开发者调试", devChecks},
		{"服务与数据", serviceChecks},
	}

	items := make([]SelfTestItem, 0, 64)
	count := map[string]int{stOK: 0, stWarn: 0, stFail: 0, stSkip: 0}
	for _, g := range groups {
		for _, ck := range g.checks {
			t0 := time.Now()
			res := safeCheck(c, ck.fn)
			it := SelfTestItem{
				Group:  g.name,
				Name:   ck.name,
				Status: res.status,
				Detail: res.detail,
				MS:     time.Since(t0).Milliseconds(),
			}
			items = append(items, it)
			count[it.Status]++
		}
	}

	took := time.Since(started)
	rep := map[string]any{
		"ok":      count[stFail] == 0,
		"version": Version,
		"at":      started.Format("2006-01-02 15:04:05"),
		"took_ms": took.Milliseconds(),
		"mock":    s.mock,
		"summary": map[string]any{
			"total": len(items),
			"ok":    count[stOK],
			"warn":  count[stWarn],
			"fail":  count[stFail],
			"skip":  count[stSkip],
		},
		"items": items,
		"text":  selfTestText(repHeader(s, started), items, took),
	}
	return rep
}

func safeCheck(c *selfTestCtx, fn func(*selfTestCtx) st) (out st) {
	defer func() {
		if r := recover(); r != nil {
			out = failSt("检查本身崩了：%v", r)
		}
	}()
	if fn == nil {
		return skipSt("未实现")
	}
	return fn(c)
}

func repHeader(s *Service, at time.Time) string {
	caps := Caps{}
	switch {
	case s.mock:
		caps = mockCaps()
	case s.col != nil:
		caps = s.col.caps
	}
	dev := strings.TrimSpace(caps.Brand + " " + caps.Model)
	if dev == "" {
		dev = "未知设备"
	}
	return fmt.Sprintf("热点控制台功能自检 v%s  ·  %s  ·  %s / Android %s (API %s) / %s",
		Version, at.Format("2006-01-02 15:04:05"), dev, caps.Android, caps.SDK, caps.Level)
}

var statusMark = map[string]string{stOK: "OK  ", stWarn: "WARN", stFail: "FAIL", stSkip: "SKIP"}

func selfTestText(header string, items []SelfTestItem, took time.Duration) string {
	var b strings.Builder
	b.WriteString(header + "\n")
	if len(items) > 0 && items[0].Group != "" {
		b.WriteString(strings.Repeat("-", 60) + "\n")
	}
	lastGroup := ""
	for _, it := range items {
		if it.Group != lastGroup {
			if lastGroup != "" {
				b.WriteString("\n")
			}
			b.WriteString("[" + it.Group + "]\n")
			lastGroup = it.Group
		}
		fmt.Fprintf(&b, "  %s %-14s %s\n", statusMark[it.Status], it.Name, it.Detail)
	}
	// 汇总
	n := map[string]int{}
	for _, it := range items {
		n[it.Status]++
	}
	b.WriteString("\n" + strings.Repeat("-", 60) + "\n")
	fmt.Fprintf(&b, "合计 %d 项：OK %d · WARN %d · FAIL %d · SKIP %d，耗时 %dms\n",
		len(items), n[stOK], n[stWarn], n[stFail], n[stSkip], took.Milliseconds())
	return b.String()
}

// ---------------------------------------------------------------- 运行环境

var runtimeChecks = []selfTestCheck{
	{"运行环境", "root 权限", func(c *selfTestCtx) st {
		if c.mock {
			return skipSt("mock 模式，不判权限")
		}
		uid := 0
		if c.s.col != nil {
			uid = c.s.col.caps.UID
		}
		if uid == 0 {
			return okSt("uid=0，可写 sysfs / 改 iptables")
		}
		return failSt("uid=%d，非 root：热点控制、限速、停充都会失败", uid)
	}},
	{"运行环境", "版本与路径", func(c *selfTestCtx) st {
		p := c.s.selfPath()
		if _, err := os.Stat(p); err != nil {
			return warnSt("v%s，但二进制路径读不到：%s", Version, p)
		}
		return okSt("v%s，%s，%s/%s", Version, p, runtime.GOOS, runtime.GOARCH)
	}},
	{"运行环境", "数据目录可写", func(c *selfTestCtx) st {
		probe := filepath.Join(DataDir, ".selftest.tmp")
		if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
			return failSt("写不进 %s：%v", DataDir, err)
		}
		_ = os.Remove(probe)
		n := 0
		if ents, err := os.ReadDir(DataDir); err == nil {
			n = len(ents)
		}
		return okSt("%s（%d 个文件）", DataDir, n)
	}},
	{"运行环境", "配置文件", func(c *selfTestCtx) st {
		p := filepath.Join(DataDir, "config.json")
		fi, err := os.Stat(p)
		if err != nil {
			return warnSt("还没有 config.json（保存任意设置后生成）：%v", err)
		}
		if c.cfg == nil {
			return failSt("配置对象没加载")
		}
		guard := c.cfg.ChargeGuardCopy()
		_ = guard
		return okSt("%.1f KB，rev=%d", float64(fi.Size())/1024, c.cfg.Rev())
	}},
	{"运行环境", "面板监听", func(c *selfTestCtx) st {
		if c.mock {
			return skipSt("mock 模式不探端口")
		}
		port := c.cfg.Port
		if port <= 0 {
			return failSt("配置里的端口是 %d", port)
		}
		addr := fmt.Sprintf("127.0.0.1:%d", port)
		conn, err := net.DialTimeout("tcp", addr, 900*time.Millisecond)
		if err != nil {
			return failSt("%s 连不上：%v", addr, err)
		}
		_ = conn.Close()
		return okSt("%s 在听（listen=%q）", addr, c.cfg.Listen)
	}},
	{"运行环境", "系统时间", func(c *selfTestCtx) st {
		now := time.Now()
		zone, off := now.Zone()
		if now.Year() < 2020 {
			return failSt("时钟疑似不对：%s", now.Format("2006-01-02 15:04"))
		}
		return okSt("%s（%s UTC%+d）", now.Format("01-02 15:04:05"), zone, off/3600)
	}},
}

// ---------------------------------------------------------------- 热点

var hotspotChecks = []selfTestCheck{
	{"热点", "热点接口", func(c *selfTestCtx) st {
		if c.mock {
			return okSt("wlan1 (mock)")
		}
		iface := c.s.ifaceName()
		if !validIface(iface) {
			return warnSt("没认出热点接口（热点可能关着）")
		}
		ip := ""
		if c.s.col != nil {
			_, ip = c.s.col.HotspotIface(time.Now())
		}
		return okSt("%s，ip=%s", iface, ip)
	}},
	{"热点", "热点开关状态", func(c *selfTestCtx) st {
		on := c.s.HotspotActive()
		hs := c.cfg.HotspotCopy()
		if !on {
			return warnSt("当前是关的（%s / %s），自检不替你打开", hs.SSID, hs.Security)
		}
		return okSt("开着：SSID=%q 加密=%s 频段=%s", hs.SSID, hs.Security, hs.Band)
	}},
	{"热点", "在线客户端", func(c *selfTestCtx) st {
		cl := c.s.currentClients()
		if len(cl) == 0 {
			return warnSt("0 台（没客户端时场景引擎不会主动保持热点）")
		}
		return okSt("%d 台在线", len(cl))
	}},
	{"热点", "开机自启", func(c *selfTestCtx) st {
		sc := c.cfg.SceneCopy()
		if sc.Boot.Enabled {
			return okSt("开：启动后 %ds 自动开热点", sc.Boot.DelaySec)
		}
		return skipSt("没开开机自启")
	}},
	{"热点", "无客户端自动关", func(c *selfTestCtx) st {
		// 面板的自动关是场景/服务里的定时逻辑，这里只报配置面
		return skipSt("由「场景 → 定时/围栏」控制，见场景组")
	}},
}

// ---------------------------------------------------------------- 网络策略

var routerChecks = []selfTestCheck{
	{"网络策略", "iptables 封禁链", func(c *selfTestCtx) st {
		if c.mock {
			return skipSt("mock 模式")
		}
		out := runText("iptables -w -t filter -L HOTSPOT_BLOCK -n 2>&1 | head -n 3", 3*time.Second)
		if strings.Contains(out, "No chain") || strings.Contains(out, "does not exist") {
			return warnSt("HOTSPOT_BLOCK 还没建（封设备 / 隔离都用它，开热点后会自动建）")
		}
		if strings.TrimSpace(out) == "" {
			return warnSt("iptables 无输出")
		}
		return okSt("%s", firstLine(out))
	}},
	{"网络策略", "限速队列", func(c *selfTestCtx) st {
		if c.mock {
			return skipSt("mock 模式")
		}
		iface := c.s.ifaceName()
		if !validIface(iface) {
			return skipSt("热点接口不明，跳过")
		}
		raw := runText("tc qdisc show dev "+shellQuote(iface)+" 2>&1 | head -n 8", 3*time.Second)
		// 安卓的 tc 对每个队列都会先吐一句 "Android does not support qdisc 'mq'"，
		// 真正的队列在下一行（qdisc mq 0: root）。不把这句噪声滤掉，
		// 上一版就在这里误报了一条 WARN。
		var lines []string
		for _, ln := range strings.Split(raw, "\n") {
			ln = strings.TrimSpace(ln)
			if ln == "" || strings.Contains(ln, "does not support") {
				continue
			}
			lines = append(lines, ln)
		}
		if len(lines) == 0 {
			return warnSt("tc 没给出队列信息（%s）", firstLine(raw))
		}
		joined := strings.Join(lines, " | ")
		if strings.Contains(joined, "htb") || strings.Contains(joined, "cake") || strings.Contains(joined, "fq_codel") || strings.Contains(joined, "fq ") {
			return okSt("%s", lines[0])
		}
		return okSt("%s（默认队列，限速会挂在 mq 的叶子上）", lines[0])
	}},
	{"网络策略", "客户端隔离", func(c *selfTestCtx) st {
		r := c.cfg.RouterCopy()
		if !r.Isolation {
			return skipSt("没开隔离")
		}
		return okSt("开：客人之间互不可见")
	}},
	{"网络策略", "黑白名单", func(c *selfTestCtx) st {
		r := c.cfg.RouterCopy()
		blocked := len(c.cfg.BlockedCopy())
		mode := r.ACLMode
		if mode == "" {
			mode = "off"
		}
		if mode == "off" && blocked == 0 {
			return skipSt("off，没有封禁设备")
		}
		return okSt("模式=%s，封禁=%d，白名单=%d", mode, blocked, len(r.Allowed))
	}},
	{"网络策略", "端口转发", func(c *selfTestCtx) st {
		r := c.cfg.RouterCopy()
		if len(r.Forwards) == 0 {
			return skipSt("没有转发规则")
		}
		return okSt("%d 条", len(r.Forwards))
	}},
	{"网络策略", "DNS 策略", func(c *selfTestCtx) st {
		r := c.cfg.RouterCopy()
		if !r.DNS.Enabled {
			return skipSt("没接管 DNS")
		}
		return okSt("接管中，上游=%s", r.DNS.Server)
	}},
	{"网络策略", "定时断网", func(c *selfTestCtx) st {
		r := c.cfg.RouterCopy()
		if len(r.Schedules) == 0 {
			return skipSt("没有定时规则")
		}
		return okSt("%d 条规则", len(r.Schedules))
	}},
	{"网络策略", "配额 / 超员", func(c *selfTestCtx) st {
		r := c.cfg.RouterCopy()
		if len(r.Quotas) == 0 && r.MaxClients == 0 {
			return skipSt("没设配额，也不限台数")
		}
		return okSt("配额设备 %d，最大 %d 台，踢闲=%s", len(r.Quotas), r.MaxClients, boolCN(r.KickIdle))
	}},
	{"网络策略", "流量账本", func(c *selfTestCtx) st {
		snap := c.s.traffic.Snapshot(c.cfg.NamesCopy())
		n := 0
		if v, ok := snap["items"]; ok && v != nil {
			n = reflect.ValueOf(v).Len()
		}
		if n == 0 {
			return warnSt("今天还没有记账")
		}
		return okSt("今天记了 %d 台设备", n)
	}},
	{"网络策略", "上游探测", func(c *selfTestCtx) st {
		up := c.s.upstreamCfg()
		if !up.Enabled {
			return skipSt("没开上游探测")
		}
		m := c.s.UpstreamStatus()
		return okSt("目标 %s 每 %ds，当前 %v", up.Target, up.Interval, m["state"])
	}},
}

// ---------------------------------------------------------------- 手机

var phoneChecks = []selfTestCheck{
	{"手机", "电量采集", func(c *selfTestCtx) st {
		b := c.s.phone.LastBattery()
		if !b.OK && b.Level == 0 {
			return failSt("读不到电量（/sys/class/power_supply 没权限？）%s", b.Err)
		}
		txt := b.StatusText
		if txt == "" {
			txt = chargeStateCN(b.Status)
		}
		return okSt("%d%%，%s，温度 %.1f℃，插着：%s", b.Level, txt, b.TempC, b.Plugged)
	}},
	{"手机", "充电控制节点", func(c *selfTestCtx) st {
		if c.mock {
			return okSt("mock 节点")
		}
		p := c.s.phone.chargeNodePath()
		if p == "" {
			return warnSt("没找到可写的停充节点：充电保护 / 温控 / 智能充电都会失效")
		}
		return okSt("%s", p)
	}},
	{"手机", "充电保护", func(c *selfTestCtx) st {
		g := c.cfg.ChargeGuardCopy()
		if !g.Enabled {
			return skipSt("没开")
		}
		return okSt("到 %d%% 停，回 %d%% 恢复，最小间隔 %d 分", g.StopAt, g.ResumeAt, g.MinIntervalMin)
	}},
	{"手机", "充电温控", func(c *selfTestCtx) st {
		g := c.cfg.TempGuardCopy()
		if !g.Enabled {
			return skipSt("没开")
		}
		return okSt("%d℃ 停，%d℃ 恢复", g.StopAt, g.ResumeAt)
	}},
	{"手机", "智能充电", func(c *selfTestCtx) st {
		sc := c.cfg.SmartChargeCopy()
		if !sc.Enabled {
			return skipSt("没开")
		}
		return okSt("保护时段 %s-%s 保持 %d%%，出门前 %d 分充满", sc.From, sc.To, sc.Target, sc.FillLeadMin)
	}},
	{"手机", "APN 列表", func(c *selfTestCtx) st {
		list, src := c.s.phone.ListAPN()
		if len(list) == 0 {
			return warnSt("一条都没读到（来源 %s）", src)
		}
		if strings.TrimSpace(src) == "" {
			src = "缓存"
		}
		return okSt("%d 条，来源 %s", len(list), src)
	}},
	{"手机", "APN 备份", func(c *selfTestCtx) st {
		if b := c.cfg.APNOriginalCopy(); b != nil {
			return okSt("有备份：id=%d name=%s apn=%s（%s）", b.ID, b.Name, b.APN, b.At)
		}
		return warnSt("没备份过：切 APN 之前一定要先备份")
	}},
	{"手机", "电量告警", func(c *selfTestCtx) st {
		a := c.cfg.PhoneAlertsCopy()
		if !a.Enabled {
			return skipSt("没开")
		}
		return okSt("偏低≤%d，很低≤%d，告急≤%d", a.Warn, a.Critical, a.Emergency)
	}},
	{"手机", "CPU 频率节点", func(c *selfTestCtx) st {
		if c.mock {
			return okSt("mock 三簇")
		}
		n := 0
		for i := 0; i < 8; i++ {
			if fileExists(fmt.Sprintf("/sys/devices/system/cpu/cpu%d/cpufreq/scaling_max_freq", i)) {
				n++
			}
		}
		if n == 0 {
			return warnSt("没有 scaling_max_freq：限频会退化")
		}
		return okSt("%d 个核可写", n)
	}},
	{"手机", "内存", func(c *selfTestCtx) st {
		data, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return skipSt("读不到 /proc/meminfo")
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "MemAvailable:") {
				f := strings.Fields(line)
				if len(f) >= 2 {
					kb, _ := strconv.ParseInt(f[1], 10, 64)
					return okSt("可用 %d MB", kb/1024)
				}
			}
		}
		return skipSt("MemAvailable 没找到")
	}},
}

func chargeStateCN(code int) string {
	if t, ok := batteryStatusText[code]; ok {
		return t
	}
	return "状态未知"
}

// ---------------------------------------------------------------- 场景

var sceneChecks = []selfTestCheck{
	{"场景", "定时规则", func(c *selfTestCtx) st {
		sc := c.cfg.SceneCopy()
		if len(sc.Schedules) == 0 {
			return skipSt("没有定时规则")
		}
		on := 0
		for _, r := range sc.Schedules {
			if r.isEnabled() {
				on++
			}
		}
		return okSt("%d 条（启用 %d）", len(sc.Schedules), on)
	}},
	{"场景", "下次触发", func(c *selfTestCtx) st {
		sc := c.cfg.SceneCopy()
		now := time.Now()
		best := ""
		bestName := ""
		for _, r := range sc.Schedules {
			if !r.isEnabled() {
				continue
			}
			if nx := nextRuleTime(r, now); nx != "" {
				if best == "" || nx < best {
					best, bestName = nx, r.Name
				}
			}
		}
		if best == "" {
			return skipSt("没有可算的下一次")
		}
		return okSt("%s（%s）", best, bestName)
	}},
	{"场景", "定位围栏", func(c *selfTestCtx) st {
		sc := c.cfg.SceneCopy()
		if !sc.Geo.Enabled {
			return skipSt("没开")
		}
		f := c.s.scene.ReadLocation()
		if !f.OK {
			return warnSt("已配置，但当前定位读不到（半径 %dm）", sc.Geo.RadiusM)
		}
		return okSt("半径 %dm，当前定位误差 %.0fm", sc.Geo.RadiusM, f.AccM)
	}},
	{"场景", "WiFi 触发", func(c *selfTestCtx) st {
		sc := c.cfg.SceneCopy()
		if !sc.WiFi.Enabled {
			return skipSt("没开")
		}
		on, ssid := c.s.scene.ReadWiFi()
		count := 0
		for _, x := range sc.WiFi.SSIDs {
			if strings.TrimSpace(x) != "" {
				count++
			}
		}
		return okSt("目标 %d 个 SSID，当前 %s（%s）", count, ssid, boolCN(on))
	}},
	{"场景", "手动操作冷却", func(c *selfTestCtx) st {
		sc := c.cfg.SceneCopy()
		if sc.ManualHoldMin <= 0 {
			return skipSt("没设冷却")
		}
		return okSt("手动开关热点后 %d 分钟不让场景改动", sc.ManualHoldMin)
	}},
	{"场景", "播报开关", func(c *selfTestCtx) st {
		sc := c.cfg.SceneCopy()
		return okSt("开热点播报=%s，关热点播报=%s", boolCN(sc.SpeakOn), boolCN(sc.SpeakOff))
	}},
	{"场景", "整点报时", func(c *selfTestCtx) st {
		ch := c.cfg.ChimeCopy()
		if !ch.Enabled {
			return skipSt("没开")
		}
		parts := []string{}
		if ch.OnHour {
			parts = append(parts, "整点")
		}
		if ch.OnHalf {
			parts = append(parts, "半点")
		}
		return okSt("%s，静音 %d-%d 点，念时间=%s", strings.Join(parts, "+"), ch.QuietFrom, ch.QuietTo, boolCN(ch.SpeakTime))
	}},
}

// ---------------------------------------------------------------- 屏幕

var screenChecks = []selfTestCheck{
	{"屏幕", "显示状态", func(c *selfTestCtx) st {
		snap := c.s.screen.Snapshot()
		state := str(snap["display_state"])
		wake := str(snap["wakefulness"])
		if c.mock {
			return okSt("ON / Awake（mock）")
		}
		if state == "" {
			return failSt("读不到 Display Power（dumpsys 不可用？）")
		}
		if state == "OFF" {
			// 熄屏是省电的正常状态，不是问题；标 WARN 会天天挂在首页没人当回事。
			return okSt("熄屏中（%s）：画面靠缓存帧，点一下会先唤醒再注入", wake)
		}
		return okSt("%s / %s", state, wake)
	}},
	{"屏幕", "背光节点", func(c *selfTestCtx) st {
		snap := c.s.screen.Snapshot()
		node := str(snap["node"])
		if node == "" {
			if str(snap["display_state"]) == "OFF" {
				return skipSt("熄屏时 sysfs 背光目录读不出来，属正常；亮屏后会自动重探")
			}
			return warnSt("亮着屏却没找到可写背光节点：黑屏模式用不了")
		}
		return okSt("%s，当前 %d/%d", node, snap["brightness"], snap["max_brightness"])
	}},
	{"屏幕", "黑屏模式", func(c *selfTestCtx) st {
		snap := c.s.screen.Snapshot()
		on, _ := snap["blackout"].(bool)
		if !on {
			return skipSt("当前没开")
		}
		return okSt("开着：画面保留、背光为 0，最长 30 分钟自恢复")
	}},
	{"屏幕", "取帧", func(c *selfTestCtx) st {
		snap := c.s.screen.Snapshot()
		age, _ := snap["frame_age_s"].(int)
		errText := str(snap["frame_error"])
		if errText != "" {
			return failSt("取帧报错：%s", errText)
		}
		if age > 120 {
			return warnSt("最后一帧是 %ds 前的", age)
		}
		return okSt("%v×%v，最后一帧 %ds 前，%d fps", snap["frame_width"], snap["height"], age, snap["fps"])
	}},
	{"屏幕", "输入注入", func(c *selfTestCtx) st {
		if c.mock {
			return skipSt("mock 模式")
		}
		if strings.TrimSpace(runText("command -v input 2>/dev/null | head -n1", 2*time.Second)) == "" {
			return failSt("找不到 input 命令：点按 / 滑动都发不出去")
		}
		return okSt("input 可用（熄屏时会先唤醒再注入）")
	}},
	{"屏幕", "截图归档", func(c *selfTestCtx) st {
		dir := filepath.Join(DataDir, "shots")
		ents, err := os.ReadDir(dir)
		if err != nil {
			return skipSt("还没存过截图")
		}
		return okSt("%d 张", len(ents))
	}},
	{"屏幕", "视频模式", func(c *selfTestCtx) st {
		// 视频要浏览器侧协商，这里只报 profile 与产物是否在
		n := 0
		if ents, err := os.ReadDir(DataDir); err == nil {
			for _, e := range ents {
				if strings.HasPrefix(e.Name(), "screen-") && strings.HasSuffix(e.Name(), ".mp4") {
					n++
				}
			}
		}
		if n == 0 {
			return skipSt("没录过视频")
		}
		return okSt("最近产物 %d 个", n)
	}},
}

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// ---------------------------------------------------------------- 推送

var notifyChecks = []selfTestCheck{
	{"推送", "通道数量", func(c *selfTestCtx) st {
		ch := c.cfg.NotifyCopy()
		on := 0
		for _, x := range ch {
			if x.Enabled {
				on++
			}
		}
		if len(ch) == 0 {
			return warnSt("一条都没有：电量/接入/断开/停充这些通知全发不出去")
		}
		if on == 0 {
			return warnSt("%d 条但全部停用", len(ch))
		}
		return okSt("%d 条，启用 %d 条", len(ch), on)
	}},
	{"推送", "通道配置完整性", func(c *selfTestCtx) st {
		ch := c.cfg.NotifyCopy()
		var bad []string
		for _, x := range ch {
			if !x.Enabled {
				continue
			}
			if _, okType := notifyTypes[x.Type]; !okType {
				bad = append(bad, x.Type+"(未知类型)")
				continue
			}
			if detail := notifyConfigProblem(x); detail != "" {
				bad = append(bad, x.Type+":"+detail)
			}
		}
		if len(bad) > 0 {
			return failSt("缺参数：%s", strings.Join(bad, "；"))
		}
		return okSt("启用的通道参数都齐")
	}},
	{"推送", "系统通知权限", func(c *selfTestCtx) st {
		if c.mock {
			return skipSt("mock 模式")
		}
		// Android 11 的 cmd notification 没有查询类子命令（只有 allow_listener 那一堆），
		// 所以这里不查策略，改查「能不能发」：post 子命令在不在。
		out := runText("cmd notification 2>&1 | head -n 20", 3*time.Second)
		if !strings.Contains(out, "post") {
			return warnSt("cmd notification 不支持 post：系统通知栏通道发不出去")
		}
		return okSt("cmd notification post 可用")
	}},
	{"推送", "面板 App", func(c *selfTestCtx) st {
		if c.mock {
			return skipSt("mock 模式")
		}
		out := runText("pm list packages com.hotspot.panel 2>/dev/null | head -n1", 3*time.Second)
		if strings.TrimSpace(out) == "" {
			return warnSt("没装面板 App：报时只能走 TTS/播放器，通知栏也发不了")
		}
		return okSt("已安装 %s", strings.TrimSpace(out))
	}},
	{"推送", "播报链路", func(c *selfTestCtx) st {
		snap := c.s.chime.Snapshot()
		text := str(snap["last_text"])
		if strings.TrimSpace(text) == "" {
			return skipSt("本次启动后还没播过（报时/场景播报共用这条链路）")
		}
		return okSt("上次：%s（%s）", text, str(snap["last_via"]))
	}},
}

// notifyConfigProblem 只做"够不够发出去"的静态校验，不发请求。
func notifyConfigProblem(ch NotifyChannel) string {
	need := func(v, name string) string {
		if strings.TrimSpace(v) == "" {
			return "缺" + name
		}
		return ""
	}
	switch ch.Type {
	case "system":
		return ""
	case "gotify":
		if p := need(ch.URL, "服务器地址"); p != "" {
			return p
		}
		if p := need(ch.Token, "应用 token"); p != "" {
			return p
		}
	case "dingtalk":
		if p := need(ch.URL, "webhook"); p != "" {
			return p
		}
	case "feishu":
		if p := need(ch.URL, "webhook"); p != "" {
			return p
		}
	case "pushplus", "pushdeer":
		if p := need(ch.Token, "token"); p != "" {
			return p
		}
	case "wxpusher":
		if p := need(ch.Token, "token"); p != "" {
			return p
		}
		if p := need(ch.ChatID, "uid"); p != "" {
			return p
		}
	case "discord", "slack":
		if p := need(ch.URL, "webhook"); p != "" {
			return p
		}
	case "pushover":
		if p := need(ch.Token, "token"); p != "" {
			return p
		}
		if p := need(ch.ChatID, "user"); p != "" {
			return p
		}
	case "telegram", "bark", "serverchan", "ntfy", "custom":
		if p := need(ch.URL, "地址"); p != "" {
			return p
		}
	}
	return ""
}

// ---------------------------------------------------------------- 电源

var powerChecks = []selfTestCheck{
	{"电源", "后台防冻结", func(c *selfTestCtx) st {
		w := c.s.wake.Status()
		if !w.Available {
			return warnSt("拿不到 wakelock：息屏后定时/报时/采集会整段停摆")
		}
		if w.Held {
			return okSt("持有中 %ds：%s", w.HeldSec, w.Reason)
		}
		return skipSt("可用但当前没持有（热点关着就不占锁）")
	}},
	{"电源", "心跳健康", func(c *selfTestCtx) st {
		w := c.s.wake.Status()
		if w.FreezeCount > 0 {
			return warnSt("启动以来被冻过 %d 次，最长间隔 %ds", w.FreezeCount, w.MaxGapSec)
		}
		return okSt("没被冻结过，最近心跳 %ds 前", w.BeatAgeSec)
	}},
	{"电源", "CPU 限频", func(c *selfTestCtx) st {
		info := c.s.power.Info()
		rule := str(info["applied"])
		if rule == "" {
			return skipSt("没下发限频（当前全速）")
		}
		return okSt("档位 %s（%s）", rule, str(info["profile_name"]))
	}},
	{"电源", "省电策略", func(c *selfTestCtx) st {
		p := c.cfg.PowerCopy()
		if !p.Enabled {
			return skipSt("没开")
		}
		return okSt("%s，低于 %d%% 转省电，高于 %d%% 恢复，温度 %d℃ 上限", p.Profile, p.AutoSaverBelow, p.AutoRestoreAbove, p.TempLimitC)
	}},
	{"电源", "耗电诊断", func(c *selfTestCtx) st {
		// Diagnose 会跑 dumpsys batterystats（超时给了 40 秒），自检绝不能顺手触发它，
		// 否则点一下「开始自检」就卡住十几秒。只看已有报告。
		report := c.s.power.CachedDrain()
		if report == nil {
			return skipSt("还没跑过耗电诊断（在「手机」页有单独入口）")
		}
		return okSt("上次诊断：%s（%d 项嫌疑）", report.At, len(report.Items))
	}},
}

// ---------------------------------------------------------------- 开发者调试

var devChecks = []selfTestCheck{
	{"开发者调试", "开发者选项", func(c *selfTestCtx) st {
		d := c.s.dev.Status()
		return okSt("开发者=%s，USB 调试=%s，无线调试=%s", boolCN(boolv(d["developer"])), boolCN(boolv(d["usb"])), boolCN(boolv(d["wifi"])))
	}},
	{"开发者调试", "ADB 端口", func(c *selfTestCtx) st {
		d := c.s.dev.Status()
		active := str(d["port_active"])
		if active == "" {
			return warnSt("端口没开")
		}
		if c.mock {
			return okSt("%s（mock）", active)
		}
		adbd := strings.TrimSpace(runText("getprop init.svc.adbd", 2*time.Second))
		if adbd != "running" {
			return warnSt("adbd 没在跑（init.svc.adbd=%q）：无线调试连不上", adbd)
		}
		// Android 11 起 adb 走 TLS + mDNS，端口是随机的；service.adb.tcp.port
		// 只是"老式"那一套，5555 不监听是正常的，不能报错。
		if boolv(d["adb_secure"]) || active != "5555" {
			return okSt("adbd 在跑，走 TLS/mDNS 随机端口（%s 不监听属正常）", active)
		}
		out := runText("ss -ltn 2>/dev/null | grep ':"+active+" ' | head -n1", 2*time.Second)
		if strings.TrimSpace(out) == "" {
			return warnSt("adbd 在跑但 %s 没监听", active)
		}
		return okSt("%s 在听", active)
	}},
	{"开发者调试", "配置维持", func(c *selfTestCtx) st {
		d := c.cfg.DevCopy()
		if !d.Enabled {
			return skipSt("没开「自动维持」：重启后这些开关可能被系统关掉")
		}
		return okSt("启动后自动维持，端口 %d", d.Port)
	}},
}

func boolv(v any) bool {
	b, _ := v.(bool)
	return b
}

// ---------------------------------------------------------------- 服务与数据

var serviceChecks = []selfTestCheck{
	{"服务与数据", "运行时长", func(c *selfTestCtx) st {
		up := time.Since(c.s.startedAt)
		return okSt("%s，goroutine %d", durCN(up), runtime.NumGoroutine())
	}},
	{"服务与数据", "后台日志", func(c *selfTestCtx) st {
		p := filepath.Join(DataDir, "hotspotd.log")
		fi, err := os.Stat(p)
		if err != nil {
			return warnSt("还没有日志文件（进程刚起或没走 setupLog）：%v", err)
		}
		return okSt("%.0f KB", float64(fi.Size())/1024)
	}},
	{"服务与数据", "接入/离开记录", func(c *selfTestCtx) st {
		ev := c.s.events.Snapshot(5)
		return okSt("最近 %d 条", len(ev))
	}},
	{"服务与数据", "上次错误", func(c *selfTestCtx) st {
		c.s.errMu.Lock()
		last := c.s.lastError
		c.s.errMu.Unlock()
		if last != "" {
			return warnSt("%s", last)
		}
		return okSt("没有未清的错误")
	}},
	{"服务与数据", "自动更新", func(c *selfTestCtx) st {
		info := c.s.UpdateInfo()
		if str(info["url"]) == "" {
			return skipSt("没配下载地址")
		}
		return okSt("地址已配，sha256=%s", boolCN(str(info["sha256"]) != ""))
	}},
	{"服务与数据", "API Token", func(c *selfTestCtx) st {
		if c.cfg.APIToken() == "" {
			return skipSt("没开（只能用 cookie）")
		}
		return okSt("已开启（%d 位）", len(c.cfg.APIToken()))
	}},
	{"服务与数据", "备份文件", func(c *selfTestCtx) st {
		ents, err := os.ReadDir(DataDir)
		if err != nil {
			return warnSt("目录读不到")
		}
		var names []string
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), "hotspotd.") && strings.HasSuffix(e.Name(), ".bak") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		if len(names) == 0 {
			return skipSt("没有 .bak")
		}
		return okSt("最近一个 %s（共 %d 个）", names[len(names)-1], len(names))
	}},
}
