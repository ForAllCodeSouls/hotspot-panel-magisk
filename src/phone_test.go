package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const batterySample = `Current Battery Service state:
  AC powered: false
  USB powered: true
  Wireless powered: false
  Dock powered: false
  Max charging current: 500000
  Max charging voltage: 9000000
  Charge counter: 3200000
  status: 2
  health: 2
  present: true
  level: 78
  scale: 100
  voltage: 4201
  temperature: 321
  technology: Li-ion
`

func TestPhoneBatteryParse(t *testing.T) {
	b := parsePhoneBattery(batterySample)
	if !b.OK {
		t.Fatalf("没有解析成功：%s", b.Err)
	}
	if b.Level != 78 {
		t.Errorf("电量应为 78，实际 %d", b.Level)
	}
	if b.Plugged != "usb" {
		t.Errorf("应识别为 USB 充电，实际 %q", b.Plugged)
	}
	if b.Status != 2 || b.StatusText != "充电中" {
		t.Errorf("状态应为充电中，实际 %d/%s", b.Status, b.StatusText)
	}
	if b.TempC != 32.1 {
		t.Errorf("温度应为 32.1，实际 %v", b.TempC)
	}
	if b.VoltageMV != 4201 {
		t.Errorf("电压应为 4201，实际 %d", b.VoltageMV)
	}
	if b.Health != "良好" {
		t.Errorf("健康度应为良好，实际 %q", b.Health)
	}

	b2 := parsePhoneBattery("  level: 9\n  scale: 100\n  AC powered: false\n")
	if !b2.OK || b2.Level != 9 || b2.Plugged != "none" {
		t.Errorf("未充电场景解析错误：%+v", b2)
	}

	b3 := parsePhoneBattery("完全不是 dumpsys 输出")
	if b3.OK {
		t.Error("垃圾输入不应判定成功")
	}
}

func TestSignalParse(t *testing.T) {
	line := `    mSignalStrength=SignalStrength:{mCdma=CellSignalStrengthCdma: cdmaRssi=-1, level=0, mGsm=CellSignalStrengthGsm: rssi=-1, level=0, mLte=CellSignalStrengthLte: rssi=-63, rsrp=-95, rsrq=-11, rssnr=16, cqiTableIndex=1, level=3, parametersUseForLevel=0}`
	s := parseSignal(line)
	if !s.OK {
		t.Fatalf("解析失败：%s", s.Err)
	}
	if s.Level != 3 {
		t.Errorf("level 应为 3，实际 %d", s.Level)
	}
	if s.Rsrp != -95 || s.Rsrq != -11 || s.Rssi != -63 || s.Sinr != 16 {
		t.Errorf("字段解析错误：%+v", s)
	}

	bad := parseSignal("nothing here")
	if bad.OK {
		t.Error("没有信号行时不应判定成功")
	}
}

func TestLevelFromRsrp(t *testing.T) {
	cases := []struct{ rsrp, want int }{
		{-80, 4},
		{-90, 3},
		{-100, 2},
		{-110, 1},
		{-120, 0},
	}
	for _, c := range cases {
		if got := levelFromRsrp(c.rsrp, -999); got != c.want {
			t.Errorf("levelFromRsrp(%d) = %d，期望 %d", c.rsrp, got, c.want)
		}
	}
}

