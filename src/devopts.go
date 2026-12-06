package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 开发者与调试开关
//
// 这几项都是 settings global 里的值（不是 build.prop），写下去立即生效、
// 重启后仍在，所以不需要动系统分区：
//
//	development_settings_enabled → 设置里的「开发者选项」总开关
//	adb_enabled                  → USB 调试
//	adb_wifi_enabled             → 无线调试（Android 11 的配对式 adb over WiFi）
//
// 老式的 "adb tcpip 5555" 走的是 service.adb.tcp.port 属性，改它必须重启 adbd
// 才生效，而重启 adbd 会把自己这条 adb 连接也断掉——所以单独做成一个按钮，
// 并且用脱离会话的 sh 延迟执行，避免把正在读返回值的管道一起带走。
const (
	devSetDeveloper = "development_settings_enabled"
	devSetUSB       = "adb_enabled"
	devSetWiFi      = "adb_wifi_enabled"

	devDefaultPort = 5555
)

// DevCfg 是面板上的「开发者与调试」配置。
type DevCfg struct {
	Enabled   bool `json:"enabled"`   // 面板启动时自动维持下面的开关
	Developer bool `json:"developer"` // 开发者选项
	USB       bool `json:"usb"`       // USB 调试
	Wireless  bool `json:"wifi"`      // 无线调试
	Port      int  `json:"port"`      // 老式 adb tcp 端口，0 = 不接管
}

func normalizeDevCfg(d DevCfg) DevCfg {
	if d.Port < 0 || d.Port > 65535 {
		d.Port = devDefaultPort
	}
	return d
}

type DevHub struct {
	mock    bool
	mu      sync.Mutex
	lastAt  time.Time
	lastOK  bool
	lastMsg string
	// mock 模式下存一份"虚拟的系统值"，让面板和 e2e 都能读到开关效果
	mockVals map[string]bool
}

func NewDevHub(mock bool) *DevHub {
	h := &DevHub{mock: mock, mockVals: map[string]bool{
		devSetDeveloper: true,
		devSetUSB:       true,
		devSetWiFi:      true,
	}}
	return h
}

func devKeyName(k string) string {
	switch k {
	case devSetDeveloper:
		return "开发者选项"
	case devSetUSB:
		return "USB 调试"
	case devSetWiFi:
		return "无线调试"
	}
	return k
}

// settingBool 读 settings get global，返回 true 只认 "1"。
func readSettingBool(key string) bool {
	out := runText("settings get global "+key, 3*time.Second)
	return strings.TrimSpace(out) == "1"
}

func (h *DevHub) get(key string) bool {
	if h.mock {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.mockVals[key]
	}
	return readSettingBool(key)
}

// Status 返回系统真实值和当前 tcp 端口，面板直接显示"系统现在到底是开还是关"。
func (h *DevHub) Status() map[string]any {
	dev := h.get(devSetDeveloper)
	usb := h.get(devSetUSB)
	wifi := h.get(devSetWiFi)
	port := ""
	secure := ""
	if h.mock {
		h.mu.Lock()
		port = "5555"
		secure = "1"
		h.mu.Unlock()
	} else {
		port = strings.TrimSpace(runText("getprop service.adb.tcp.port", 2*time.Second))
		secure = strings.TrimSpace(runText("getprop ro.adb.secure", 2*time.Second))
	}
	active := ""
	if h.mock {
		active = "5555"
	} else if port != "" && port != "0" {
		active = port
	}
	h.mu.Lock()
	msg, at, ok := h.lastMsg, h.lastAt, h.lastOK
	h.mu.Unlock()
	out := map[string]any{
		"ok":          true,
		"mock":        h.mock,
		"developer":   dev,
		"usb":         usb,
		"wifi":        wifi,
		"port":        port,
		"port_active": active,
		"adb_secure":  secure == "1",
		"last_at":     at.Format("15:04:05"),
		"last_msg":    msg,
		"last_ok":     ok,
	}
	if !h.mock && !ok && msg == "" {
		out["last_msg"] = ""
	}
	return out
}

