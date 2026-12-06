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
	// 启动先解锁：上一次进程可能被 kill -9，锁没来得及释放，
	// 不清掉的话手机会一直保持唤醒，一夜过去电量见底。
	if err := writeSuspendNode(wakeSysUnlock, wakeLockName); err != nil {
		h.available = false
		h.errText = "系统不支持 wakelock 节点：" + err.Error()
	} else {
		h.available = true
	}
	return h
}

func writeSuspendNode(path, name string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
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
		return
	}
	if err := writeSuspendNode(wakeSysLock, wakeLockName); err != nil {
		h.errText = err.Error()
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
		return
	}
	if err := writeSuspendNode(wakeSysUnlock, wakeLockName); err != nil {
		h.errText = err.Error()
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
	if h.watchdogPID > 0 && processAlive(h.watchdogPID) {
		h.watchdog = true
		return
	}
	pid := os.Getpid()
	owner := h.ownerPath()
	_ = os.WriteFile(owner, []byte(strconv.Itoa(pid)), 0o600)
	script := fmt.Sprintf(
		`while kill -0 %d 2>/dev/null; do sleep 20; done; `+
			`if [ "$(cat %s 2>/dev/null)" = "%d" ]; then echo %s > %s; rm -f %s; echo "%s" >> %s; fi`,
		pid, owner, pid, wakeLockName, wakeSysUnlock, owner,
		time.Now().Format("2006-01-02 15:04:05"), filepath.Join(h.dir, "wakelock.log"))
	// setsid 让它脱离当前会话：面板重启（pkill）时不会把看门狗一起带走。
	out := runCmd(fmt.Sprintf("setsid sh -c %s >/dev/null 2>&1 &", shellQuote(script)), 3*time.Second)
	if out.TimedOut {
		h.errText = "看门狗启动超时（锁仍然有效，只是进程被杀后可能残留）"
	}
	h.watchdog = true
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

func (h *WakeLockHub) dropOwner() {
	if p := h.ownerPath(); p != "" {
		_ = os.Remove(p)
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
