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

// 省电与性能：直接压 CPU 每个簇的上限频率。
//
// 为什么不切 governor 到 powersave：powersave 会把频率钉在最低，
// 热点转发是网络中断上下文里干的活，钉死后延迟会飙，客户端直接卡。
// 所以这里只动 scaling_max_freq——给每一档设一个上限，调频照旧交给 schedutil，
// 负载低时它自己就会降下来，负载高时最多能到我们给的天花板。
//
// 改之前先把原始值存成基线，随时可以一键还原；进程退出/模块卸载时也还原。

const (
	cpuBaselineFile = "cpu_baseline.json"
)

// cpuPolicy 是一个调频簇（一颗大核/一组小核共用一个 policy）。
type cpuPolicy struct {
	Dir       string   `json:"dir"`
	Cpus      string   `json:"cpus"`
	MaxFreq   uint64   `json:"max_freq"`
	MinFreq   uint64   `json:"min_freq"`
	CurFreq   uint64   `json:"cur_freq"`
	CeilFreq  uint64   `json:"ceil_freq"` // cpuinfo_max_freq，硬件上限
	Governor  string   `json:"governor"`
	Available []uint64 `json:"available"`
}

// cpuBaseline 是恢复用的原始值快照。
type cpuBaseline struct {
	At    string      `json:"at"`
	Saved []cpuPolicy `json:"saved"`
}

var (
	rePolicyDir = regexp.MustCompile(`^policy(\d+)$`)
)

// cpuPercent 是每个档位保留的上限百分比。
func cpuPercent(profile string) int {
	switch profile {
	case profilePerf:
		return 100
	case profileBalanced:
		return 88
	case profileSaver:
		return 62
	case profileUltra:
		return 42
	}
	return 100
}

func profileName(p string) string {
	switch p {
	case profilePerf:
		return "性能（满频）"
	case profileBalanced:
		return "均衡（88%）"
	case profileSaver:
		return "省电（62%）"
	case profileUltra:
		return "极省（42%）"
	}
	return p
}

func readUint(path string) uint64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	return v
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// listCPUPolicies 扫 /sys/devices/system/cpu/cpufreq/policy*。
func listCPUPolicies() []cpuPolicy {
	entries, err := os.ReadDir("/sys/devices/system/cpu/cpufreq")
	if err != nil {
		return nil
	}
	var out []cpuPolicy
	for _, e := range entries {
		if !rePolicyDir.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join("/sys/devices/system/cpu/cpufreq", e.Name())
		p := cpuPolicy{
			Dir:      dir,
			Cpus:     readTrim(filepath.Join(dir, "related_cpus")),
			MaxFreq:  readUint(filepath.Join(dir, "scaling_max_freq")),
			MinFreq:  readUint(filepath.Join(dir, "scaling_min_freq")),
			CurFreq:  readUint(filepath.Join(dir, "scaling_cur_freq")),
			CeilFreq: readUint(filepath.Join(dir, "cpuinfo_max_freq")),
			Governor: readTrim(filepath.Join(dir, "scaling_governor")),
		}
		if p.CeilFreq == 0 {
			p.CeilFreq = p.MaxFreq
		}
		for _, f := range strings.Fields(readTrim(filepath.Join(dir, "scaling_available_frequencies"))) {
			if v, err := strconv.ParseUint(f, 10, 64); err == nil {
				p.Available = append(p.Available, v)
			}
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dir < out[j].Dir })
	return out
}

// pickFreq 在可调频率表里挑一个不超过上限的最大值；表为空就按步长估。
func pickFreq(p cpuPolicy, ceil uint64) uint64 {
	if len(p.Available) == 0 {
		return ceil
	}
	var best uint64
	for _, f := range p.Available {
		if f <= ceil && f > best {
			best = f
		}
	}
	if best == 0 {
		best = p.Available[0]
	}
	return best
}