func TestAPNParse(t *testing.T) {
	text := strings.Join([]string{
		"Row: 0 _id=1234, name=CMNET, apn=cmnet, type=default, mcc=460, mnc=00",
		"Row: 1 _id=1235, name=CMWAP, apn=cmwap, type=mms, mcc=460, mnc=00",
		"Row: 2 _id=1236, name=IMS, apn=ims, type=ims, mcc=460, mnc=00",
	}, "\n")

	list := parseAPNs(text)
	if len(list) != 3 {
		t.Fatalf("应解析出 3 条，实际 %d", len(list))
	}
	if list[0].ID != 1234 || list[0].Name != "CMNET" || list[0].APN != "cmnet" {
		t.Errorf("首条解析错误：%+v", list[0])
	}
	if list[2].Type != "ims" {
		t.Errorf("type 字段解析错误：%+v", list[2])
	}

	// preferapn 那种只有 _id 的输出
	if id := atoiSafe("_id=99"); id != 99 {
		t.Errorf("atoiSafe 解析 _id 失败：%d", id)
	}
	if got := parseAPNs("Row: 0 _id=7, apn="); len(got) != 1 || got[0].ID != 7 {
		t.Errorf("单条且 apn 为空时仍应保留（便于切换）：%+v", got)
	}
}

func TestBatteryAlertLevel(t *testing.T) {
	cfg := PhoneAlerts{Enabled: true, Warn: 30, Critical: 15, Emergency: 5}
	cases := []struct {
		level int
		want  alertLevel
	}{
		{80, alertOK},
		{31, alertOK},
		{30, alertLow},
		{16, alertLow},
		{15, alertCritical},
		{6, alertCritical},
		{5, alertEmergency},
		{1, alertEmergency},
		{-1, alertOK},
	}
	for _, c := range cases {
		if got := batteryAlertLevel(c.level, cfg); got != c.want {
			t.Errorf("batteryAlertLevel(%d) = %s，期望 %s", c.level, got, c.want)
		}
	}

	cfg.Enabled = false
	if got := batteryAlertLevel(3, cfg); got != alertOK {
		t.Error("关闭告警后不应触发任何档位")
	}
}

func TestAlerterRhythm(t *testing.T) {
	cfg := PhoneAlerts{Enabled: true, Warn: 30, Critical: 15, Emergency: 5, RenotifyMin: 15}
	a := newAlerter()
	now := time.Now()

	b := PhoneBattery{OK: true, Level: 60}
	if fire, _, _, _ := a.next(b, cfg, now); fire {
		t.Error("电量正常时不应通知")
	}

	b.Level = 28
	fire, title, _, lv := a.next(b, cfg, now)
	if !fire || lv != alertLow || title != "电量偏低" {
		t.Errorf("首次进入偏低档应通知：fire=%v lv=%s title=%q", fire, lv, title)
	}

	// 同档但未到重复间隔：不再发
	now = now.Add(5 * time.Minute)
	if fire, _, _, _ := a.next(b, cfg, now); fire {
		t.Error("同档 5 分钟内不应重复通知")
	}

	// 同档超过间隔：重复提醒
	now = now.Add(12 * time.Minute)
	if fire, _, _, _ := a.next(b, cfg, now); !fire {
		t.Error("同档超过 15 分钟应再提醒一次")
	}

	// 掉到告急：立刻发，不等间隔
	b.Level = 4
	fire, title, _, lv = a.next(b, cfg, now.Add(30*time.Second))
	if !fire || lv != alertEmergency || title != "电量告急" {
		t.Errorf("进入告急档应立即通知：fire=%v lv=%s title=%q", fire, lv, title)
	}

	// 告急档重复间隔被压到 5 分钟（上次通知在 30 秒前，这里补足 5 分钟）
	now = now.Add(5*time.Minute + 31*time.Second)
	if fire, _, _, _ := a.next(b, cfg, now); !fire {
		t.Error("告急档 5 分钟后应重复提醒")
	}

	// 电量回升：从告急回到正常，发一次恢复
	b.Level = 70
	fire, title, _, lv = a.next(b, cfg, now.Add(time.Minute))
	if !fire || title != "电量恢复" || lv != alertOK {
		t.Errorf("从告急恢复应发恢复通知：fire=%v title=%q lv=%s", fire, title, lv)
	}
}

