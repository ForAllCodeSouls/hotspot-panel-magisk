package main

import (
	"fmt"
	"time"
)

// SmartCharge 是「智慧充电」：保护时段内充到目标电量就停着，快到设定时间点前
// 若干分钟再放行充满。这就是手机厂商那套"智能充电/优化充电"的根逻辑——
// 电池最怕的是长时间挂在 100% 满电高压状态，而不是充的次数。
//
// 另外一个联动：电池温度超过 CoolDownC 时，目标电量再自动往下压 5 个点。
// 高温下满电是双重伤害，压一点更划算。CoolDownC=0 表示不启用这层。
type SmartCharge struct {
	Enabled     bool   `json:"enabled"`
	Target      int    `json:"target"`        // 保护时段内保持的电量
	From        string `json:"from"`          // "23:00"
	To          string `json:"to"`            // "07:00"
	FillLeadMin int    `json:"fill_lead_min"` // 出门前多少分钟开始充满
	Hysteresis  int    `json:"hysteresis"`    // 掉到 target-hysteresis 才回充
	CoolDownC   int    `json:"cool_down_c"`   // 温度到此值起，目标再降 5
}

// smartWindow 判断 now 是否落在保护时段里。from 与 to 相同时视为全天生效，
// 这样"全天保持 80%"也能用同一套配置表达。
func smartWindow(from, to string, now time.Time) bool {
	f, err1 := parseHM(from)
	t, err2 := parseHM(to)
	if err1 != nil || err2 != nil || f == t {
		return true
	}
	cur := now.Hour()*60 + now.Minute()
	if f < t {
		return cur >= f && cur < t
	}
	// 跨天：23:00 → 07:00
	return cur >= f || cur < t
}

// minutesTo 返回距离 to 还有多少分钟（跨天也算得出来）。
func minutesTo(to string, now time.Time) (int, bool) {
	t, err := parseHM(to)
	if err != nil {
		return 0, false
	}
	cur := now.Hour()*60 + now.Minute()
	d := t - cur
	if d <= 0 {
		d += 24 * 60
	}
	return d, true
}

// effectiveTarget 算出这一轮真正该守的电量：温度高就再压一点。
func effectiveTarget(sc SmartCharge, tempC float64) int {
	target := sc.Target
	if sc.CoolDownC > 0 && tempC >= float64(sc.CoolDownC) {
		target -= 5
		if target < 50 {
			target = 50
		}
	}
	return target
}

// decideSmart 是智慧充电的判断逻辑，纯函数方便单测。
// 返回 (是否要求停充, 触发原因)。
func decideSmart(sc SmartCharge, level int, tempC float64, holding bool, now time.Time) (bool, string) {
	if !sc.Enabled {
		return false, ""
	}
	if !smartWindow(sc.From, sc.To, now) {
		// 不在保护时段（白天），完全不干预，该充就充
		return false, ""
	}

	target := effectiveTarget(sc, tempC)
	fromMin, _ := parseHM(sc.From)
	toMin, _ := parseHM(sc.To)

	// 全天模式下"距离结束"没有意义，不做出门前放行
	if fromMin != toMin && sc.FillLeadMin > 0 {
		if left, ok := minutesTo(sc.To, now); ok && left <= sc.FillLeadMin {
			if holding {
				return false, fmt.Sprintf("距离 %s 还剩 %d 分钟，放行充满", sc.To, left)
			}
			return false, ""
		}
	}

	if !holding && level >= target {
		reason := fmt.Sprintf("智慧充电：已到目标 %d%%，先停着，%s 前再充满", target, sc.To)
		if target < sc.Target {
			reason += fmt.Sprintf("（温度高，目标已从 %d%% 下调）", sc.Target)
		}
		return true, reason
	}
	if holding && level <= target-sc.Hysteresis {
		return false, fmt.Sprintf("智慧充电：电掉到 %d%%，回充到 %d%%", level, target)
	}
	return holding, ""
}

// normalizeSmartCharge 把用户提交的参数修到合法区间。
func normalizeSmartCharge(sc SmartCharge) (SmartCharge, error) {
	if sc.Target < 50 || sc.Target > 100 {
		return sc, fmt.Errorf("目标电量应在 50~100 之间")
	}
	// 0 表示没填，补默认；填超了直接拒，别悄悄改掉用户填的值
	if sc.Hysteresis < 1 {
		sc.Hysteresis = 3
	}
	if sc.Hysteresis > 20 {
		return sc, fmt.Errorf("回差应在 1~20 之间")
	}
	if sc.Target-sc.Hysteresis < 30 {
		return sc, fmt.Errorf("目标电量减去回差后不能低于 30")
	}
	if sc.FillLeadMin < 0 || sc.FillLeadMin > 720 {
		return sc, fmt.Errorf("出门前预留应在 0~720 分钟之间")
	}
	if sc.CoolDownC != 0 && (sc.CoolDownC < 30 || sc.CoolDownC > 60) {
		return sc, fmt.Errorf("降温联动温度应在 30~60℃ 之间（0 表示关闭）")
	}
	if _, err := parseHM(sc.From); err != nil {
		return sc, fmt.Errorf("开始时间不对：%v", err)
	}
	if _, err := parseHM(sc.To); err != nil {
		return sc, fmt.Errorf("结束时间不对：%v", err)
	}
	return sc, nil
}