// writeUint 写 sysfs 数值节点。
func writeUint(path string, v uint64) error {
	return os.WriteFile(path, []byte(strconv.FormatUint(v, 10)), 0o644)
}

// PowerHub 管省电档位与耗电诊断。
type PowerHub struct {
	cfg     *Config
	dataDir string
	mock    bool
	now     func() time.Time
	exec    func(string, time.Duration) cmdResult

	mu          sync.Mutex
	applied     string
	err         string
	lastA       time.Time
	batteryAt   time.Time
	batteryLvl  int
	batteryTemp float64
	drainCache  *DrainReport
	drainAt     time.Time
	pkgUID      map[int]string
	pkgAt       time.Time
}

func NewPowerHub(cfg *Config, dataDir string, mock bool) *PowerHub {
	return &PowerHub{cfg: cfg, dataDir: dataDir, mock: mock, now: time.Now, exec: runCmd}
}

func (p *PowerHub) baselinePath() string { return filepath.Join(p.dataDir, cpuBaselineFile) }

func (p *PowerHub) readBaseline() *cpuBaseline {
	b, err := os.ReadFile(p.baselinePath())
	if err != nil {
		return nil
	}
	var v cpuBaseline
	if json.Unmarshal(b, &v) != nil {
		return nil
	}
	return &v
}

func (p *PowerHub) saveBaseline(pols []cpuPolicy) {
	if len(pols) == 0 {
		return
	}
	if old := p.readBaseline(); old != nil && len(old.Saved) > 0 {
		// 已经有基线就别覆盖，否则第二次应用会把"被压过的值"当原始值存下去
		return
	}
	v := cpuBaseline{At: p.now().Format("2006-01-02 15:04:05"), Saved: pols}
	b, _ := json.MarshalIndent(v, "", "  ")
	_ = os.MkdirAll(p.dataDir, 0o755)
	_ = os.WriteFile(p.baselinePath(), b, 0o644)
}

// Apply 把某个档位压上去（只改 scaling_max_freq）。
func (p *PowerHub) Apply(profile string) error {
	if profile != profilePerf && profile != profileBalanced && profile != profileSaver && profile != profileUltra {
		return fmt.Errorf("未知档位：%s", profile)
	}
	if p.mock {
		p.mu.Lock()
		p.applied = profile
		p.mu.Unlock()
		return nil
	}
	pols := listCPUPolicies()
	if len(pols) == 0 {
		return fmt.Errorf("找不到 cpufreq 节点，这台机器可能不支持调频")
	}
	p.saveBaseline(pols)

	pct := cpuPercent(profile)
	var errs []string
	for _, pol := range pols {
		ceil := pol.CeilFreq
		if ceil == 0 {
			continue
		}
		want := pickFreq(pol, uint64(float64(ceil)*float64(pct)/100))
		if want == 0 {
			continue
		}
		if err := writeUint(filepath.Join(pol.Dir, "scaling_max_freq"), want); err != nil {
			errs = append(errs, fmt.Sprintf("%s：%v", pol.Cpus, err))
		}
	}
	p.mu.Lock()
	p.applied = profile
	if len(errs) > 0 {
		p.err = strings.Join(errs, "; ")
	} else {
		p.err = ""
	}
	p.mu.Unlock()

	if len(errs) > 0 {
		return fmt.Errorf("部分簇写入失败：%s", strings.Join(errs, "; "))
	}
	_ = p.cfg.SetPowerProfile(profile)
	return nil
}

