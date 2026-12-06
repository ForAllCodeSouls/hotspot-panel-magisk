package main

import (
	"testing"
	"time"
)

// 热点关着的时候，只有「再过一会儿定时规则要动作」才值得挡住 suspend。
func TestRuleFlipSoon(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 12, 7, 7, 20, 0, 0, loc) // 周一 07:20
	sc := SceneConfig{Schedules: []SceneRule{{Name: "回家", From: "07:30", To: "08:00", Mode: modeOn}}}

	at, name, ok := ruleFlipSoon(now, sc, 10*time.Minute)
	if !ok {
		t.Fatalf("07:30 的规则应该被判成 10 分钟内要触发")
	}
	if name != "回家" {
		t.Fatalf("规则名不对：%q", name)
	}
	if at.Hour() != 7 || at.Minute() != 30 {
		t.Fatalf("触发时刻不对：%v", at)
	}

	// 窗口收缩到 5 分钟就不该再撑着了
	if _, _, ok := ruleFlipSoon(now, sc, 5*time.Minute); ok {
		t.Fatalf("5 分钟窗口不该包含 07:30")
	}

	// 关掉的规则不算
	off := false
	sc.Schedules[0].Enabled = &off
	if _, _, ok := ruleFlipSoon(now, sc, 10*time.Minute); ok {
		t.Fatalf("停用的规则不该触发持锁")
	}

	// 跨零点的规则：23:55 时，23:30–07:30 的规则正在生效，07:30 才结束
	late := time.Date(2026, 12, 7, 23, 55, 0, 0, loc)
	sc2 := SceneConfig{Schedules: []SceneRule{{Name: "夜间", From: "23:30", To: "07:30", Mode: modeOff}}}
	if _, _, ok := ruleFlipSoon(late, sc2, 10*time.Minute); ok {
		t.Fatalf("跨零点规则在窗口内不该有翻转")
	}
	early := time.Date(2026, 12, 8, 7, 25, 0, 0, loc)
	if _, name, ok := ruleFlipSoon(early, sc2, 10*time.Minute); !ok || name != "夜间" {
		t.Fatalf("07:30 结束的跨零点规则应该被判成即将翻转，name=%q ok=%v", name, ok)
	}
}

// 规则名空时用时间段兜底，面板上不能出现空引号。
func TestRuleFlipSoonFallbackName(t *testing.T) {
	now := time.Date(2026, 12, 7, 7, 20, 0, 0, time.Local)
	sc := SceneConfig{Schedules: []SceneRule{{From: "07:30", To: "08:00", Mode: modeOn}}}
	_, name, ok := ruleFlipSoon(now, sc, 10*time.Minute)
	if !ok || name != "07:30–08:00" {
		t.Fatalf("兜底名字不对：%q ok=%v", name, ok)
	}
}
