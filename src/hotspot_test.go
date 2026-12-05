package main

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// 这些测试对应 v1.2 修复过的缺陷，跑 `go test -race ./...` 可复现。

func TestCSVSafeBlocksFormula(t *testing.T) {
	cases := map[string]string{
		"=cmd|'/c calc'!A1": "'=cmd|'/c calc'!A1",
		"+1+1":              "'+1+1",
		"-1+1":              "'-1+1",
		"@SUM(A1)":          "'@SUM(A1)",
		"客厅电视":              "客厅电视",
		"":                  "",
		"192.168.43.101":    "192.168.43.101",
	}
	for in, want := range cases {
		if got := csvSafe(in); got != want {
			t.Errorf("csvSafe(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMaskPasswordHandlesCJK(t *testing.T) {
	if got := maskPassword(""); got != "（未设置）" {
		t.Errorf("空密码 = %q", got)
	}
	if got := maskPassword("ab"); got != "**" {
		t.Errorf("两字符 = %q", got)
	}
	if got := maskPassword("密码abc"); got != "密***c" {
		t.Errorf("中文密码被切坏：%q", got)
	}
}

func TestValidMAC(t *testing.T) {
	ok := []string{"3c:5a:b4:11:22:33", "34:CE:00:AA:BB:CC"}
	for _, mac := range ok {
		if !validMAC(mac) {
			t.Errorf("合法 MAC 被判非法：%s", mac)
		}
	}
	bad := []string{"3c5ab4112233", "3c:5a:b4:11:22", "zz:zz:zz:zz:zz:zz", ""}
	for _, mac := range bad {
		if validMAC(mac) {
			t.Errorf("非法 MAC 被判合法：%s", mac)
		}
	}
}

func TestNormalizeHotspot(t *testing.T) {
	if _, err := normalizeHotspot(HotspotConfig{SSID: "", Security: "wpa2", Band: "2"}); err == nil {
		t.Error("空 SSID 应该报错")
	}
	if _, err := normalizeHotspot(HotspotConfig{SSID: "MyAP", Security: "wpa2", Password: "123", Band: "2"}); err == nil {
		t.Error("WPA2 短密码应该报错")
	}
	hc, err := normalizeHotspot(HotspotConfig{SSID: "MyAP", Security: "open", Password: "whatever", Band: "5"})
	if err != nil {
		t.Fatalf("开放热点不该校验密码：%v", err)
	}
	// 密码保留在配置里是刻意的：用户切回 WPA2 时"留空沿用上次"才有值可用，
	// 但 buildStartHotspotCommand 对 open/owe 不会把密码拼进命令。
	cmd := buildStartHotspotCommand(hc, false)
	if strings.Contains(cmd, "whatever") {
		t.Errorf("开放热点的启动命令泄露了密码：%s", cmd)
	}
}

// TestConfigConcurrentAccess 并发读写限速/备注/封禁表，配合 -race 抓 map 竞争。
func TestConfigConcurrentAccess(t *testing.T) {
	cfg := LoadConfig(filepath.Join(t.TempDir(), "config.json"))
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			mac := "3c:5a:b4:11:22:33"
			for j := 0; j < 50; j++ {
				cfg.SetLimitSpec(mac, seed*10+j, 100)
				_, _ = cfg.LimitFor(mac)
				_ = cfg.LimitsCopy()
				cfg.SetName(mac, "dev")
				_ = cfg.NameOf(mac)
				_ = cfg.NamesCopy()
				cfg.SetBlocked(mac, true)
				_ = cfg.IsBlocked(mac)
				_ = cfg.BlockedCopy()
				_ = cfg.LimitCount()
			}
		}(i)
	}
	wg.Wait()
}

// TestRestartKeepsAutoStopPlan 重启热点不该顺手取消定时关闭。
func TestRestartKeepsAutoStopPlan(t *testing.T) {
	cfg := LoadConfig(filepath.Join(t.TempDir(), "config.json"))
	svc := NewService(cfg, true)
	if err := svc.ScheduleAutoStop(30); err != nil {
		t.Fatalf("设定定时关闭失败：%v", err)
	}
	if _, err := svc.RestartHotspot(nil); err != nil {
		t.Fatalf("重启热点失败：%v", err)
	}
	if _, left := svc.autoStopState(); left <= 0 {
		t.Error("重启热点后定时关闭计划被取消了")
	}
	// 手动关闭才应撤销计划
	if _, err := svc.StopHotspot(); err != nil {
		t.Fatalf("关闭热点失败：%v", err)
	}
	if _, left := svc.autoStopState(); left != 0 {
		t.Errorf("手动关闭后仍有计划，剩余 %ds", left)
	}
}

// TestGlobalLimitClear 全局限速的清除语义，以及落盘后可读回。
func TestGlobalLimitClear(t *testing.T) {
	dir := t.TempDir()
	cfg := LoadConfig(filepath.Join(dir, "config.json"))
	svc := NewService(cfg, true)

	if _, err := svc.SetGlobalLimit(3000, 800); err != nil {
		t.Fatalf("全局限速失败：%v", err)
	}
	if cfg.LimitCount() == 0 {
		t.Error("全局限速后 limits 为空")
	}
	if cfg.GlobalLimitCopy().DownKbps != 3000 {
		t.Errorf("global_limit 未记录，得到 %+v", cfg.GlobalLimitCopy())
	}

	if _, err := svc.SetGlobalLimit(0, 0); err != nil {
		t.Fatalf("取消全局限速失败：%v", err)
	}
	if cfg.LimitCount() != 0 {
		t.Errorf("取消后还剩 %d 条限速", cfg.LimitCount())
	}
	if cfg.GlobalLimitCopy().UpKbps != 0 {
		t.Error("取消后 global_limit 未清零")
	}

	// 重新加载确认落盘内容一致
	reloaded := LoadConfig(filepath.Join(dir, "config.json"))
	if reloaded.LimitCount() != 0 || reloaded.GlobalLimitCopy().DownKbps != 0 {
		t.Error("取消后的状态没有落盘")
	}
}

// TestNewClientMarking 首轮采样不标"新"，之后新 MAC 才标。
func TestNewClientMarking(t *testing.T) {
	cfg := LoadConfig(filepath.Join(t.TempDir(), "config.json"))
	svc := NewService(cfg, true)

	existing := &Client{MAC: "3c:5a:b4:11:22:33"}
	svc.markSeen(existing, existing.MAC)
	svc.seenInit = true // 真实链路由 mergeClients 在首轮末尾置位
	if existing.IsNew {
		t.Error("首次采样把已有设备标成了新设备")
	}

	fresh := &Client{MAC: "aa:bb:cc:dd:ee:ff"}
	svc.markSeen(fresh, fresh.MAC)
	if !fresh.IsNew {
		t.Error("后续接入的设备没有被标为新设备")
	}
	if fresh.FirstSeenS == nil || *fresh.FirstSeenS != 0 {
		t.Error("新设备首次出现秒数应为 0")
	}

	// 超过提示窗口后不再标新
	svc.firstSeen[fresh.MAC] = time.Now().Add(-newClientWindow - time.Minute)
	again := &Client{MAC: fresh.MAC}
	svc.markSeen(again, fresh.MAC)
	if again.IsNew {
		t.Error("超过 10 分钟仍在标新")
	}
}

// TestPoliceBurst burst 随速率增长，并夹在 32k~512k 之间。
func TestPoliceBurst(t *testing.T) {
	cases := []struct {
		kbps int
		want string
	}{
		{0, "32k"},
		{-1, "32k"},
		{100, "32k"},     // 100kbit 的 50ms 只有 625B，落到下限
		{8000, "48k"},    // 8Mbit ≈ 1000KB/s，50ms ≈ 50KB
		{100000, "512k"}, // 封顶，避免突发放行
	}
	for _, c := range cases {
		if got := policeBurst(c.kbps); got != c.want {
			t.Errorf("policeBurst(%d) = %q，期望 %q", c.kbps, got, c.want)
		}
	}
}

// TestHotspotIfaceName 卡住"哪个接口才算热点口"。
// 一加 8T 真机上有个叫 Meta、地址 172.20.0.1/30 的虚拟口，早期打分逻辑
// 把它当成热点口，导致热点关着面板也显示已开启。
func TestHotspotIfaceName(t *testing.T) {
	cases := map[string]bool{
		"softap0":     true,
		"swlan0":      true,
		"ap0":         true,
		"ap1":         true,
		"ap_br0":      true,
		"wlan1":       true,
		"wlan2":       true,
		"wlan10":      true,
		"Meta":        false,
		"meta":        false,
		"wlan0":       false,
		"rmnet_data1": false,
		"apatch0":     false,
		"dummy0":      false,
		"":            false,
	}
	for name, want := range cases {
		if got := hotspotIfaceName(name); got != want {
			t.Errorf("hotspotIfaceName(%q) = %v，期望 %v", name, got, want)
		}
	}
}

// TestPickHotspotIfaceRealDevice 用一加 8T 上量到的真实输出跑一遍：
// 热点关着时只有 lo / rmnet_data1 / wlan0 / Meta，必须一个都不选。
func TestPickHotspotIfaceRealDevice(t *testing.T) {
	addr := `1: lo    inet 127.0.0.1/8 scope host lo\       valid_lft forever preferred_lft forever
12: rmnet_data1    inet 10.41.217.88/28 scope global rmnet_data1\       valid_lft forever preferred_lft forever
21: wlan0    inet 192.168.0.100/24 brd 192.168.0.255 scope global wlan0\       valid_lft forever preferred_lft forever
25: Meta    inet 172.20.0.1/30 brd 172.20.0.3 scope global Meta\       valid_lft forever preferred_lft forever`
	neigh := `192.168.0.1 dev wlan0 lladdr 48:5f:08:28:07:de REACHABLE
192.168.0.103 dev wlan0 lladdr 3c:7c:3f:11:22:33 STALE`

	if name, ip := pickHotspotIface(addr, neigh); name != "" {
		t.Fatalf("热点关着时不该认出热点口，得到 %q %q", name, ip)
	}

	// 开热点后多一个 wlan1，192.168.43.1 就是它
	addr2 := addr + "\n31: wlan1    inet 192.168.43.1/24 brd 192.168.43.255 scope global wlan1\\       valid_lft forever preferred_lft forever"
	name, ip := pickHotspotIface(addr2, neigh)
	if name != "wlan1" || ip != "192.168.43.1" {
		t.Fatalf("期望 wlan1/192.168.43.1，得到 %q/%q", name, ip)
	}
}

// TestMergeClientsIgnoresHomeLAN 热点关着时，邻居表里家里 WiFi 的设备不能
// 冒出来当"热点客户端"。真机上当时列表里凭空多了 3 台家里设备。
func TestMergeClientsIgnoresHomeLAN(t *testing.T) {
	cfg := LoadConfig(filepath.Join(t.TempDir(), "config.json"))
	svc := NewService(cfg, true)

	raw := RawClients{Neigh: []NeighEntry{
		{IP: "192.168.0.1", MAC: "48:5f:08:28:07:dc", Iface: "wlan0"},
		{IP: "192.168.0.103", MAC: "f0:6e:0b:d3:8c:30", Iface: "wlan0"},
		{IP: "192.168.43.12", MAC: "aa:bb:cc:dd:ee:01", Iface: "wlan1"},
	}}

	// 认不出热点口：只有名字像热点口的 wlan1 那条留下
	list, _ := svc.mergeClients(raw, "", "")
	if len(list) != 1 || !strings.EqualFold(list[0].MAC, "aa:bb:cc:dd:ee:01") {
		t.Fatalf("热点关着时不该出现家里设备，得到 %d 台：%+v", len(list), list)
	}

	// 认得出 wlan1：只保留该口上的邻居
	list, _ = svc.mergeClients(raw, "wlan1", "")
	if len(list) != 1 || !strings.EqualFold(list[0].MAC, "aa:bb:cc:dd:ee:01") {
		t.Fatalf("应只保留 wlan1 上的邻居，得到 %d 台", len(list))
	}
}

// TestMergeClientsDropsOwnAP 热点口自己的 MAC 被 station dump 列成一台设备时，
// 不能在列表里出现，更不能触发"新设备接入"推送。
func TestMergeClientsDropsOwnAP(t *testing.T) {
	cfg := LoadConfig(filepath.Join(t.TempDir(), "config.json"))
	svc := NewService(cfg, true)
	self := "fe:5b:2c:c1:c8:50"
	raw := RawClients{
		Stations: []Station{{MAC: self}, {MAC: "aa:bb:cc:dd:ee:02"}},
	}
	list, _ := svc.mergeClients(raw, "wlan1", self)
	if len(list) != 1 || !strings.EqualFold(list[0].MAC, "aa:bb:cc:dd:ee:02") {
		t.Fatalf("自身 MAC 应被剔除，得到 %d 台：%+v", len(list), list)
	}
	if _, ok := svc.firstSeen[strings.ToLower(self)]; ok {
		t.Error("自身 MAC 不该进 firstSeen（会推一次假接入）")
	}
}

// TestSoftapStartFailed 这个命令失败时退出码依然是 0，只能看文字。
// 漏判的后果是面板显示"开启成功"，实际热点没起来。
func TestSoftapStartFailed(t *testing.T) {
	bad := []string{
		"Soft AP failed to start. Please check config parameters",
		"ERROR: something wrong",
	}
	for _, s := range bad {
		if !softapStartFailed(s) {
			t.Errorf("应判为失败：%q", s)
		}
	}
	good := []string{"Soft AP started successfully", "", "started"}
	for _, s := range good {
		if softapStartFailed(s) {
			t.Errorf("不该判为失败：%q", s)
		}
	}
}

// 热点被系统「无客户端自动关闭」关掉后，面板必须能重新探到关闭。
// 旧实现把探测结果永久缓存，"热点已停但面板说开着、点开启回已在运行"。
func TestHotspotActiveCacheExpires(t *testing.T) {
	old := hotspotActiveTTL
	hotspotActiveTTL = 30 * time.Millisecond
	defer func() { hotspotActiveTTL = old }()

	s := &Service{mock: true}
	s.markHotspot(true)
	if !s.HotspotActive() {
		t.Fatal("刚标记为开，应该返回开")
	}
	s.mockActive = false
	if !s.HotspotActive() {
		t.Fatal("TTL 内应该吃缓存，仍返回开")
	}
	time.Sleep(60 * time.Millisecond)
	if s.HotspotActive() {
		t.Fatal("TTL 过期后应重新探测，返回关")
	}
}