// Restore 把基线写回去。
func (p *PowerHub) Restore() error {
	if p.mock {
		p.mu.Lock()
		p.applied = ""
		p.mu.Unlock()
		return nil
	}
	base := p.readBaseline()
	if base == nil || len(base.Saved) == 0 {
		return fmt.Errorf("没有基线可还原（还没改过频率）")
	}
	var errs []string
	for _, s := range base.Saved {
		if s.Governor != "" {
			if err := os.WriteFile(filepath.Join(s.Dir, "scaling_governor"), []byte(s.Governor), 0o644); err != nil {
				errs = append(errs, fmt.Sprintf("%s governor：%v", s.Cpus, err))
			}
		}
		if s.MaxFreq > 0 {
			if err := writeUint(filepath.Join(s.Dir, "scaling_max_freq"), s.MaxFreq); err != nil {
				errs = append(errs, fmt.Sprintf("%s max：%v", s.Cpus, err))
			}
		}
		if s.MinFreq > 0 {
			if err := writeUint(filepath.Join(s.Dir, "scaling_min_freq"), s.MinFreq); err != nil {
				errs = append(errs, fmt.Sprintf("%s min：%v", s.Cpus, err))
			}
		}
	}
	p.mu.Lock()
	p.applied = ""
	p.err = ""
	p.mu.Unlock()
	_ = p.cfg.SetPowerProfile(profilePerf)
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// Tick 是自动省电：电量低了往省电档走，回血了再退回均衡，高温也压一档。
func (p *PowerHub) Tick(b PhoneBattery, hasClients bool) {
	pc := p.cfg.PowerCopy()
	if !pc.Enabled {
		return
	}
	target := pc.Profile
	if target == "" {
		target = profileBalanced
	}
	if pc.TempLimitC > 0 && b.TempC >= float64(pc.TempLimitC) {
		// 高温：至少压到省电，绝不给满频
		if target == profilePerf || target == profileBalanced {
			target = profileSaver
		}
	}
	if pc.AutoSaverBelow > 0 && b.Level >= 0 && b.Level <= pc.AutoSaverBelow {
		if target == profilePerf || target == profileBalanced {
			target = profileSaver
		}
	}
	if pc.KeepForClients && hasClients && target == profileUltra {
		target = profileSaver
	}
	p.mu.Lock()
	cur := p.applied
	last := p.lastA
	p.mu.Unlock()
	if cur == target {
		return
	}
	if p.now().Sub(last) < 20*time.Second {
		return
	}
	if err := p.Apply(target); err == nil {
		p.mu.Lock()
		p.lastA = p.now()
		p.mu.Unlock()
	}
}

// ---------------------------------------------------------------- 耗电诊断

// DrainItem 是一个耗电条目（某个 uid / 屏幕 / 待机 / 蜂窝待机）。
type DrainItem struct {
	Label   string  `json:"label"`
	Uid     int     `json:"uid"`
	Package string  `json:"package,omitempty"`
	Mah     float64 `json:"mah"`
	Share   float64 `json:"share"`
	Detail  string  `json:"detail"`
}

// DrainReport 是"到底什么在耗电"的结论。
type DrainReport struct {
	OK          bool        `json:"ok"`
	At          string      `json:"at"`
	Capacity    float64     `json:"capacity"`
	Computed    float64     `json:"computed"`
	ActualLow   float64     `json:"actual_low"`
	ActualHigh  float64     `json:"actual_high"`
	Unaccounted float64     `json:"unaccounted"`
	OffScreen   float64     `json:"off_screen"`
	OnScreen    float64     `json:"on_screen"`
	Doze        float64     `json:"doze"`
	Items       []DrainItem `json:"items"`
	Notes       []string    `json:"notes"`
	Wakefulness string      `json:"wakefulness"`
	Error       string      `json:"error,omitempty"`
}

var (
	rePowerCapacity = regexp.MustCompile(`Capacity:\s*([\d.]+),\s*Computed drain:\s*([\d.]+),\s*actual drain:\s*([\d.]+)-([\d.]+)`)
	reDrainItem     = regexp.MustCompile(`^\s*(Uid (0|1000|2000|u0a\d+|10\d\d|u0a\d+)|Screen|Idle|Cell standby|Wifi|Bluetooth|Ambient Display|Camera|Flashlight|Phone|Radio|Sensor|Wifi Scan):?\s*([\d.]+)\s*(?:\(([^)]*)\))?`)
	reDrainLine     = regexp.MustCompile(`^\s+(Uid (?:\d+|u0a\d+)|Screen|Idle|Cell standby|Wifi|Bluetooth|Camera|Flashlight|Sensor):\s+([\d.]+)(?:\s+\(([^)]*)\))?`)
	reKV            = regexp.MustCompile(`(\w+)=([\d.]+)`)
	reDischarge     = regexp.MustCompile(`Amount discharged while screen (on|off|doze):\s*(\d+)`)
)

// parseDrain 解析 dumpsys batterystats 里的 "Estimated power use (mAh)" 段。
func parseDrain(text string) *DrainReport {
	r := &DrainReport{OK: false, At: ""}
	if strings.TrimSpace(text) == "" {
		r.Error = "没有读到 batterystats"
		return r
	}
	lines := strings.Split(text, "\n")
	inBlock := false
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "Estimated power use (mAh)") {
			inBlock = true
			continue
		}
		if inBlock {
			if t == "" {
				break
			}
			if m := rePowerCapacity.FindStringSubmatch(t); m != nil {
				r.Capacity, _ = strconv.ParseFloat(m[1], 64)
				r.Computed, _ = strconv.ParseFloat(m[2], 64)
				r.ActualLow, _ = strconv.ParseFloat(m[3], 64)
				r.ActualHigh, _ = strconv.ParseFloat(m[4], 64)
				continue
			}
			if strings.HasPrefix(t, "Unaccounted:") {
				f := strings.Fields(t)
				if len(f) >= 2 {
					r.Unaccounted, _ = strconv.ParseFloat(f[1], 64)
				}
				continue
			}
			// 注意用原始行匹配：reDrainLine 要求行首有缩进，t 已经被 TrimSpace 了
			m := reDrainLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			mah, _ := strconv.ParseFloat(m[2], 64)
			item := DrainItem{Label: m[1], Mah: mah, Detail: strings.TrimSpace(m[3])}
			if strings.HasPrefix(m[1], "Uid ") {
				id := strings.TrimPrefix(m[1], "Uid ")
				if strings.HasPrefix(id, "u0a") {
					v, _ := strconv.Atoi(strings.TrimPrefix(id, "u0a"))
					item.Uid = 10000 + v
				} else {
					item.Uid, _ = strconv.Atoi(id)
				}
			}
			r.Items = append(r.Items, item)
		}
	}
	for _, line := range lines {
		if m := reDischarge.FindStringSubmatch(line); m != nil {
			v, _ := strconv.ParseFloat(m[2], 64)
			switch m[1] {
			case "on":
				r.OnScreen = v
			case "off":
				r.OffScreen = v
			case "doze":
				r.Doze = v
			}
		}
	}
	if len(r.Items) == 0 {
		r.Error = "batterystats 里没有耗电估算段（这台机器可能没开电量统计）"
		return r
	}
	r.OK = true
	return r
}

