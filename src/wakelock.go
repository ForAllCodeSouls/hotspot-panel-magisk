package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 后台为什么会被冻住
//
// 手机息屏之后内核会进 suspend，除了 alarmtimer 之外所有定时器都停表。
// hotspotd 是 root 起的普通进程，没有任何 app 的待机白名单，于是 5 秒一轮的
// 采集、15 秒一轮的场景、整点报时全部跟着一起停——真机日志里出现过
// 「视频节拍 3 批 / 墙钟 1947 秒」，也就是整整 32 分钟没跑过一轮。
//
// 修法就是持有一个 partial wakelock：只挡 suspend，不点亮屏幕、不阻止 CPU 降频，
// 代价是待机功耗会上升一点（WiFi 本来就一直开着，实测增量很小）。
//
// 安卓的 PowerManagerService 自己也是往 /sys/power/wake_lock 里写名字来挡 suspend 的，
// 所以 root 直接写这个节点就行，不用 dex、不用 app_process。
// 风险是「写进去的锁不会随进程退出自动消失」——进程被 kill -9 后锁还留着，
// 手机会一直睡不着，一夜掉一半电。所以这里做了两道保险：
//  1. 进程启动时先无条件解锁一次，清掉上一次崩溃留下的残留；
//  2. 可选的外部看门狗：acquire 时拉起一个脱离的 sh，盯着本进程 PID，
//     进程一没就解锁；同时用 owner 文件避免「重启后旧看门狗把新锁解掉」。
const (
	wakeLockName  = "hotspotd"
	wakeSysLock   = "/sys/power/wake_lock"
	wakeSysUnlock = "/sys/power/wake_unlock"

	wakeModeHotspot = "hotspot" // 热点开着就持有（默认）
	wakeModeClients = "clients" // 热点开着且有设备在线才持有
	wakeModeAlways  = "always"  // 一直持有（定时开关热点在热点关着时也要准点）
)

// WakeLockCfg 是面板上的「后台防冻结」配置。
type WakeLockCfg struct {
	Enabled  bool   `json:"enabled"`
	Mode     string `json:"mode"`
	Guard    bool   `json:"guard"`
	MinLevel int    `json:"min_level"`
}

func normalizeWakeMode(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case wakeModeClients:
		return wakeModeClients
	case wakeModeAlways:
		return wakeModeAlways
	default:
		return wakeModeHotspot
	}
}

func normalizeWakeCfg(w WakeLockCfg) WakeLockCfg {
	w.Mode = normalizeWakeMode(w.Mode)
	if w.MinLevel < 0 || w.MinLevel > 60 {
		w.MinLevel = 10
	}
	return w
}

func wakeModeName(m string) string {
	switch m {
	case wakeModeClients:
		return "有设备在线才持有"
	case wakeModeAlways:
		return "一直持有"
	default:
		return "热点开着就持有"
	}
}

// WakeLockStatus 是给面板看的当前状态。
type WakeLockStatus struct {
	Available bool   `json:"available"`
	Held      bool   `json:"held"`
	Since     int64  `json:"since"`
	HeldSec   int64  `json:"held_sec"`
	Reason    string `json:"reason"`
	Watchdog  bool   `json:"watchdog"`
	Error     string `json:"error"`
	Mock      bool   `json:"mock"`

	// 冻结证据：本进程启动以来心跳间隔的统计。
	// 有 wakelock 时这些数字应该一直是 0，一旦不是，就说明锁没兜住。
	BeatAgeSec  int64 `json:"beat_age_s"`
	FreezeCount int   `json:"freeze_count"`
	FreezeSec   int64 `json:"freeze_sec"`
	MaxGapSec   int64 `json:"max_gap_sec"`
}

type WakeLockHub struct {
	mu        sync.Mutex
	dir       string
	mock      bool
	available bool
	held      bool
	since     time.Time
	reason    string
	errText   string
	watchdog  bool

	watchdogPID int

	lastBeat    time.Time
	freezeCount int
	freezeSec   int64
	maxGapSec   int64
}

