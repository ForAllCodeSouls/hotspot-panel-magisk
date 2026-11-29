package main

import (
	"fmt"
	"strings"
	"time"
)

const blockChain = "HOTSPOT_BLOCK"

// validMAC 校验 MAC 格式，防止命令注入。
func validMAC(mac string) bool {
	if len(mac) != 17 {
		return false
	}
	for i, ch := range mac {
		if i%3 == 2 {
			if ch != ':' {
				return false
			}
			continue
		}
		isDigit := ch >= '0' && ch <= '9'
		isHex := (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
		if !isDigit && !isHex {
			return false
		}
	}
	return true
}

func validIface(name string) bool {
	if name == "" || len(name) > 20 {
		return false
	}
	for _, ch := range name {
		isOK := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '_' || ch == '-' || ch == '.'
		if !isOK {
			return false
		}
	}
	return true
}

func validIP(ip string) bool {
	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		v, ok := atoi(part)
		if !ok || v < 0 || v > 255 {
			return false
		}
	}
	return true
}

func normalizeHotspot(hc HotspotConfig) (HotspotConfig, error) {
	hc.SSID = strings.TrimSpace(hc.SSID)
	if hc.SSID == "" {
		return hc, fmt.Errorf("热点名称不能为空")
	}
	if len([]rune(hc.SSID)) > 32 {
		return hc, fmt.Errorf("热点名称最长 32 个字符")
	}
	security := strings.ToLower(strings.TrimSpace(hc.Security))
	switch security {
	case "open", "owe", "wpa2", "wpa3":
	case "none", "":
		security = "open"
	default:
		return hc, fmt.Errorf("不支持的加密方式：%s", hc.Security)
	}
	hc.Security = security
	if security == "wpa2" || security == "wpa3" {
		if len(hc.Password) < 8 {
			return hc, fmt.Errorf("WPA 密码至少 8 位")
		}
		if len(hc.Password) > 63 {
			return hc, fmt.Errorf("WPA 密码最长 63 位")
		}
	}
	band := strings.TrimSpace(hc.Band)
	switch band {
	case "2", "5", "6", "any":
	case "":
		band = "2"
	default:
		return hc, fmt.Errorf("不支持的频段：%s", hc.Band)
	}
	hc.Band = band
	return hc, nil
}

func buildStartHotspotCommand(hc HotspotConfig, compactBand bool) string {
	parts := []string{"cmd wifi start-softap", shellQuote(hc.SSID), hc.Security}
	if hc.Security != "open" && hc.Security != "owe" && hc.Password != "" {
		parts = append(parts, shellQuote(hc.Password))
	}
	if compactBand {
		parts = append(parts, "-b"+hc.Band)
	} else {
		parts = append(parts, "-b", hc.Band)
	}
	return strings.Join(parts, " ")
}

// startHotspot 兼容两种 -b 写法：部分 ROM 只认 -b5 紧凑形式。
func (s *Service) startHotspot(hc HotspotConfig) (string, error) {
	normalized, err := normalizeHotspot(hc)
	if err != nil {
		return "", err
	}

	var last cmdResult
	for _, compact := range []bool{false, true} {
		cmd := buildStartHotspotCommand(normalized, compact)
		last = runCmd(cmd, 25*time.Second)
		if last.Code == 0 {
			s.cfg.Hotspot = normalized
			_ = s.cfg.Save()
			time.Sleep(600 * time.Millisecond)
			s.resetPrev()
			return last.Text(), nil
		}
	}

	output := last.Text()
	if output == "" {
		output = fmt.Sprintf("退出码 %d", last.Code)
	}
	return output, fmt.Errorf("热点开启失败：%s", firstLine(output))
}

func (s *Service) stopHotspot() (string, error) {
	res := runCmd("cmd wifi stop-softap", 20*time.Second)
	if res.Code != 0 && !res.Denied() {
		return res.Text(), fmt.Errorf("热点关闭失败：%s", firstLine(res.Text()))
	}
	s.resetPrev()
	return res.Text(), nil
}

func (s *Service) kickClient(mac string) (string, error) {
	if !validMAC(mac) {
		return "", fmt.Errorf("MAC 格式不正确")
	}
	iface := s.ifaceName()
	if !validIface(iface) {
		return "", fmt.Errorf("未识别热点接口，无法断开设备")
	}

	res := runCmd(fmt.Sprintf("iw dev %s station del %s", iface, mac), 12*time.Second)
	if res.Code != 0 {
		return res.Text(), fmt.Errorf("断开失败：%s", firstLine(res.Text()))
	}
	// AP 模式下 station del 只清认证，设备很快会自动重连；配合封禁才彻底
	return res.Text(), nil
}

// ifaceName 返回热点接口名，非 root / mock 时为空。
func (s *Service) ifaceName() string {
	if s.col == nil {
		return ""
	}
	return s.col.caps.Iface
}