// analyzeDrain 给原始数字配人话结论。
func analyzeDrain(r *DrainReport, pkgs map[int]string) {
	if r == nil || !r.OK {
		return
	}
	// 归属：uid → 包名。
	// 这里只动 "Uid xx" 开头的行：Screen / Idle / Cell standby 的 Uid 字段都是 0，
	// 之前不加判断就统一改名，结果屏幕上那两行全变成了"Uid 0（root / 热点转发）"，
	// 111 mAh 的屏幕耗电被算到热点头上，笔记里的"屏幕偏高"也再不会触发。
	for i := range r.Items {
		it := &r.Items[i]
		if !strings.HasPrefix(it.Label, "Uid ") {
			continue
		}
		if it.Uid == 0 {
			it.Label = "Uid 0（root / 热点转发）"
			continue
		}
		// 只有应用 uid（>=10000）才谈得上"哪个包"，系统 uid 下挂着几十个应用，
		// pm list packages -U 随便命中一个就是误导。
		if name, ok := pkgs[it.Uid]; ok && it.Uid >= 10000 {
			it.Package = name
		}
		if name, ok := systemUIDName[it.Uid]; ok {
			it.Label = fmt.Sprintf("%s（%s）", name, it.Label)
		}
	}
	total := r.Computed
	if total <= 0 {
		total = 1
	}
	for i := range r.Items {
		r.Items[i].Share = r.Items[i].Mah / total * 100
	}
	sort.Slice(r.Items, func(i, j int) bool { return r.Items[i].Mah > r.Items[j].Mah })

	// 只留前 8 条，其余挤成一条，面板别太长
	if len(r.Items) > 8 {
		rest := 0.0
		for _, it := range r.Items[8:] {
			rest += it.Mah
		}
		r.Items = append(r.Items[:8], DrainItem{Label: fmt.Sprintf("其余 %d 项", len(r.Items)-8), Mah: rest, Share: rest / total * 100})
	}

	top := r.Items[0]
	r.Notes = append(r.Notes, fmt.Sprintf("按系统估算，统计周期内共耗 %.0f mAh；电池实测放出 %.0f~%.0f mAh。", r.Computed, r.ActualLow, r.ActualHigh))
	// 实放数比电池容量大一大截，说明这份统计跨了好几次充电（batterystats 的放电计数是累加的）。
	// 这时候"7740~8820 mAh"这种数字会把人看懵，得说清只能信占比。
	if r.Capacity > 0 && r.ActualHigh > r.Capacity*1.5 {
		r.Notes = append(r.Notes, fmt.Sprintf("这台电池标称 %.0f mAh，实测放出却记到 %.0f mAh——统计跨了多次充电，绝对数别当真，只看各项占比和排名。", r.Capacity, r.ActualHigh))
	}
	if r.Unaccounted > 0 {
		r.Notes = append(r.Notes, fmt.Sprintf("有 %.0f mAh（%.0f%%）系统无法归因，这部分通常是基带、屏幕背光与计量误差。", r.Unaccounted, r.Unaccounted/(r.ActualHigh+1)*100))
	}
	if top.Uid == 0 && top.Share > 20 {
		r.Notes = append(r.Notes, fmt.Sprintf("最大头是 Uid 0（%.0f mAh，%.0f%%），其中 wifi/radio 占大部分——这就是热点在给别的设备转发流量。**这就是热点本身的开销**，不是故障；想省就缩短热点时间或用「定时/围栏」场景自动关。", top.Mah, top.Share))
	}
	for _, it := range r.Items {
		switch it.Label {
		case "Screen":
			if it.Share > 15 {
				r.Notes = append(r.Notes, fmt.Sprintf("屏幕 %.0f mAh（%.0f%%），亮度或亮屏时长是第二大头。", it.Mah, it.Share))
			}
		case "Cell standby":
			if it.Share > 10 {
				r.Notes = append(r.Notes, fmt.Sprintf("蜂窝待机 %.0f mAh——信号弱的地方基带会一直加大发射功率，弱信号区待机会明显费电。", it.Mah))
			}
		case "Idle":
			if it.Share > 10 {
				r.Notes = append(r.Notes, fmt.Sprintf("待机 %.0f mAh 偏高，说明有东西在频繁唤醒（往下看 Uid 里的 wake 列）。", it.Mah))
			}
		}
	}
	if r.OffScreen > r.OnScreen && r.OffScreen > 20 {
		r.Notes = append(r.Notes, fmt.Sprintf("息屏期间放了 %.0f mAh，比亮屏的 %.0f 还多——典型的待机漏电，重点查后台唤醒与定位。", r.OffScreen, r.OnScreen))
	}
	// 找出 wake 占比最高的一条，单独点名
	var wakeTop *DrainItem
	wakeMax := 0.0
	for i := range r.Items {
		for _, kv := range reKV.FindAllStringSubmatch(r.Items[i].Detail, -1) {
			if kv[1] == "wake" {
				v, _ := strconv.ParseFloat(kv[2], 64)
				if v > wakeMax {
					wakeMax = v
					wakeTop = &r.Items[i]
				}
			}
		}
	}
	if wakeTop != nil && wakeMax > 3 {
		name := wakeTop.Package
		if name == "" {
			name = wakeTop.Label
		}
		r.Notes = append(r.Notes, fmt.Sprintf("唤醒锁最多的是 %s（wake=%.1f mAh），它在后台一直把 CPU 拽醒。", name, wakeMax))
	}
}