func TestChargeGuardValidation(t *testing.T) {
	cfg := LoadConfig(filepath.Join(t.TempDir(), "config.json"))
	hub := NewPhoneHub(true)

	if err := hub.SetChargeGuard(cfg, true, 10, 5, 10); err == nil {
		t.Error("停止上限 10 应被拒绝")
	}
	if err := hub.SetChargeGuard(cfg, true, 80, 85, 10); err == nil {
		t.Error("恢复下限高于停止上限应被拒绝")
	}
	if err := hub.SetChargeGuard(cfg, true, 80, 75, 200); err == nil {
		t.Error("间隔 200 分钟应被拒绝")
	}
	if err := hub.SetChargeGuard(cfg, true, 80, 75, 10); err != nil {
		t.Fatalf("合法参数被拒绝：%v", err)
	}
	guard := cfg.ChargeGuardCopy()
	if !guard.Enabled || guard.StopAt != 80 || guard.ResumeAt != 75 || guard.MinIntervalMin != 10 {
		t.Errorf("充电保护参数没落盘：%+v", guard)
	}

	// 关闭后应写回 enabled=false
	if err := hub.SetChargeGuard(cfg, false, 80, 75, 10); err != nil {
		t.Fatalf("关闭充电保护失败：%v", err)
	}
	if cfg.ChargeGuardCopy().Enabled {
		t.Error("关闭后配置仍是开启状态")
	}
}

