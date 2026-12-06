package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// PhonePoint 是一分钟内手机状态的定格。
//
// 只记四个能解释问题的量：电量、电池温度、信号强度、是否在充电。
// 存分钟粒度而不是每 5 秒一条：一天 1440 个点、JSON 一两百 KB，
// 手机常年开着也不会把存储写爆。
type PhonePoint struct {
	T        int64   `json:"t"`
	Level    int     `json:"level"`
	Temp     float64 `json:"temp"`
	Rsrp     int     `json:"rsrp"`
	Charging bool    `json:"charging"`
	N        int     `json:"n"` // 这一分钟采了几次，次数太少说明进程刚起
}

type phoneHistFile struct {
	Points []PhonePoint `json:"points"`
}

// PhoneHist 是手机状态的分钟桶环形缓冲。
type PhoneHist struct {
	mu   sync.Mutex
	path string
	pts  []PhonePoint
	last time.Time
}

func NewPhoneHist(dir string) *PhoneHist {
	h := &PhoneHist{path: filepath.Join(dir, "phone_hist.json")}
	if data, err := os.ReadFile(h.path); err == nil {
		var f phoneHistFile
		if json.Unmarshal(data, &f) == nil {
			h.pts = f.Points
		}
	}
	return h
}

// Add 记一个样本。同一分钟内后到的样本覆盖前一个（取最新值、累加次数），
// 这样面板看到的永远是"这一分钟结束时的状态"，不会被中间值搅乱。
func (h *PhoneHist) Add(now time.Time, level int, temp float64, rsrp int, charging bool) {
	minute := now.Unix() - now.Unix()%60
	h.mu.Lock()
	defer h.mu.Unlock()

	n := len(h.pts)
	if n > 0 && h.pts[n-1].T == minute {
		h.pts[n-1].Level = level
		h.pts[n-1].Temp = temp
		h.pts[n-1].Rsrp = rsrp
		h.pts[n-1].Charging = charging
		h.pts[n-1].N++
	} else {
		h.pts = append(h.pts, PhonePoint{T: minute, Level: level, Temp: temp, Rsrp: rsrp, Charging: charging, N: 1})
		cut := now.Add(-24 * time.Hour).Unix()
		drop := 0
		for drop < len(h.pts) && h.pts[drop].T < cut {
			drop++
		}
		if drop > 0 {
			h.pts = append([]PhonePoint(nil), h.pts[drop:]...)
		}
	}

	// 每 5 分钟落一次盘，别每 5 秒写闪存
	if now.Sub(h.last) > 5*time.Minute {
		h.last = now
		h.saveLocked()
	}
}

func (h *PhoneHist) saveLocked() {
	data, err := json.Marshal(phoneHistFile{Points: h.pts})
	if err != nil {
		return
	}
	tmp := h.path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, h.path)
	}
}

// History 返回窗口内的点，附带窗口内的极值，面板上直接标"最低 47% / 最高 41.2℃"。
func (h *PhoneHist) History(minutes int) map[string]any {
	if minutes <= 0 {
		minutes = 720
	}
	if minutes > 1440 {
		minutes = 1440
	}
	cut := time.Now().Add(-time.Duration(minutes) * time.Minute).Unix()

	h.mu.Lock()
	pts := make([]PhonePoint, 0, len(h.pts))
	for _, p := range h.pts {
		if p.T >= cut {
			pts = append(pts, p)
		}
	}
	h.mu.Unlock()

	out := map[string]any{
		"ok":      true,
		"minutes": minutes,
		"points":  pts,
	}
	if len(pts) == 0 {
		return out
	}
	minLevel, maxTemp, minRsrp := pts[0].Level, pts[0].Temp, pts[0].Rsrp
	for _, p := range pts {
		if p.Level < minLevel && p.Level > 0 {
			minLevel = p.Level
		}
		if p.Temp > maxTemp {
			maxTemp = p.Temp
		}
		if p.Rsrp != 0 && (minRsrp == 0 || p.Rsrp < minRsrp) {
			minRsrp = p.Rsrp
		}
	}
	out["min_level"] = minLevel
	out["max_temp"] = maxTemp
	out["min_rsrp"] = minRsrp
	return out
}

// CachedSignal 取上一次采集到的信号强度（RSRP），没有就返回 0。
// 单独开一个采集太贵（要 dumpsys telephony.registry），用缓存够画曲线了。
func (h *PhoneHub) CachedSignal() int {
	h.mu.Lock()
	data := h.data
	h.mu.Unlock()
	if data == nil {
		return 0
	}
	// 这里存的是 Signal 结构体，不是 map——早先按 map[string]any 断言，
	// 永远失败返回 0，曲线里的"信号"一整条贴在底线上。
	if sig, ok := data["signal"].(Signal); ok && sig.OK {
		return sig.Rsrp
	}
	return 0
}