// kvs 把 " cpu=210 wake=65.9 radio=255 " 拆成 map，面板上按需显示。
func kvs(detail string) map[string]float64 {
	out := map[string]float64{}
	for _, m := range reKV.FindAllStringSubmatch(detail, -1) {
		v, _ := strconv.ParseFloat(m[2], 64)
		out[m[1]] = v
	}
	return out
}

// readPkgUID 用 pm list packages -U 建 uid→包名 映射（缓存 10 分钟）。
func (p *PowerHub) readPkgUID() map[int]string {
	now := p.now()
	p.mu.Lock()
	if !p.pkgAt.IsZero() && now.Sub(p.pkgAt) < 10*time.Minute && p.pkgUID != nil {
		m := p.pkgUID
		p.mu.Unlock()
		return m
	}
	p.mu.Unlock()

	m := map[int]string{}
	if !p.mock {
		out := p.exec("pm list packages -U 2>/dev/null", 20*time.Second).Text()
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "package:") {
				continue
			}
			fields := strings.Fields(line)
			name := strings.TrimPrefix(fields[0], "package:")
			for _, f := range fields[1:] {
				if strings.HasPrefix(f, "uid:") {
					if id, err := strconv.Atoi(strings.TrimPrefix(f, "uid:")); err == nil {
						m[id] = name
					}
				}
			}
		}
	}
	p.mu.Lock()
	p.pkgUID, p.pkgAt = m, now
	p.mu.Unlock()
	return m
}

