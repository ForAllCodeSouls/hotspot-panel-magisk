package main

import (
	"testing"
	"time"
)

func sceneAt(h, m int) time.Time {
	return time.Date(2026, 12, 5, h, m, 0, 0, time.Local) // 2026-12-05 是周六
}

func TestRuleActiveBasic(t *testing.T) {
	r := SceneRule{Enabled: boolPtr(true), From: "08:00", To: "22:00", Mode: modeOn}
	if !ruleActive(r, sceneAt(9, 0)) {
		t.Fatal("09:00 应该在 08:00–22:00 内")
	}
	if ruleActive(r, sceneAt(23, 0)) {
		t.Fatal("23:00 不该在 08:00–22:00 内")
	}
	if ruleActive(r, sceneAt(8, 0)) != true {
		t.Fatal("起点应算在内")
	}
	if ruleActive(r, sceneAt(22, 0)) {
		t.Fatal("终点不该算在内")
	}
}

func TestRuleActiveCrossMidnight(t *testing.T) {
	// 周五 22:00 → 周六 02:00
	r := SceneRule{Enabled: boolPtr(true), From: "22:00", To: "02:00", Days: []int{5}, Mode: modeOff}
	// 2026-12-04 是周五
	fri := func(h, m int) time.Time { return time.Date(2026, 12, 4, h, m, 0, 0, time.Local) }
	sat := func(h, m int) time.Time { return time.Date(2026, 12, 5, h, m, 0, 0, time.Local) }
	if !ruleActive(r, fri(23, 0)) {
		t.Fatal("周五 23:00 应该命中")
	}
	if !ruleActive(r, sat(1, 30)) {
		t.Fatal("周六 01:30 应该命中（周五那段的尾巴）")
	}
	if ruleActive(r, sat(3, 0)) {
		t.Fatal("周六 03:00 不该命中")
	}
	if ruleActive(r, sceneAt(23, 0)) {
		t.Fatal("周六 23:00 不该命中（只配了周五）")
	}
}

func TestRuleDaysEmptyMeansEveryDay(t *testing.T) {
	r := SceneRule{Enabled: boolPtr(true), From: "00:00", To: "23:59", Mode: modeOn}
	for d := 5; d <= 6; d++ {
		if !ruleActive(r, time.Date(2026, 12, d, 12, 0, 0, 0, time.Local)) {
			t.Fatalf("12 月 %d 日应该命中", d)
		}
	}
}

func TestDecideSceneOffWinsOnTie(t *testing.T) {
	sc := SceneConfig{
		Schedules: []SceneRule{
			{Enabled: boolPtr(true), From: "00:00", To: "23:59", Mode: modeOn},
			{Enabled: boolPtr(true), From: "00:00", To: "23:59", Mode: modeOff},
		},
		ManualHoldMin: 15,
	}
	resetManualHold()
	d := decideScene(sceneAt(12, 0), sc, false, -1, false, nil)
	if d.Desired == nil || *d.Desired {
		t.Fatalf("同优先级时应该关赢，得到 %v", d.Desired)
	}
}

func TestDecideSceneScheduleBeatsWiFi(t *testing.T) {
	sc := SceneConfig{
		Schedules: []SceneRule{{Enabled: boolPtr(true), From: "00:00", To: "23:59", Mode: modeOff}},
		WiFi:      WiFiTrigger{Enabled: true, SSIDs: []string{"home"}, Mode: modeOn},
	}
	d := decideScene(sceneAt(12, 0), sc, true, -1, false, []string{"home"})
	if d.Desired == nil || *d.Desired {
		t.Fatalf("定时关的优先级应高于 WiFi 开，得到 %v", d.Desired)
	}
	if len(d.Votes) != 2 {
		t.Fatalf("应该有两张选票，得到 %d", len(d.Votes))
	}
}

func TestDecideSceneGeo(t *testing.T) {
	sc := SceneConfig{
		Geo: GeoFence{Enabled: true, Lat: 22.9786, Lon: 113.9818, RadiusM: 50, HysteresisM: 30, Mode: geoHome, MaxAgeMin: 10},
	}
	// 在范围内 → 开
	d := decideScene(sceneAt(12, 0), sc, false, 10, true, nil)
	if d.Desired == nil || !*d.Desired {
		t.Fatal("围栏内应该开")
	}
	// 远远在外面 → 关
	d = decideScene(sceneAt(12, 0), sc, true, 500, true, nil)
	if d.Desired == nil || *d.Desired {
		t.Fatal("围栏外应该关")
	}
	// 定位过期 → 不表态
	d = decideScene(sceneAt(12, 0), sc, true, -1, false, nil)
	if d.Desired != nil {
		t.Fatal("没有有效定位时不该表态")
	}
}

