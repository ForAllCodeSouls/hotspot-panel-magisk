package main

import (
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

	if err := hub.SetChargeGuard(cfg, true, 10, 5); err == nil {
		t.Error("停止上限 10 应被拒绝")
	}
	if err := hub.SetChargeGuard(cfg, true, 80, 85); err == nil {
		t.Error("恢复下限高于停止上限应被拒绝")
	}
	if err := hub.SetChargeGuard(cfg, true, 80, 75); err != nil {
		t.Fatalf("合法参数被拒绝：%v", err)
	}
	guard := cfg.ChargeGuardCopy()
	if !guard.Enabled || guard.StopAt != 80 || guard.ResumeAt != 75 {
		t.Errorf("充电保护参数没落盘：%+v", guard)
	}

	// 关闭后应写回 enabled=false
	if err := hub.SetChargeGuard(cfg, false, 80, 75); err != nil {
		t.Fatalf("关闭充电保护失败：%v", err)
	}
	if cfg.ChargeGuardCopy().Enabled {
		t.Error("关闭后配置仍是开启状态")
	}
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

	if _, _, err := hub.SwitchAPN(3); err != nil {
		t.Fatalf("mock 切换 APN 失败：%v", err)
	}
	list2, _ := hub.ListAPN()
	for _, a := range list2 {
		if a.Current && a.ID != 3 {
			t.Errorf("切换后当前 APN 应为 3，实际 %d", a.ID)
		}
	}

	if _, _, err := hub.SwitchAPN(0); err == nil {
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