// Diagnose 读一次 batterystats 并给出结论（缓存 2 分钟）。
// CachedDrain 只返回已经跑过的诊断报告，绝不触发 dumpsys batterystats。
// 自检 / 首页摘要用它：Diagnose(false) 的缓存只有 2 分钟，过期就会真的重跑一遍
// （超时给了 40 秒），放在自检里会莫名其妙卡十几秒。
func (p *PowerHub) CachedDrain() *DrainReport {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.drainCache
}

func (p *PowerHub) Diagnose(force bool) *DrainReport {
	now := p.now()
	p.mu.Lock()
	if !force && p.drainCache != nil && now.Sub(p.drainAt) < 2*time.Minute {
		r := p.drainCache
		p.mu.Unlock()
		return r
	}
	p.mu.Unlock()

	var r *DrainReport
	if p.mock {
		r = mockDrain()
	} else {
		out := p.exec("dumpsys batterystats 2>/dev/null", 40*time.Second).Text()
		r = parseDrain(out)
		wake := p.exec("dumpsys power 2>/dev/null | grep -E 'mWakefulness=' | head -2", 8*time.Second).Text()
		if v := strings.TrimSpace(strings.TrimPrefix(firstLineWith(wake, "mWakefulness="), "mWakefulness=")); v != "" {
			r.Wakefulness = v
		}
	}
	analyzeDrain(r, p.readPkgUID())
	r.At = now.Format("2006-01-02 15:04:05")

	p.mu.Lock()
	p.drainCache, p.drainAt = r, now
	p.mu.Unlock()
	return r
}