// applyBlockRules 重建 iptables 封禁链，按配置把 MAC 全部 DROP。
func (s *Service) applyBlockRules() []string {
	var errs []string
	iface := s.ifaceName()

	steps := []string{
		"iptables -w -N " + blockChain + " 2>/dev/null",
		"iptables -w -C FORWARD -j " + blockChain + " 2>/dev/null || iptables -w -I FORWARD -j " + blockChain,
		"iptables -w -F " + blockChain,
	}
	for _, cmd := range steps {
		res := runCmd(cmd, 10*time.Second)
		if res.Code != 0 && !res.Denied() && !strings.Contains(strings.ToLower(res.Text()), "exist") {
			errs = append(errs, firstLine(res.Text()))
		}
	}

	for _, mac := range s.cfg.BlockedCopy() {
		if !validMAC(mac) {
			continue
		}
		var cmd string
		if validIface(iface) {
			cmd = fmt.Sprintf("iptables -w -A %s -i %s -m mac --mac-source %s -j DROP", blockChain, iface, mac)
		} else {
			cmd = fmt.Sprintf("iptables -w -A %s -m mac --mac-source %s -j DROP", blockChain, mac)
		}
		res := runCmd(cmd, 8*time.Second)
		if res.Code != 0 {
			errs = append(errs, fmt.Sprintf("%s: %s", mac, firstLine(res.Text())))
		}
	}
	return errs
}

// applyQoS 全量重建限速规则：下行 egress htb（按目标 IP），上行 ingress flower（按源 MAC）。
func (s *Service) applyQoS(ipByMAC map[string]string) []string {
	var errs []string
	iface := s.ifaceName()
	if !validIface(iface) {
		if s.cfg.LimitCount() == 0 {
			return nil
		}
		return []string{"未识别热点接口，限速规则未下发"}
	}

	// 先彻底清掉旧的 root / ingress qdisc（失败通常表示本来就没有）
	runCmd("tc qdisc del dev "+iface+" root 2>/dev/null", 10*time.Second)
	runCmd("tc qdisc del dev "+iface+" ingress 2>/dev/null", 10*time.Second)

	type limitPlan struct {
		MAC      string
		IP       string
		DownKbps int
		UpKbps   int
	}
	var plans []limitPlan
	for mac, spec := range s.cfg.LimitsCopy() {
		if !validMAC(mac) || spec.DownKbps <= 0 && spec.UpKbps <= 0 {
			continue
		}
		plans = append(plans, limitPlan{MAC: mac, IP: ipByMAC[mac], DownKbps: spec.DownKbps, UpKbps: spec.UpKbps})
	}
	if len(plans) == 0 {
		return nil
	}

	var downPlans []limitPlan
	for _, plan := range plans {
		if plan.DownKbps > 0 && validIP(plan.IP) {
			downPlans = append(downPlans, plan)
		}
	}

	if len(downPlans) > 0 {
		base := []string{
			fmt.Sprintf("tc qdisc replace dev %s root handle 1: htb default 30", iface),
			fmt.Sprintf("tc class replace dev %s parent 1: classid 1:1 htb rate 1000mbit", iface),
			fmt.Sprintf("tc class replace dev %s parent 1:1 classid 1:30 htb rate 1000mbit ceil 1000mbit", iface),
		}
		for _, cmd := range base {
			if res := runCmd(cmd, 10*time.Second); res.Code != 0 {
				errs = append(errs, "htb: "+firstLine(res.Text()))
			}
		}
		for _, plan := range downPlans {
			cmd := fmt.Sprintf(
				"tc filter add dev %s protocol ip parent 1:0 prio 1 u32 match ip dst %s/32 police rate %dkbit burst %s drop",
				iface, plan.IP, plan.DownKbps, policeBurst(plan.DownKbps),
			)
			if res := runCmd(cmd, 10*time.Second); res.Code != 0 {
				errs = append(errs, fmt.Sprintf("%s ↓: %s", plan.MAC, firstLine(res.Text())))
			}
		}
	}

	var upPlans []limitPlan
	for _, plan := range plans {
		if plan.UpKbps > 0 {
			upPlans = append(upPlans, plan)
		}
	}
	if len(upPlans) > 0 {
		res := runCmd(fmt.Sprintf("tc qdisc add dev %s handle ffff: ingress", iface), 10*time.Second)
		if res.Code != 0 {
			errs = append(errs, "ingress: "+firstLine(res.Text()))
			return errs
		}
		for _, plan := range upPlans {
			cmd := fmt.Sprintf(
				"tc filter add dev %s parent ffff: protocol ip flower src_mac %s action police rate %dkbit burst %s drop",
				iface, plan.MAC, plan.UpKbps, policeBurst(plan.UpKbps),
			)
			if res := runCmd(cmd, 10*time.Second); res.Code != 0 {
				errs = append(errs, fmt.Sprintf("%s ↑: %s", plan.MAC, firstLine(res.Text())))
			}
		}
	}
	return errs
}

// policeBurst 把限速值换算成 tc 的 burst 参数。
// 原来固定写 32k（32KB）：一个 RTT 就能把桶抽空，police 连续丢包后 TCP 反复进
// 拥塞恢复，实测带宽只有设定值的 1/6（8Mbit 设定只跑出 164KB/s）。改成按
// "50ms 的流量量"给桶，既限得住均值，又不会把单条 TCP 流打残。
// 下限 32k（更小在慢速链路上会抖），上限 512k（防止突发放行过多）。
func policeBurst(kbps int) string {
	if kbps <= 0 {
		return "32k"
	}
	bytes := kbps * 1000 / 8 / 20
	if bytes < 32*1024 {
		bytes = 32 * 1024
	}
	if bytes > 512*1024 {
		bytes = 512 * 1024
	}
	return fmt.Sprintf("%dk", bytes/1024)
}