func TestDecideSceneAwayMode(t *testing.T) {
	sc := SceneConfig{Geo: GeoFence{Enabled: true, Lat: 1, Lon: 1, RadiusM: 100, Mode: geoAway}}
	d := decideScene(sceneAt(12, 0), sc, true, 10, true, nil)
	if d.Desired == nil || *d.Desired {
		t.Fatal("away 模式下在范围内应该关")
	}
}

func TestDecideSceneEnforceWindow(t *testing.T) {
	sc := SceneConfig{
		EnforceOnWin: true,
		Schedules:    []SceneRule{{Enabled: boolPtr(true), From: "08:00", To: "18:00", Mode: modeOn}},
	}
	// 20:00 不在任何开启时段 → 关
	d := decideScene(sceneAt(20, 0), sc, true, -1, false, nil)
	if d.Desired == nil || *d.Desired {
		t.Fatal("出门模式应该关")
	}
	// 没配任何开启规则时不生效
	sc.Schedules = nil
	d = decideScene(sceneAt(20, 0), sc, true, -1, false, nil)
	if d.Desired != nil {
		t.Fatal("没有开启时段时不该强行关")
	}
}

func TestDecideSceneManualHold(t *testing.T) {
	resetManualHold()
	sc := SceneConfig{
		ManualHoldMin: 15,
		Schedules:     []SceneRule{{Enabled: boolPtr(true), From: "00:00", To: "23:59", Mode: modeOff}},
	}
	// 冷却期是真实时钟语义（"这个进程刚才被人手动按过"），
	// 所以这里必须用 time.Now()，不能拿固定的 12:00 去比——
	// 之前在 CI（UTC 05:5x）就因为这个跑挂：本地 13:55 算在冷却里，UTC 05:55 算出还没到。
	now := time.Now()
	markSceneManual(now, 15)
	d := decideScene(now, sc, true, -1, false, nil)
	if !d.Held {
		t.Fatal("手动冷却期内应该放弃干预")
	}
	resetManualHold()
	d = decideScene(time.Now(), sc, true, -1, false, nil)
	if d.Held {
		t.Fatal("冷却期结束后应该恢复干预")
	}
}

func TestHaversine(t *testing.T) {
	// 东莞到广州约 50 公里量级
	d := haversine(22.9786, 113.9818, 23.1291, 113.2644)
	if d < 60000 || d > 90000 {
		t.Fatalf("两点距离应在 60~90 公里，得到 %.0f", d)
	}
	if d2 := haversine(22.9786, 113.9818, 22.9786, 113.9818); d2 != 0 {
		t.Fatalf("同点应为 0，得到 %v", d2)
	}
}

func TestParseLocationDump(t *testing.T) {
	text := `Location Manager State:
  Current System Time: 12-05 12:55:43.301, Current Elapsed Time: +3d6h55m38s97ms
        last location=Location[gps 22.978656,113.981791 hAcc=8 et=+2d4h57m50s588ms alt=87.6 vel=0.0]
        last coarse location=Location[gps 22.972973,113.976522 hAcc=2000 et=+2d4h57m46s587ms]
        last location=Location[network 22.978997,113.981726 hAcc=40 et=+3d6h23m24s670ms]`
	f := parseLocationDump(text)
	if !f.OK {
		t.Fatal("应该解析出定位")
	}
	if f.Lat != 22.978997 {
		t.Fatalf("应该挑最新那条 network（3d6h23m 比 2d4h57m 新），得到 %.6f", f.Lat)
	}
	if f.Provider != "network" {
		t.Fatalf("provider 应为 network，得到 %s", f.Provider)
	}
	if f.AgeS < 1800 || f.AgeS > 2000 {
		t.Fatalf("年龄应约 1928 秒，得到 %d", f.AgeS)
	}
}

func TestParseLocationDumpEmpty(t *testing.T) {
	f := parseLocationDump("Location Manager State:\n  Location Enabled: false\n")
	if f.OK {
		t.Fatal("没有定位时不该说成功")
	}
	if f.Err == "" {
		t.Fatal("应该给个错误说明")
	}
}