func mockDrain() *DrainReport {
	return &DrainReport{
		OK:          true,
		Capacity:    4500,
		Computed:    880,
		ActualLow:   1200,
		ActualHigh:  1400,
		Unaccounted: 320,
		OffScreen:   210,
		OnScreen:    95,
		Items: []DrainItem{
			{Label: "Uid 0（root / 热点转发）", Uid: 0, Mah: 420, Detail: "cpu=120 wake=40 radio=180 wifi=80"},
			{Label: "Screen", Mah: 95, Detail: ""},
			{Label: "Idle", Mah: 60, Detail: ""},
			{Label: "Uid 1000", Uid: 1000, Mah: 55, Detail: "cpu=50 wake=5"},
			{Label: "Cell standby", Mah: 40, Detail: "radio=40"},
		},
		Wakefulness: "Awake",
	}
}

// Info 给面板的性能状态。
func (p *PowerHub) Info() map[string]any {
	pc := p.cfg.PowerCopy()
	pols := listCPUPolicies()
	if p.mock {
		pols = []cpuPolicy{
			{Dir: "mock/policy0", Cpus: "0 1 2 3", MaxFreq: 1804800, MinFreq: 691200, CurFreq: 691200, CeilFreq: 1804800, Governor: "schedutil"},
			{Dir: "mock/policy4", Cpus: "4 5 6", MaxFreq: 2419200, MinFreq: 710400, CurFreq: 1113600, CeilFreq: 2841600, Governor: "schedutil"},
			{Dir: "mock/policy7", Cpus: "7", MaxFreq: 2841600, MinFreq: 844800, CurFreq: 2841600, CeilFreq: 2841600, Governor: "schedutil"},
		}
	}
	p.mu.Lock()
	applied, perr := p.applied, p.err
	p.mu.Unlock()

	// mock 下把上限按档位算出来，否则面板永远显示 100%，看不出切档有没有生效
	if p.mock {
		pct := cpuPercent(applied)
		if applied == "" {
			pct = 100
		}
		for i := range pols {
			if pct >= 100 {
				pols[i].MaxFreq = pols[i].CeilFreq
			} else {
				pols[i].MaxFreq = pols[i].CeilFreq / 100 * uint64(pct)
			}
		}
	}

	base := p.readBaseline()
	rows := make([]map[string]any, 0, len(pols))
	for _, x := range pols {
		pct := 0.0
		if x.CeilFreq > 0 && x.MaxFreq > 0 {
			pct = float64(x.MaxFreq) / float64(x.CeilFreq) * 100
		}
		rows = append(rows, map[string]any{
			"cpus":     x.Cpus,
			"max_mhz":  x.MaxFreq / 1000,
			"cur_mhz":  x.CurFreq / 1000,
			"ceil_mhz": x.CeilFreq / 1000,
			"min_mhz":  x.MinFreq / 1000,
			"governor": x.Governor,
			"percent":  int(pct),
		})
	}
	out := map[string]any{
		"config":       pc,
		"policies":     rows,
		"applied":      applied,
		"error":        perr,
		"baseline":     base != nil,
		"profile_name": profileName(applied),
	}
	if base != nil {
		out["baseline_at"] = base.At
	}
	return out
}

// systemUIDName 是一些"没有独立包名"的系统 uid。
// 这些 uid 下往往挂着十几个系统应用（uid 1000 底下能查出几十条），
// 按 pm list packages -U 反查会随便命中一个，比如把系统耗电标成
// com.fingerprints.fingerprintsensortest，纯属误导，这里直接给固定名字。
var systemUIDName = map[int]string{
	1000: "Android 系统",
	1001: "无线电（radio）",
	1002: "蓝牙",
	1010: "WiFi",
	1013: "媒体服务器",
	1021: "gps",
	1027: "NFC",
	1041: "音频服务",
	1047: "网络栈",
	1067: "wificond",
	1073: "DnsResolver",
	2000: "adb shell（面板自己）",
	9999: "未分配 uid",
}