func NewWakeLockHub(dir string, mock bool) *WakeLockHub {
	h := &WakeLockHub{dir: dir, mock: mock, lastBeat: time.Now()}
	if mock {
		h.available = true
		return h
	}
	// 能不能用，只看这个节点在不在、读不读得到。
	// 早先的写法是「写一次 wake_unlock，写成功才算支持」，真机上直接误判成不支持：
	// 这颗内核对 wake_unlock 写一个当前并没被持有的名字会返回 EINVAL
	// （实测：`echo nosuch > /sys/power/wake_unlock` → Invalid argument，
	//  而 `echo hotspotd >` 在 hotspotd 真的持锁时返回 0），
	// 于是「启动先无条件解锁」这一步在正常重启时必然失败。
	if _, err := os.ReadFile(wakeSysLock); err != nil {
		h.available = false
		h.errText = "读不到 " + wakeSysLock + "：" + err.Error()
		return h
	}
	h.available = true
	// 上一次进程可能被 kill -9，锁没来得及释放，不清掉手机会一直睡不着。
	// 必须先确认节点里真有我们的名字，再去解。
	if wakeNodeHolds(wakeLockName) {
		if err := writeSuspendNode(wakeSysUnlock, wakeLockName); err != nil {
			h.errText = "清理残留锁失败：" + err.Error()
		}
	}
	return h
}

// wakeNodeHolds 读 /sys/power/wake_lock，判断某个名字当前是否真的被持有。
// 内核返回的是空格分隔的锁名列表。
func wakeNodeHolds(name string) bool {
	b, err := os.ReadFile(wakeSysLock)
	if err != nil {
		return false
	}
	for _, f := range strings.Fields(string(b)) {
		if f == name {
			return true
		}
	}
	return false
}

func writeSuspendNode(path, name string) error {
	// 这两个节点是追加式写的：写一次多一条，不是覆盖。
	// 所以用 O_APPEND，别带 O_TRUNC（sysfs 上的截断没意义，个别内核还会因此报 EINVAL）。
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(name + "\n")
	return err
}

// Beat 每轮轮询打一次心跳。间隔超过 90 秒就说明进程在这段时间里被系统冻住了，
// 记下来当证据显示在面板上——用户问"为什么报时没响"，先看这个数字。
func (h *WakeLockHub) Beat(now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.lastBeat.IsZero() {
		gap := int64(now.Sub(h.lastBeat).Seconds())
		// 60 秒以内算正常抖动（ticker 有延迟、单轮 dumpsys 慢），
		// 超过 90 秒才认定被冻结，避免把一次慢查询记成冻结。
		if gap >= 90 {
			h.freezeCount++
			h.freezeSec += gap
			if gap > h.maxGapSec {
				h.maxGapSec = gap
			}
		}
	}
	h.lastBeat = now
}

// Acquire 抢锁。name 写进 sysfs 之后就一直有效，直到写进 wake_unlock。
func (h *WakeLockHub) Acquire(reason string, guard bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.mock {
		if !h.held {
			h.since, h.held, h.reason = time.Now(), true, reason
		}
		return
	}
	if !h.available {
		return
	}
	if h.held {
		if reason != "" {
			h.reason = reason
		}
		// 已经持锁时补开守护：面板上把「进程被杀自动解锁」打开、或从关掉守护
		// 的状态切回来时走这里，否则要等到下一次重新拿锁才会拉起看门狗。
		if guard && !h.watchdog {
			h.startWatchdogLocked()
		}
		return
	}
	if err := writeSuspendNode(wakeSysLock, wakeLockName); err != nil {
		h.errText = err.Error()
		return
	}
	// 回读校验：写返回成功不等于真的生效（比如 SELinux 悄悄拦掉、或内核限流），
	// 节点里没出现名字就当没拿到锁，面板上能立刻看出来。
	if !wakeNodeHolds(wakeLockName) {
		h.errText = "写入 wake_lock 后回读不到 " + wakeLockName
		return
	}
	h.errText = ""
	h.held, h.since, h.reason = true, time.Now(), reason
	if guard {
		h.startWatchdogLocked()
	}
}

// Release 放锁。reason 记下来，面板上显示"为什么现在没锁"。
func (h *WakeLockHub) Release(reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if reason != "" {
		h.reason = reason
	}
	if h.mock {
		h.held, h.watchdog = false, false
		return
	}
	if !h.held {
		// 状态和内核可能对不上（刚重启、或别处动过节点），真有残留就顺手清掉。
		if wakeNodeHolds(wakeLockName) {
			_ = writeSuspendNode(wakeSysUnlock, wakeLockName)
		}
		return
	}
	if err := writeSuspendNode(wakeSysUnlock, wakeLockName); err != nil {
		// 对没被持有的名字解锁，这颗内核会返回 EINVAL，属于“本来就没锁”，不算错误。
		if wakeNodeHolds(wakeLockName) {
			h.errText = err.Error()
		} else {
			h.errText = ""
		}
	}
	h.held, h.watchdog = false, false
	h.watchdogPID = 0
	h.dropOwner()
}