func TestParseWifiStatus(t *testing.T) {
	en, ssid := parseWifiStatus(`Wifi is enabled
Wifi is connected to "lilikuaihuijia"
WifiInfo: SSID: lilikuaihuijia`)
	if !en || ssid != "lilikuaihuijia" {
		t.Fatalf("解析错了：en=%v ssid=%s", en, ssid)
	}
	en, ssid = parseWifiStatus("Wifi is disabled")
	if en || ssid != "" {
		t.Fatal("关着就不该有 SSID")
	}
}

func TestNormalizeScene(t *testing.T) {
	sc := SceneConfig{
		Schedules: []SceneRule{{Name: "x", Enabled: boolPtr(true), From: "8:00", To: "9:00", Mode: "bad"}},
	}
	if _, err := normalizeScene(sc); err == nil {
		t.Fatal("非法动作应报错")
	}
	sc = SceneConfig{
		Geo: GeoFence{Enabled: true},
	}
	if _, err := normalizeScene(sc); err == nil {
		t.Fatal("围栏启用但没中心点应报错")
	}
	sc = SceneConfig{
		Schedules: []SceneRule{{Name: "a", Enabled: boolPtr(true), From: "08:00", To: "09:00", Mode: modeOn}},
		Geo:       GeoFence{RadiusM: 50},
	}
	n, err := normalizeScene(sc)
	if err != nil {
		t.Fatalf("合法配置不该报错：%v", err)
	}
	if n.Schedules[0].ID == 0 {
		t.Fatal("应该自动分配 ID")
	}
}

func TestParseDrain(t *testing.T) {
	text := `  Estimated power use (mAh):
    Capacity: 4500, Computed drain: 1454, actual drain: 6120-6570
    Unaccounted: 4666 ( ) Including smearing: 0 ( )
    Uid 0: 865 ( cpu=210 wake=65.9 radio=255 wifi=334 )
    Uid 1000: 115 ( cpu=113 wake=0.661 )
    Screen: 111
    Idle: 78.2
    Uid u0a246: 57.8 ( cpu=57.7 wake=0.109 )

  Other stuff:`

	r := parseDrain(text)
	if !r.OK {
		t.Fatalf("应该解析成功：%s", r.Error)
	}
	if r.Capacity != 4500 || r.Computed != 1454 {
		t.Fatalf("容量/估算解析错：%v %v", r.Capacity, r.Computed)
	}
	if r.Unaccounted != 4666 {
		t.Fatalf("无法归因解析错：%v", r.Unaccounted)
	}
	if len(r.Items) != 5 {
		t.Fatalf("应有 5 条，得到 %d", len(r.Items))
	}
	analyzeDrain(r, map[int]string{10246: "com.example.app"})
	if r.Items[0].Uid != 0 || r.Items[0].Mah != 865 {
		t.Fatalf("排序错：%+v", r.Items[0])
	}
	if r.Items[0].Share < 55 || r.Items[0].Share > 60 {
		t.Fatalf("占比应约 59%%，得到 %.1f", r.Items[0].Share)
	}
	found := false
	for _, it := range r.Items {
		if it.Package == "com.example.app" {
			found = true
		}
	}
	if !found {
		t.Fatal("u0a246 应该映射成 com.example.app")
	}
	if len(r.Notes) == 0 {
		t.Fatal("应该有结论文字")
	}
}

func TestCPUPickFreq(t *testing.T) {
	p := cpuPolicy{Available: []uint64{300000, 691200, 1000000, 1804800, 2419200}}
	if got := pickFreq(p, 1500000); got != 1000000 {
		t.Fatalf("应挑不超过 1.5G 的最大值，得到 %d", got)
	}
	if got := pickFreq(p, 3000000); got != 2419200 {
		t.Fatalf("超上限应取最大值，得到 %d", got)
	}
	if got := pickFreq(p, 100000); got != 300000 {
		t.Fatalf("低于最小值应取最小可用，得到 %d", got)
	}
}

func TestCPUPercent(t *testing.T) {
	if cpuPercent(profilePerf) != 100 || cpuPercent(profileUltra) >= cpuPercent(profileSaver) {
		t.Fatal("档位百分比不合逻辑")
	}
}