// Apply 把三档开关写下去。返回逐条结果，失败也继续写后面的（少一个开关总比全不动强）。
func (h *DevHub) Apply(w DevCfg, restart bool) (string, error) {
	w = normalizeDevCfg(w)
	logs := make([]string, 0, 5)
	put := func(key string, on bool) {
		v := "0"
		if on {
			v = "1"
		}
		if h.mock {
			h.mu.Lock()
			h.mockVals[key] = on
			h.mu.Unlock()
			logs = append(logs, fmt.Sprintf("%s → %s", devKeyName(key), v))
			return
		}
		cmd := fmt.Sprintf("settings put global %s %s", key, v)
		r := runCmd(cmd, 5*time.Second)
		// settings 成功时不说话；只有 stderr 才当失败
		if r.Code != 0 || (r.Err != "" && !strings.Contains(strings.ToLower(r.Err), "warning")) {
			logs = append(logs, fmt.Sprintf("%s 写入失败：%s", devKeyName(key), strings.TrimSpace(r.Err+outOrEmpty(r.Out))))
			return
		}
		logs = append(logs, fmt.Sprintf("%s → %s", devKeyName(key), v))
	}
	put(devSetDeveloper, w.Developer)
	put(devSetUSB, w.USB)
	put(devSetWiFi, w.Wireless)

	if restart && w.Port > 0 {
		if h.mock {
			logs = append(logs, fmt.Sprintf("adbd 端口 → %d（mock 不重启）", w.Port))
		} else {
			// 延迟执行 + setsid：stop adbd 会立刻掐断当前这条 adb 连接，
			// 放在前台执行的话，命令本身的返回也一起没了。
			script := fmt.Sprintf("sleep 1; setprop service.adb.tcp.port %d; stop adbd; sleep 1; start adbd", w.Port)
			r := runCmd(fmt.Sprintf("setsid sh -c %s >/dev/null 2>&1 &", shellQuote(script)), 3*time.Second)
			if r.TimedOut {
				logs = append(logs, "重启 adbd 的指令下发超时（可能已经执行）")
			} else {
				logs = append(logs, fmt.Sprintf("adbd 端口 → %d，1 秒后重启（连接会断几秒）", w.Port))
			}
		}
	}

	h.mu.Lock()
	h.lastAt = time.Now()
	h.lastOK = true
	h.lastMsg = strings.Join(logs, "；")
	h.mu.Unlock()
	return h.lastMsg, nil
}

func outOrEmpty(s string) string {
	if s == "" {
		return ""
	}
	return " " + s
}

// Ensure 供开机/启动时按配置维持开关状态（不重启 adbd，不碰当前连接）。
func (h *DevHub) Ensure(cfg *Config) {
	d := normalizeDevCfg(cfg.DevCopy())
	if !d.Enabled {
		h.mu.Lock()
		h.lastMsg = "自动维持已关闭，开机不动系统开关"
		h.lastAt = time.Now()
		h.mu.Unlock()
		return
	}
	_, _ = h.Apply(DevCfg{Enabled: d.Enabled, Developer: d.Developer, USB: d.USB, Wireless: d.Wireless, Port: d.Port}, false)
}

// DevPayload 给面板：配置 + 系统实际值。
func (s *Service) DevPayload() map[string]any {
	if s.dev == nil {
		return map[string]any{"ok": false}
	}
	d := normalizeDevCfg(s.cfg.DevCopy())
	body := s.dev.Status()
	body["config"] = map[string]any{
		"enabled":   d.Enabled,
		"developer": d.Developer,
		"usb":       d.USB,
		"wifi":      d.Wireless,
		"port":      d.Port,
	}
	body["ok"] = true
	return body
}

func atoiOr(s string, def int) int {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return def
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		return def
	}
	return n
}