// Tick 每轮场景循环调用一次：按配置和当前状态决定该不该持有。
func (h *WakeLockHub) Tick(cfg *Config, hotspotOn bool, clients, level int, now time.Time) {
	h.Beat(now)
	w := normalizeWakeCfg(cfg.WakeCopy())
	if !w.Enabled {
		h.Release("面板关掉了后台防冻结")
		return
	}
	if !h.available {
		h.Release(h.errText)
		return
	}
	want, reason := false, ""
	switch w.Mode {
	case wakeModeAlways:
		want, reason = true, "常驻（定时任务在热点关着时也要准点）"
	case wakeModeClients:
		switch {
		case hotspotOn && clients > 0:
			want, reason = true, fmt.Sprintf("热点开着，%d 台设备在线", clients)
		case hotspotOn:
			reason = "热点开着但没有设备在线，先放锁省电"
		default:
			reason = "热点关着"
		}
	default:
		if hotspotOn {
			want, reason = true, "热点开着"
		} else if at, name, ok := ruleFlipSoon(now, cfg.SceneCopy(), 10*time.Minute); ok {
			// 热点关着，但马上就有定时规则要动作。
			// 不撑住的话内核一进 suspend，定时器全停，早上该开热点的那一下永远不会发生。
			want, reason = true, fmt.Sprintf("定时规则「%s」%s 要触发，先撑着别睡", name, at.Format("15:04"))
		} else {
			reason = "热点关着"
		}
	}
	// 保命线：电量太低时不再硬撑，宁可让定时任务晚点也要留住电量。
	if w.MinLevel > 0 && level > 0 && level <= w.MinLevel {
		want = false
		reason = fmt.Sprintf("电量 %d%% ≤ 保命线 %d%%，已放锁", level, w.MinLevel)
	}
	if want {
		h.Acquire(reason, w.Guard)
	} else {
		h.Release(reason)
	}
}

// Status 给 /api/state 和 /api/wakelock 用。
func (h *WakeLockHub) Status() WakeLockStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := WakeLockStatus{
		Available:   h.available,
		Held:        h.held,
		Reason:      h.reason,
		Watchdog:    h.watchdog,
		Error:       h.errText,
		Mock:        h.mock,
		FreezeCount: h.freezeCount,
		FreezeSec:   h.freezeSec,
		MaxGapSec:   h.maxGapSec,
	}
	if h.held {
		st.Since = h.since.Unix()
		st.HeldSec = int64(time.Since(h.since).Seconds())
	}
	if !h.lastBeat.IsZero() {
		st.BeatAgeSec = int64(time.Since(h.lastBeat).Seconds())
	}
	return st
}

