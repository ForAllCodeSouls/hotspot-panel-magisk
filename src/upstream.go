package main

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// UpstreamCfg 是「上游断网守护」。
//
// 场景很具体：手机靠 WiFi 中继把家里的网转给热点，家里的路由器一抽风
// （或者你人走远了、中继掉到别的 SSID 上），热点还在、密码也对，
// 客户端连上了却上不了网。以前只能靠客人喊，现在进程自己盯着。
type UpstreamCfg struct {
	Enabled  bool   `json:"enabled"`
	Target   string `json:"target"`   // 探测目标，默认 223.5.5.5（阿里 DNS）
	Interval int    `json:"interval"` // 探测间隔（秒），默认 60
	Fails    int    `json:"fails"`    // 连续失败几次算断，默认 3
	Speak    bool   `json:"speak"`    // 断/恢复时语音播报
	Notify   bool   `json:"notify"`   // 断/恢复时推通知
}

func defaultUpstreamCfg() UpstreamCfg {
	return UpstreamCfg{Enabled: false, Target: "223.5.5.5", Interval: 60, Fails: 3, Speak: true, Notify: true}
}

// UpstreamGuard 记住连续失败次数和当前判定，用来做「只报一次」的边沿触发。
type UpstreamGuard struct {
	mu      sync.Mutex
	fails   int
	down    bool
	since   time.Time
	lastRun time.Time
	lastRTT time.Duration
}

func (s *Service) upstreamCfg() UpstreamCfg {
	c := defaultUpstreamCfg()
	s.cfg.mu.Lock()
	defer s.cfg.mu.Unlock()
	u := s.cfg.Upstream
	if u.Target == "" {
		u.Target = c.Target
	}
	if u.Interval < 15 {
		u.Interval = c.Interval
	}
	if u.Fails < 1 {
		u.Fails = c.Fails
	}
	return u
}

// checkUpstream 按间隔探测一次。返回本次是否真的探测了（给日志用）。
func (s *Service) checkUpstream(now time.Time) {
	cfg := s.upstreamCfg()
	if !cfg.Enabled || s.mock || !s.HotspotActive() {
		return
	}
	g := &s.upstream
	g.mu.Lock()
	if !g.lastRun.IsZero() && now.Sub(g.lastRun) < time.Duration(cfg.Interval)*time.Second {
		g.mu.Unlock()
		return
	}
	g.lastRun = now
	g.mu.Unlock()

	res := runCmd(fmt.Sprintf("ping -c 1 -W 2 -q %s", cfg.Target), 6*time.Second)
	ok := res.Code == 0 && !res.Denied()
	rtt := parsePingRTT(res.Out)

	g.mu.Lock()
	if ok {
		g.lastRTT = rtt
	}
	if ok {
		g.fails = 0
		if g.down {
			g.down = false
			downFor := now.Sub(g.since)
			g.mu.Unlock()
			body := fmt.Sprintf("上游网络已恢复（断开 %s）", durCN(downFor))
			log.Printf("上游恢复：%s", body)
			if cfg.Speak && s.scene != nil {
				s.scene.Speak("上游网络已恢复")
			}
			if cfg.Notify {
				s.pushNotice("上游已恢复", body)
			}
			return
		}
		g.mu.Unlock()
		return
	}

	g.fails++
	n := g.fails
	justDown := false
	if n >= cfg.Fails && !g.down {
		g.down = true
		g.since = now
		justDown = true
	}
	g.mu.Unlock()

	if justDown {
		body := fmt.Sprintf("连续 %d 次探测 %s 都不通，热点还在但客户端上不了网", n, cfg.Target)
		log.Printf("上游断网：%s", body)
		if cfg.Speak && s.scene != nil {
			s.scene.Speak("上游网络已断开")
		}
		if cfg.Notify {
			s.pushNotice("上游网络断开", body)
		}
	}
}

// parsePingRTT 从 ping 输出里抠 time=12.3 ms，抠不到就返回 0。
func parsePingRTT(out string) time.Duration {
	i := strings.Index(out, "time=")
	if i < 0 {
		return 0
	}
	rest := out[i+5:]
	end := strings.IndexAny(rest, " \n\r")
	if end > 0 {
		rest = rest[:end]
	}
	var ms float64
	if _, err := fmt.Sscanf(rest, "%f", &ms); err != nil {
		return 0
	}
	return time.Duration(ms * float64(time.Millisecond))
}

func durCN(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	return fmt.Sprintf("%d 小时 %d 分", int(d.Hours()), int(d.Minutes())%60)
}

// UpstreamStatus 给面板显示「现在通不通、连续失败几次」。
func (s *Service) UpstreamStatus() map[string]any {
	cfg := s.upstreamCfg()
	s.upstream.mu.Lock()
	defer s.upstream.mu.Unlock()
	out := map[string]any{
		"enabled":  cfg.Enabled,
		"target":   cfg.Target,
		"interval": cfg.Interval,
		"fails":    cfg.Fails,
		"down":     s.upstream.down,
		"misses":   s.upstream.fails,
		"config":   cfg,
	}
	if s.upstream.lastRTT > 0 {
		out["last_rtt_ms"] = float64(s.upstream.lastRTT.Microseconds()) / 1000
	}
	if s.upstream.down && !s.upstream.since.IsZero() {
		out["down_for_s"] = int(time.Since(s.upstream.since).Seconds())
	}
	return out
}
