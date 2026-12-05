package main

import (
	"strings"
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

// 真机 dumpsys batterystats 的原样片段（一加 8T）。
// 这里专门盯两个坑：Screen/Idle 的 Uid 也是 0，绝不能跟着改成"Uid 0（root）"；
// uid 1000 不能反查成随便某个系统包。
func TestParseDrainReal(t *testing.T) {
	text := `  Estimated power use (mAh):
    Capacity: 4500, Computed drain: 1454, actual drain: 6120-6570
    Unaccounted: 4666 ( ) Including smearing: 0 ( ) Excluded from smearing
    Uid 0: 865 ( cpu=210 wake=65.9 radio=255 wifi=334 ) Excluded from smearing
    Uid 1000: 115 ( cpu=113 wake=0.661 wifi=0.189 sensor=1.29 ) Excluded from smearing
    Screen: 111 Excluded from smearing
    Idle: 78.2 Excluded from smearing
    Uid u0a246: 57.8 ( cpu=57.7 wake=0.109 sensor=0.0572 ) Including smearing: 70.6 ( proportional=12.8 )
    Uid 2000: 37.7 ( cpu=1.83 wifi=35.9 ) Excluded from smearing
    Cell standby: 33.2 ( radio=33.2 ) Excluded from smearing

  End:`
	r := parseDrain(text)
	if !r.OK {
		t.Fatalf("解析失败：%s", r.Error)
	}
	// 故意喂一个"同 uid 不同包"的错误映射，验证系统 uid 不会被它污染
	analyzeDrain(r, map[int]string{
		1000:  "com.fingerprints.fingerprintsensortest",
		2000:  "com.android.shell",
		10246: "com.xingin.xhs",
	})
	byLabel := map[string]DrainItem{}
	for _, it := range r.Items {
		byLabel[it.Label] = it
	}
	if _, ok := byLabel["Screen"]; !ok {
		t.Fatal("屏幕行不该被改名（Uid 0 的标签只能写给 Uid 0 那行）")
	}
	if _, ok := byLabel["Idle"]; !ok {
		t.Fatal("待机行不该被改名")
	}
	if _, ok := byLabel["Cell standby"]; !ok {
		t.Fatal("蜂窝待机行不该被改名")
	}
	if got := byLabel["Uid 0（root / 热点转发）"]; got.Mah != 865 {
		t.Fatalf("Uid 0 应是 865 mAh，得到 %v", got.Mah)
	}
	sys, ok := byLabel["Android 系统（Uid 1000）"]
	if !ok {
		t.Fatalf("uid 1000 应标成 Android 系统，实际标签：%v", keys(byLabel))
	}
	if sys.Package != "" {
		t.Fatalf("系统 uid 不该套包名，得到 %s", sys.Package)
	}
	if _, ok := byLabel["adb shell（面板自己）（Uid 2000）"]; !ok {
		t.Fatalf("uid 2000 应标成 adb shell，实际标签：%v", keys(byLabel))
	}
	// 屏幕/待机占比要能被结论引用（之前被打上 Uid 0 标签，这两条笔记永远不会出现）
	var screenNote bool
	for _, n := range r.Notes {
		if strings.Contains(n, "屏幕") {
			screenNote = true
		}
	}
	if !screenNote {
		t.Fatalf("屏幕 111 mAh 占 7.6%%，不该出笔记；但标签必须还是 Screen。notes=%v", r.Notes)
	}
}

func keys(m map[string]DrainItem) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// cpufreq 目录名匹配：之前拿 "/"+name 去匹 `/cpufreq/policy\d+$`，永远不中，
// 结果真机上档位列表是空的（面板省电卡片一片空白）。
func TestPolicyDirRegex(t *testing.T) {
	for _, name := range []string{"policy0", "policy4", "policy7"} {
		if !rePolicyDir.MatchString(name) {
			t.Fatalf("%s 应被识别为调频策略目录", name)
		}
	}
	for _, name := range []string{"policy", "policyX", "cpufreq"} {
		if rePolicyDir.MatchString(name) {
			t.Fatalf("%s 不该被识别", name)
		}
	}
}

// 开机规则的倒计时必须以"设备开机时长"为基准，不是进程存活时长。
// 之前用进程启动时间算：面板手动重启一次，倒计时立刻变成 13 亿秒的负数。
func TestBootInSeconds(t *testing.T) {
	if up := sysUptimeSec(); up <= 0 {
		t.Skip("拿不到 /proc/uptime")
	}
	if got := bootInSeconds(0); got != 0 {
		t.Fatalf("delay=0 应立刻到点，得到 %d", got)
	}
	// 延迟远超当前开机时长的情形：保留一个正数倒计时
	if got := bootInSeconds(1 << 30); got <= 0 {
		t.Fatalf("极大延迟应返回正数，得到 %d", got)
	}
}

// 手动重启面板不该触发"开机规则"：只有进程与开机时间挨得很近才算开机自启。
func TestStartedNearBoot(t *testing.T) {
	cases := []struct {
		uptime, age float64
		want        bool
		note        string
	}{
		{28, 25, true, "开机 28 秒、进程活了 25 秒：模块开机自启"},
		{3600, 2, false, "开机一小时才起来：手动重启，别顶开热点"},
		{0, 5, true, "读不到 uptime 时不拦着"},
		{200, 40, true, "开机 200 秒、进程 40 秒：仍算开机那波"},
	}
	for _, c := range cases {
		if got := nearBoot(c.uptime, c.age); got != c.want {
			t.Fatalf("%s：期望 %v，得到 %v", c.note, c.want, got)
		}
	}
}
