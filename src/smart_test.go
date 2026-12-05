package main

import (
	"strings"
	"testing"
	"time"
)

func at(hh, mm int) time.Time {
	return time.Date(2026, 12, 5, hh, mm, 0, 0, time.Local)
}

func TestSmartWindow(t *testing.T) {
	// 普通时段 23:00 → 07:00（跨天）
	if !smartWindow("23:00", "07:00", at(23, 30)) {
		t.Fatal("23:30 应在保护时段内")
	}
	if !smartWindow("23:00", "07:00", at(3, 0)) {
		t.Fatal("03:00 应在保护时段内")
	}
	if smartWindow("23:00", "07:00", at(12, 0)) {
		t.Fatal("中午不该在保护时段内")
	}
	if smartWindow("23:00", "07:00", at(7, 0)) {
		t.Fatal("结束时刻本身应已出窗口")
	}

	// 不跨天的时段
	if !smartWindow("20:00", "22:00", at(21, 0)) {
		t.Fatal("21:00 应在 20~22 内")
	}
	if smartWindow("20:00", "22:00", at(23, 0)) {
		t.Fatal("23:00 不该在 20~22 内")
	}

	// from==to 视为全天
	if !smartWindow("00:00", "00:00", at(13, 0)) {
		t.Fatal("from 与 to 相同应视为全天生效")
	}
}

func TestMinutesTo(t *testing.T) {
	if v, ok := minutesTo("07:00", at(6, 0)); !ok || v != 60 {
		t.Fatalf("6:00 到 7:00 应是 60 分钟，实际 %d", v)
	}
	// 跨天：23:30 到 07:00 是 450 分钟
	if v, ok := minutesTo("07:00", at(23, 30)); !ok || v != 450 {
		t.Fatalf("23:30 到 07:00 应是 450 分钟，实际 %d", v)
	}
	// 正好到点应算一整天，而不是 0
	if v, ok := minutesTo("07:00", at(7, 0)); !ok || v != 1440 {
		t.Fatalf("正好 7:00 应算 1440 分钟，实际 %d", v)
	}
}

func TestEffectiveTarget(t *testing.T) {
	sc := SmartCharge{Target: 80, CoolDownC: 38}
	if v := effectiveTarget(sc, 30); v != 80 {
		t.Fatalf("温度不高时目标应保持 80，实际 %d", v)
	}
	if v := effectiveTarget(sc, 39); v != 75 {
		t.Fatalf("温度到 39℃ 时目标应降到 75，实际 %d", v)
	}
	// 下限保护：60% 目标 + 高温也不该掉到 50 以下
	if v := effectiveTarget(SmartCharge{Target: 52, CoolDownC: 38}, 45); v != 50 {
		t.Fatalf("高温下调不能低于 50，实际 %d", v)
	}
	// CoolDownC=0 表示关闭联调
	if v := effectiveTarget(SmartCharge{Target: 80, CoolDownC: 0}, 50); v != 80 {
		t.Fatalf("降温联动关闭时不该下调，实际 %d", v)
	}
}

func TestDecideSmart(t *testing.T) {
	sc := SmartCharge{Enabled: true, Target: 80, From: "23:00", To: "07:00", FillLeadMin: 60, Hysteresis: 5, CoolDownC: 0}

	// 时段外完全不干预
	if hold, _ := decideSmart(sc, 95, 30, false, at(14, 0)); hold {
		t.Fatal("白天不该拦充电")
	}

	// 时段内、已到目标 → 停
	hold, reason := decideSmart(sc, 82, 30, false, at(1, 0))
	if !hold {
		t.Fatal("凌晨已到 80% 应停充")
	}
	if !strings.Contains(reason, "智慧充电") || !strings.Contains(reason, "07:00") {
		t.Fatalf("停充文案应说明目标与放行时间：%s", reason)
	}

	// 时段内、还没到目标 → 继续充
	if hold, _ := decideSmart(sc, 70, 30, false, at(1, 0)); hold {
		t.Fatal("还没到目标不该停")
	}

	// 停着、掉到 target-hysteresis 以下 → 回充
	if hold, _ := decideSmart(sc, 74, 30, true, at(2, 0)); hold {
		t.Fatal("掉到 74% 应该回充")
	}
	// 停在 77%（回差内）→ 保持停着，别抖
	if hold, _ := decideSmart(sc, 77, 30, true, at(2, 0)); !hold {
		t.Fatal("回差内应保持停充，避免反复充断")
	}

	// 快到出门时间 → 放行充满，哪怕已经充满
	if hold, reason := decideSmart(sc, 95, 30, true, at(6, 30)); hold {
		t.Fatalf("6:30 距离 7:00 只剩 30 分钟，应放行充满，实际拦住（%s）", reason)
	}

	// 关闭时不干预
	if hold, _ := decideSmart(SmartCharge{Enabled: false, Target: 80, From: "23:00", To: "07:00"}, 100, 30, false, at(1, 0)); hold {
		t.Fatal("关闭时不该拦")
	}
}

func TestNormalizeSmartCharge(t *testing.T) {
	if _, err := normalizeSmartCharge(SmartCharge{Target: 40, From: "23:00", To: "07:00", Hysteresis: 5}); err == nil {
		t.Fatal("目标 40% 应被拒")
	}
	if _, err := normalizeSmartCharge(SmartCharge{Target: 80, From: "25:00", To: "07:00", Hysteresis: 5}); err == nil {
		t.Fatal("25:00 不是合法时间")
	}
	if _, err := normalizeSmartCharge(SmartCharge{Target: 80, From: "23:00", To: "07:00", Hysteresis: 100}); err == nil {
		t.Fatal("回差 100 应被拒（会把目标吃掉）")
	}
	got, err := normalizeSmartCharge(SmartCharge{Target: 80, From: "23:00", To: "07:00"})
	if err != nil {
		t.Fatalf("合法参数不该报错：%v", err)
	}
	if got.Hysteresis != 3 {
		t.Fatalf("回差缺省应补 3，实际 %d", got.Hysteresis)
	}
}