// 老配置文件里没有 min_interval_min，读出来得自动补 10 分钟，
// 否则升级后冷却等于没开，用户原来那个反复充断的问题会原样复发。
func TestChargeGuardOldConfigGetsDefaultInterval(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	old := `{"charge_guard":{"enabled":true,"stop_at":80,"resume_at":75}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := LoadConfig(path)
	if got := cfg.ChargeGuardCopy().MinIntervalMin; got != 10 {
		t.Fatalf("老配置的间隔应补成 10 分钟，得到 %d", got)
	}
}

// 充电保护的核心：越线动作 + 冷却期压制。这是反复充断的根因所在，
// 用纯函数直接覆盖各个时间点，不依赖真机。
func TestDecideChargeCooldown(t *testing.T) {
	base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local)
	g := ChargeGuard{Enabled: true, StopAt: 80, ResumeAt: 75, MinIntervalMin: 10}
	zero := time.Time{}

	cases := []struct {
		name       string
		level      int
		stopped    bool
		now        time.Time
		lastStop   time.Time
		lastResume time.Time
		want       chargeAction
		wantReason bool
	}{
		{"到上限且从未动作过，应停", 80, false, base, zero, zero, actStop, false},
		{"超过上限，应停", 95, false, base, zero, zero, actStop, false},
		{"没到上限，不动", 79, false, base, zero, zero, actNone, false},
		{"刚恢复 2 分钟就冲回上限，冷却中不动", 82, false, base.Add(2 * time.Minute), zero, base, actNone, true},
		{"恢复后满 10 分钟，才允许再停", 82, false, base.Add(10 * time.Minute), zero, base, actStop, false},
		{"恢复后 9 分 59 秒，仍不动", 82, false, base.Add(10*time.Minute - time.Second), zero, base, actNone, true},
		{"跌到下限，应恢复", 74, true, base, base.Add(-time.Hour), zero, actResume, false},
		{"刚停 3 分钟就掉到下限，冷却中不恢复", 74, true, base.Add(3 * time.Minute), base, zero, actNone, true},
		{"停充满 10 分钟，允许恢复", 74, true, base.Add(10 * time.Minute), base, zero, actResume, false},
		{"停充中且没掉到下限，不动", 78, true, base.Add(30 * time.Minute), base, zero, actNone, false},
		{"间隔为 0 时不冷却，立刻恢复", 74, true, base.Add(time.Second), base, zero, actResume, false},
	}

	for _, c := range cases {
		gg := g
		if c.name == "间隔为 0 时不冷却，立刻恢复" {
			gg.MinIntervalMin = 0
		}
		got, reason := decideCharge(gg, c.level, c.stopped, c.now, c.lastStop, c.lastResume)
		if got != c.want {
			t.Errorf("%s：动作应为 %v，得到 %v（%s）", c.name, c.want, got, reason)
		}
		if c.wantReason && reason == "" {
			t.Errorf("%s：冷却时该给出原因，实际为空", c.name)
		}
		if !c.wantReason && got == actNone && reason != "" {
			t.Errorf("%s：不该有原因说明，得到 %q", c.name, reason)
		}
	}
}

// 真机上用户看到的就是这个循环：80 停 → 电压回落被重算成 76 →
// 旧逻辑立刻恢复 → 几分钟后又到 80。这里复现旧行为并确认新逻辑压住了。
func TestDecideChargeStopsOscillation(t *testing.T) {
	g := ChargeGuard{Enabled: true, StopAt: 80, ResumeAt: 75, MinIntervalMin: 10}
	start := time.Date(2026, 12, 4, 22, 0, 0, 0, time.Local)

	stopped := false
	var lastStop, lastResume time.Time
	stops, resumes := 0, 0

	// 模拟 2 小时：充到 80 就停，停完电量被重算到 76，又慢慢充回 80
	level := 79
	for i := 0; i < 120; i++ {
		now := start.Add(time.Duration(i) * time.Minute)
		silent := true
		for j := 0; j < 4; j++ { // 每分钟 tick 4 次（poll 2s 太多，取样即可）
			_ = silent
			act, _ := decideCharge(g, level, stopped, now.Add(time.Duration(j)*15*time.Second), lastStop, lastResume)
			switch act {
			case actStop:
				stopped, lastStop, stops = true, now, stops+1
				level = 78 // 停充瞬间电压回落，BMS 重算
			case actResume:
				stopped, lastResume, resumes = false, now, resumes+1
			}
		}
		if !stopped {
			level++
			if level > 100 {
				level = 100
			}
		} else if level > 70 {
			level-- // 停充时也在缓慢自放
		}
	}

	// 旧逻辑在同样 2 小时里能来回十几次，新逻辑每次循环至少 10 分钟。
	if stops > 12 {
		t.Errorf("2 小时内停充 %d 次，冷却没生效", stops)
	}
	if stops < 2 {
		t.Errorf("2 小时内只停充 %d 次，保护可能根本没动", stops)
	}
	if resumes != stops && resumes != stops-1 {
		t.Errorf("停充 %d 次、恢复 %d 次，不成对", stops, resumes)
	}
	t.Logf("2 小时内停充 %d 次、恢复 %d 次（冷却 %d 分钟）", stops, resumes, g.MinIntervalMin)
}

func TestPhoneHubMock(t *testing.T) {
	cfg := LoadConfig(filepath.Join(t.TempDir(), "config.json"))
	hub := NewPhoneHub(true)

	data := hub.Refresh(cfg)
	b, ok := data["battery"].(PhoneBattery)
	if !ok || !b.OK {
		t.Fatalf("mock 电量数据不可用：%+v", data["battery"])
	}
	if b.Level <= 0 || b.Level > 100 {
		t.Errorf("mock 电量越界：%d", b.Level)
	}

	list, errText := hub.ListAPN()
	if len(list) != 3 || errText != "" {
		t.Fatalf("mock APN 列表异常：%d 条，err=%q", len(list), errText)
	}
	cur := 0
	for _, a := range list {
		if a.Current {
			cur = a.ID
		}
	}
	if cur != 1 {
		t.Errorf("mock 默认 APN 应为 1，实际 %d", cur)
	}

	if _, _, err := hub.SwitchAPN(3, nil); err != nil {
		t.Fatalf("mock 切换 APN 失败：%v", err)
	}
	list2, _ := hub.ListAPN()
	for _, a := range list2 {
		if a.Current && a.ID != 3 {
			t.Errorf("切换后当前 APN 应为 3，实际 %d", a.ID)
		}
	}

	if _, _, err := hub.SwitchAPN(0, nil); err == nil {
		t.Error("APN id 0 应被拒绝")
	}
}

func TestParseSoftapDetail(t *testing.T) {
	dump := `
WifiService:
  mSoftApState: 13 (ENABLED)
  SoftApConfiguration{ssid="Pixel_AP", bssid=02:00:00:00:00:00, band=2, channel=149,
    hidden=false, maxNumberOfClients=8, passphrase=12345678, securityType=0}
`
	d := parseSoftapDetail(dump)
	if d == nil {
		t.Fatal("应该解析出 SoftAp 配置")
	}
	if d.SSID != "Pixel_AP" {
		t.Errorf("SSID = %q", d.SSID)
	}
	if d.Band != "5 GHz" {
		t.Errorf("band=2 应映射到 5 GHz，实际 %q", d.Band)
	}
	if !d.HasPass {
		t.Error("有 passphrase 时 HasPass 应为 true")
	}
	if d.Security != "wpa2" {
		t.Errorf("security = %q", d.Security)
	}
	if d.Channel != 149 || d.MaxClients != 8 {
		t.Errorf("channel=%d max=%d", d.Channel, d.MaxClients)
	}
	if d.Fingerprint == "" {
		t.Error("应该算出密码指纹")
	}

	if parseSoftapDetail("WifiService:\n  mWifiState: 3\n") != nil {
		t.Fatal("没有 SoftApConfiguration 段时应返回 nil")
	}

	open := parseSoftapDetail(`SoftApConfiguration{ssid=OpenAP, band=1, channel=6}`)
	if open == nil || open.Security != "open" {
		t.Fatalf("无密码热点应识别为 open，实际 %+v", open)
	}
}

func TestDiagnoseAPNMock(t *testing.T) {
	h := &PhoneHub{mock: true}
	d := h.DiagnoseAPN()
	if !d.Root || d.CarrierCount == 0 {
		t.Fatalf("mock 诊断数据不全：%+v", d)
	}
	if len(d.Hints) == 0 {
		t.Fatal("mock 诊断应带一条说明")
	}
}

// carriers 表是全运营商模板库，一加 8T 上整表 4000+ 行。
// 这里固定住"按卡筛 + 去重"的语义，防止以后又退回整表直出。
func TestAPNDedupeAndFilter(t *testing.T) {
	if got := apnNumeric(APN{Numeric: "46006"}); got != "46006" {
		t.Fatalf("应优先用 numeric，实际 %s", got)
	}
	if got := apnNumeric(APN{Mcc: "460", Mnc: "06"}); got != "46006" {
		t.Fatalf("numeric 缺失时应拼 mcc+mnc，实际 %s", got)
	}

	list := []APN{
		{ID: 1, Name: "3GNET", APN: "3gnet", Type: "default", Numeric: "46006", SubID: 3},
		// 同接点同类型的重复模板，应被压掉
		{ID: 2, Name: "3GNET", APN: "3gnet", Type: "default", Numeric: "46006", SubID: 3},
		// 类型不同，是另一个 APN，要留着
		{ID: 3, Name: "3GNET", APN: "3gnet", Type: "mms", Numeric: "46006", SubID: 3},
		// 名字不同，用户自己加的，也要留
		{ID: 4, Name: "联通优选", APN: "3gnet", Type: "default", Numeric: "46006", SubID: 3},
		// 别的运营商
		{ID: 5, Name: "CMNET", APN: "cmnet", Type: "default", Numeric: "46000", SubID: 3},
	}
	got := dedupeAPNs(list)
	if len(got) != 4 {
		t.Fatalf("去重后应是 4 条，实际 %d 条 %+v", len(got), got)
	}

	// current 的那条应当作为代表留下来
	list[1].Current = true
	got = dedupeAPNs(list)
	found := false
	for _, a := range got {
		if a.ID == 2 && a.Current {
			found = true
		}
	}
	if !found {
		t.Fatalf("同键重复时应保留 current=1 的那条")
	}
}

func TestDecideTemp(t *testing.T) {
	g := TempGuard{Enabled: true, StopAt: 40, ResumeAt: 36, MinIntervalMin: 5}
	now := time.Now()

	// 没到阈值不该停
	if hold, _ := decideTemp(g, 35.5, false, now, time.Time{}, time.Time{}); hold {
		t.Fatal("35.5℃ 不该停充")
	}

	// 到阈值就停，并给出带温度的文案
	hold, msg := decideTemp(g, 40.3, false, now, time.Time{}, time.Time{})
	if !hold {
		t.Fatal("40.3℃ 应该停充")
	}
	if !strings.Contains(msg, "40.3℃") || !strings.Contains(msg, "已停止充电") {
		t.Fatalf("停充文案不对：%s", msg)
	}

	// 刚停完 1 分钟，温度已经降到 34℃ 也得继续停着（冷却）
	hold2, _ := decideTemp(g, 34, true, now.Add(time.Minute), now, time.Time{})
	if !hold2 {
		t.Fatal("冷却期内不该恢复，否则会贴着阈值反复充断")
	}

	// 过了冷却才放行
	hold3, msg3 := decideTemp(g, 34, true, now.Add(6*time.Minute), now, time.Time{})
	if hold3 {
		t.Fatal("冷却期过后、温度已降下来，应该恢复")
	}
	if !strings.Contains(msg3, "恢复充电") {
		t.Fatalf("恢复文案不对：%s", msg3)
	}

	// 关掉的温控永远不许拦
	if hold, _ := decideTemp(TempGuard{Enabled: false}, 60, false, now, time.Time{}, time.Time{}); hold {
		t.Fatal("温控关闭时不该停充")
	}

	// 只在阈值之间（39℃）时保持原状态，不产生新动作
	if hold, _ := decideTemp(g, 39, true, now, time.Time{}, time.Time{}); !hold {
		t.Fatal("处于停充且温度未降到下限时应保持停充")
	}
	if hold, _ := decideTemp(g, 39, false, now, time.Time{}, time.Time{}); hold {
		t.Fatal("未停充且温度未到上限时应保持充电")
	}
}

// 两个控制器共用同一个开关：任一方要求停，实际就得停。
func TestJoinGuardReasons(t *testing.T) {
	if got := joinGuardReasons("温度 41.0℃，已停止充电", "电量 80%，已停止充电"); !strings.HasPrefix(got, "温度") {
		t.Fatalf("温度应排在前面：%s", got)
	}
	if got := joinGuardReasons("", "电量 80%，已停止充电"); !strings.Contains(got, "电量") {
		t.Fatalf("只有电量原因时应只给电量：%s", got)
	}
	if got := joinGuardReasons("温度 41.0℃", ""); !strings.Contains(got, "温度") {
		t.Fatalf("只有温度原因时应只给温度：%s", got)
	}
}

// siminfo 的 mnc 常被去掉前导零（联通 06 存成 "6"），
// 而 carriers 的 numeric 是 5 位。两侧都必须归一化后才能比较。
func TestNormPLMN(t *testing.T) {
	cases := map[string]string{
		"4606":   "46006", // 460 + 1 位 mnc
		"4601":   "46001",
		"46006":  "46006", // 本来就是 5 位
		"46011":  "46011",
		"460006": "460006", // 3 位 mnc 的国家
		"":       "",
		"abc":    "abc",
	}
	for in, want := range cases {
		if got := normPLMN(in); got != want {
			t.Fatalf("normPLMN(%q) = %q，应为 %q", in, got, want)
		}
	}
	// 真机现场：siminfo 给 460/6，carriers 给 46006，必须能对上
	if normPLMN("460"+"6") != normPLMN("46006") {
		t.Fatal("siminfo 与 carriers 的编码必须能对上")
	}
}
