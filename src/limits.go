package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// QuotaSpec 是单台设备的「今日用量上限 + 超额怎么办」。
//
// 只统计经过热点转发的流量（TrafficStore 的今日账），不看手机自己。
// 零点由 TrafficStore.rollDate 清零，这里不用自己管跨日。
type QuotaSpec struct {
	DailyMB int    `json:"daily_mb"`
	Action  string `json:"action"` // throttle（限速）/ block（断网）/ kick（踢下线）
}

func normalizeQuotaAction(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "throttle", "limit":
		return "throttle", nil
	case "block", "deny":
		return "block", nil
	case "kick", "disconnect":
		return "kick", nil
	}
	return "", fmt.Errorf("动作只支持 throttle（限速）/ block（断网）/ kick（踢下线）")
}

// Today 返回某台设备今天的累计用量（上下行之和）。
func (t *TrafficStore) Today(mac string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	it, ok := t.items[mac]
	if !ok {
		return 0
	}
	return it.UpToday + it.DownToday
}

// enforceRouterLimits 每轮采集后跑一次：先看配额，再看连接数上限。
//
// 两类动作都做了「同一台设备、同一天、同一动作只做一次」的记账，
// 否则每 2 秒就会重复踢人 / 重复发通知，日志和推送会刷屏。
func (s *Service) enforceRouterLimits(now time.Time, clients []Client) {
	p := s.cfg.RouterCopy()
	s.enforceQuotas(now, p, clients)
	s.enforceMaxClients(now, p, clients)
}

func (s *Service) enforceQuotas(now time.Time, p RouterPolicy, clients []Client) {
	if len(p.Quotas) == 0 || s.traffic == nil {
		return
	}
	day := now.Format("2006-01-02")
	for mac, spec := range p.Quotas {
		if spec.DailyMB <= 0 {
			continue
		}
		limit := int64(spec.DailyMB) << 20 // MB → 字节
		used := s.traffic.Today(mac)
		if used <= limit {
			continue
		}
		key := day + "|" + mac + "|" + spec.Action
		s.limitMu.Lock()
		if s.quotaFired == nil {
			s.quotaFired = map[string]bool{}
		}
		already := s.quotaFired[key]
		s.quotaFired[key] = true
		s.limitMu.Unlock()
		if already {
			continue
		}

		name := s.cfg.NamesCopy()[mac]
		if name == "" {
			name = vendorOf(mac)
		}
		if name == "" {
			name = mac
		}
		var done string
		var err error
		switch spec.Action {
		case "block":
			err = s.SetBlock(mac, true)
			done = "已断网"
		case "kick":
			_, err = s.Kick(mac)
			done = "已踢下线"
		default:
			err = s.SetLimit(mac, 512, 256)
			done = "已限速到 512/256 kbps"
		}
		if err != nil {
			log.Printf("配额动作失败 %s：%v", mac, err)
			s.limitMu.Lock()
			delete(s.quotaFired, key) // 没成功就允许下一轮重试
			s.limitMu.Unlock()
			continue
		}
		body := fmt.Sprintf("%s 今日已用 %s，超过配额 %d MB，%s", name, bytesCN(used), spec.DailyMB, done)
		log.Printf("配额触发：%s", body)
		s.pushNotice("流量配额已触发", body)
	}
}

// enforceMaxClients 超员时踢最久没流量的那台。
//
// 安卓热点连满之后再来的设备是"密码对的但连不上"，用户只会以为是坏了；
// 主动踢掉一台僵尸设备比让人对着密码框怀疑人生好。
func (s *Service) enforceMaxClients(now time.Time, p RouterPolicy, clients []Client) {
	if p.MaxClients <= 0 || !p.KickIdle {
		return
	}
	online := make([]Client, 0, len(clients))
	for _, c := range clients {
		if c.State == "online" {
			online = append(online, c)
		}
	}
	extra := len(online) - p.MaxClients
	if extra <= 0 {
		return
	}
	s.limitMu.Lock()
	last := s.lastKick
	if !last.IsZero() && now.Sub(last) < 30*time.Second {
		s.limitMu.Unlock()
		return
	}
	s.lastKick = now
	s.limitMu.Unlock()

	// "最久没流量"用邻居表里的 InactiveMS（越大越闲）；拿不到的排最前，
	// 宁可踢一台看不见状态的僵尸，也别把正在下东西的人断了。
	idle := func(c Client) int {
		if c.InactiveMS == nil {
			return 1 << 30
		}
		return *c.InactiveMS
	}
	sort.SliceStable(online, func(i, j int) bool {
		ai, aj := idle(online[i]), idle(online[j])
		if ai != aj {
			return ai > aj
		}
		return online[i].MAC < online[j].MAC
	})
	for i := 0; i < extra && i < len(online); i++ {
		victim := online[i]
		name := victim.Name
		if name == "" {
			name = s.cfg.NamesCopy()[victim.MAC]
		}
		if name == "" {
			name = victim.MAC
		}
		if _, err := s.Kick(victim.MAC); err != nil {
			log.Printf("超员踢人失败 %s：%v", victim.MAC, err)
			continue
		}
		body := fmt.Sprintf("在线 %d 台超过上限 %d，已断开最久空闲的 %s（%s）", len(online), p.MaxClients, name, victim.MAC)
		log.Printf("连接数超限：%s", body)
		s.pushNotice("热点连接数超限", body)
	}
}

// bytesCN 把字节数说成人话（1024 进制）。
func bytesCN(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTP"[exp])
}

// ---------------------------------------------------------------- DHCP 租约

// Lease 是热点 DHCP 分出去的一条租约。
type Lease struct {
	Expiry   int64  `json:"expiry"`
	LeftS    int64  `json:"left_s"`
	MAC      string `json:"mac"`
	IP       string `json:"ip"`
	Hostname string `json:"hostname,omitempty"`
}

// ReadLeases 读 dnsmasq 的租约文件。
//
// 安卓 11 的软热点由 netd/dnsmasq 提供 DHCP，租约落盘在
// /data/misc/dhcp/dnsmasq.leases，格式是老式的 5 列：
//
//	<过期时间戳> <MAC> <IP> <主机名|*> <客户端ID|*>
//
// 有些机型（比如这台一加 8T）根本不落盘，那就老实说读不到，
// 不要拿邻居表硬凑一个"假租约"出来。
func ReadLeases() ([]Lease, string) {
	paths := []string{
		"/data/misc/dhcp/dnsmasq.leases",
		"/data/vendor/dhcp/dnsmasq.leases",
		"/data/misc/dhcp/dnsmasq.lease",
	}
	var raw []byte
	var used string
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err == nil {
			raw, used = data, p
			break
		}
	}
	if len(raw) == 0 {
		return nil, "读不到 DHCP 租约文件（这台 ROM 的软热点由 netd 内部 DHCP 提供，租约不落盘）"
	}
	now := time.Now().Unix()
	out := []Lease{}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		var exp int64
		_, _ = fmt.Sscanf(fields[0], "%d", &exp)
		host := fields[3]
		if host == "*" {
			host = ""
		}
		out = append(out, Lease{
			Expiry:   exp,
			LeftS:    exp - now,
			MAC:      strings.ToLower(fields[1]),
			IP:       fields[2],
			Hostname: host,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out, filepath.Base(used)
}