// startWatchdogLocked 拉起脱离的看门狗进程，盯着本进程 PID。
//
// 只拉一个：watchdogPID 指向的那个还活着就不再拉新的，否则每轮 acquire 都
// 多一个 sh 进程。活着但已经在等别的 PID 也没关系——看门狗认 owner 文件，
// 只有 owner 里还是它盯的那个 PID 时才会真的解锁。
func (h *WakeLockHub) startWatchdogLocked() {
	if h.dir == "" || h.mock {
		return
	}
	pid := os.Getpid()
	owner := h.ownerPath()
	// 复用已在跑的看门狗。
	//
	// 早先只在内存里记一个 watchdog 标志、never 记 PID，于是每次「放锁→再持锁」
	// 都会多拉一个 sh 循环；真机上跑了两小时就攒了三个。改成让脚本把自己的
	// PID 写进 wake.pid，靠「PID 活着 + owner 仍指向本进程」判断能不能复用。
	//
	// 判据只看 wake.pid 里那个 PID 还活不活，不看 owner：放锁时 owner 会被写成 "0"（上保险），
	// 如果这时候拿 owner 当判据，就会认不出自己是同一个看门狗、再拉一个，来回抖几次又攒一堆。
	// 复用的时候把 owner 重新写回本进程 PID，等于重新上膛。
	if wp := readPIDFile(h.pidPath()); wp > 0 && processAlive(wp) {
		_ = os.WriteFile(owner, []byte(strconv.Itoa(pid)), 0o600)
		h.watchdogPID, h.watchdog = wp, true
		return
	}
	if err := os.WriteFile(owner, []byte(strconv.Itoa(pid)), 0o600); err != nil {
		h.errText = "看门狗写不了 owner 文件：" + err.Error()
		return
	}
	_ = os.Remove(h.pidPath())
	logPath := filepath.Join(h.dir, "wakelock.log")
	script := fmt.Sprintf(
		`echo $$ > %s; while kill -0 %d 2>/dev/null; do sleep 20; done; `+
			`if [ "$(cat %s 2>/dev/null)" = "%d" ]; then echo %s > %s; echo 0 > %s; `+
			`echo "$(date '+%%Y-%%m-%%d %%H:%%M:%%S') 看门狗解锁：进程 %d 已消失，已清掉残留锁" >> %s; fi`,
		h.pidPath(), pid, owner, pid, wakeLockName, wakeSysUnlock, owner, pid, logPath)
	// setsid 让它脱离当前会话：面板重启（pkill）时不会把看门狗一起带走。
	out := runCmd(fmt.Sprintf("setsid sh -c %s >/dev/null 2>&1 &", shellQuote(script)), 3*time.Second)
	if out.TimedOut {
		h.errText = "看门狗启动超时（锁仍然有效，只是进程被杀后可能残留）"
	}
	// 等脚本把 $$ 落到 wake.pid，最多 1.5 秒。
	for i := 0; i < 15; i++ {
		if wp := readPIDFile(h.pidPath()); wp > 0 {
			h.watchdogPID = wp
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.watchdog = true
}

func (h *WakeLockHub) pidPath() string {
	if h.dir == "" {
		return ""
	}
	return filepath.Join(h.dir, "wake.pid")
}

func readPIDFile(path string) int {
	if path == "" {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(readTextFile(path)))
	if err != nil {
		return 0
	}
	return n
}

func readTextFile(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}

func (h *WakeLockHub) ownerPath() string {
	if h.dir == "" {
		return ""
	}
	return filepath.Join(h.dir, "wake.owner")
}

// dropOwner 放锁时给看门狗「上保险」：把 owner 写成 0 而不是删掉。
//
// 判据是 owner == 本进程 PID，写 0 之后看门狗即使醒来也不会去解锁；
// 而删掉文件会让「复用同一个看门狗」的判断失效，反复放锁/持锁就会堆出一串 sh 进程。
func (h *WakeLockHub) dropOwner() {
	if p := h.ownerPath(); p != "" {
		_ = os.WriteFile(p, []byte("0"), 0o600)
	}
}

// applyWake 供 API 保存配置后立刻生效（不用等下一轮 15 秒的场景 tick）。
func (s *Service) applyWake(cfg *Config) WakeLockStatus {
	if s.wake == nil {
		return WakeLockStatus{}
	}
	level := 0
	if s.phone != nil {
		level = s.phone.LastBattery().Level
	}
	clients := 0
	if s.col != nil {
		clients = len(s.currentClients())
	}
	s.wake.Tick(cfg, s.HotspotActive(), clients, level, time.Now())
	return s.wake.Status()
}

// WakePayload 把配置和实时状态合成一份给面板。
func (s *Service) WakePayload() map[string]any {
	if s.wake == nil {
		return map[string]any{"ok": false, "available": false}
	}
	w := normalizeWakeCfg(s.cfg.WakeCopy())
	st := s.wake.Status()
	heldName := ""
	if st.Held {
		heldName = time.Unix(st.Since, 0).Format("15:04:05")
	}
	return map[string]any{
		"ok":           true,
		"available":    st.Available,
		"held":         st.Held,
		"since":        st.Since,
		"held_since":   heldName,
		"held_sec":     st.HeldSec,
		"reason":       st.Reason,
		"watchdog":     st.Watchdog,
		"error":        st.Error,
		"mock":         st.Mock,
		"beat_age_s":   st.BeatAgeSec,
		"freeze_count": st.FreezeCount,
		"freeze_sec":   st.FreezeSec,
		"max_gap_sec":  st.MaxGapSec,
		"config": map[string]any{
			"enabled":   w.Enabled,
			"mode":      w.Mode,
			"mode_name": wakeModeName(w.Mode),
			"guard":     w.Guard,
			"min_level": w.MinLevel,
		},
	}
}

// ruleFlipSoon 找出「多久之后会有某条定时规则的状态发生变化」。
//
// 只在热点关着的时候问一次：这时候唯一还值得挡 suspend 的理由，就是再过几分钟
// 有条定时规则要把热点开回来。热点开着时不需要它。
func ruleFlipSoon(now time.Time, sc SceneConfig, within time.Duration) (time.Time, string, bool) {
	if within <= 0 {
		return time.Time{}, "", false
	}
	steps := int(within / time.Minute)
	if steps <= 0 {
		steps = 1
	}
	var best time.Time
	bestName := ""
	for _, r := range sc.Schedules {
		if !r.isEnabled() {
			continue
		}
		cur := ruleActive(r, now)
		for i := 1; i <= steps; i++ {
			t := now.Add(time.Duration(i) * time.Minute)
			if ruleActive(r, t) == cur {
				continue
			}
			if best.IsZero() || t.Before(best) {
				best = t
				bestName = r.Name
				if bestName == "" {
					bestName = r.From + "–" + r.To
				}
			}
			break
		}
	}
	if best.IsZero() {
		return time.Time{}, "", false
	}
	return best, bestName, true
}
