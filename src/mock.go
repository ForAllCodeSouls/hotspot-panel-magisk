package main

import (
	"math"
	"time"
)

func mockCaps() Caps {
	caps := Caps{
		Backend: "mock",
		UID:     0,
		Model:   "Pixel 7",
		Brand:   "Google",
		Android: "14",
		SDK:     "34",
		Iface:   "softap0",
		IfaceIP: "192.168.43.1",
		Level:   "root",
		Notes:   []string{"mock 模式：不执行任何真实命令，仅用于界面预览与自测"},
	}
	caps.Capabilities = Capabilities{
		ReadWifi:         true,
		ToggleHotspot:    true,
		Configure:        true,
		ListClients:      true,
		KickClient:       true,
		RateLimit:        true,
		LimitUp:          true,
		BlockMAC:         true,
		PerClientTraffic: true,
		SystemStats:      true,
	}
	caps.Checks = []Check{
		{Label: "cmd wifi status", OK: true, Detail: "Wifi is enabled"},
		{Label: "dumpsys tethering", OK: true, Detail: "Tethering active"},
		{Label: "iw dev", OK: true, Detail: "phy0"},
		{Label: "iptables", OK: true, Detail: "chain INPUT"},
	}
	return caps
}

func mockSnapshot(s *Service, now time.Time) map[string]any {
	t := float64(now.Unix())
	down := int64(4.2e6 + 2.1e6*math.Sin(t/9.0))
	up := int64(1.3e6 + 0.6e6*math.Sin(t/7.0+1.0))
	if down < 0 {
		down = 0
	}
	if up < 0 {
		up = 0
	}

	var chartRx, chartTx []int64
	var chartN []int
	for i := 29; i >= 0; i-- {
		tt := t - float64(i)*2
		d := int64(4.2e6 + 2.1e6*math.Sin(tt/9.0))
		u := int64(1.3e6 + 0.6e6*math.Sin(tt/7.0+1.0))
		if d < 0 {
			d = 0
		}
		if u < 0 {
			u = 0
		}
		chartTx = append(chartTx, d)
		chartRx = append(chartRx, u)
		chartN = append(chartN, 3)
	}

	uptime := int64(now.Sub(s.since).Seconds())
	if s.since.IsZero() {
		s.since = now.Add(-2 * time.Hour)
		uptime = int64(now.Sub(s.since).Seconds())
	}

	ssid := s.cfg.Hotspot.SSID
	if ssid == "" {
		ssid = "MockAP"
	}

	hot := Hotspot{
		Active:   boolPtr(true),
		Iface:    "softap0",
		IP:       "192.168.43.1",
		SSID:     ssid,
		Band:     "2.4 GHz",
		Security: s.cfg.Hotspot.Security,
		Clients:  3,
		UptimeS:  int64Ptr(uptime),
		Sys: &SoftapDetail{
			SSID:         ssid,
			Band:         "2.4 GHz",
			BandCode:     1,
			Security:     s.cfg.Hotspot.Security,
			SecCode:      1,
			Pass:         mockPass(),
			HasPass:      true,
			Channel:      6,
			MaxClients:   8,
			AutoShutdown: true,
			ShutdownSec:  300,
			Source:       "xml",
			Fingerprint:  "9f2c1a3b",
		},
		Total: Total{
			RxBps:   int64Ptr(up),
			TxBps:   int64Ptr(down),
			RxTotal: int64Ptr(3_812_000_000),
			TxTotal: int64Ptr(9_240_000_000),
		},
	}

	clients := []Client{
		{
			MAC: "3c:5a:b4:11:22:33", IP: "192.168.43.101", Hostname: "MacBook-Pro",
			Vendor: "Google", Iface: "softap0", State: "online",
			RSSI: intPtr(-52), SignalBars: intPtr(4),
			OnlineS: int64Ptr(int64(41 * 60)), InactiveMS: intPtr(120),
			RxBps: int64Ptr(360_000), TxBps: int64Ptr(2_150_000),
			RxTotal: int64Ptr(420_000_000), TxTotal: int64Ptr(2_100_000_000),
			Blocked: s.cfg.IsBlocked("3c:5a:b4:11:22:33"),
		},
		{
			MAC: "34:ce:00:aa:bb:cc", IP: "192.168.43.102", Hostname: "Redmi-K60",
			Vendor: "Xiaomi", Iface: "softap0", State: "online",
			RSSI: intPtr(-67), SignalBars: intPtr(3),
			OnlineS: int64Ptr(int64(23 * 60)), InactiveMS: intPtr(2_400),
			RxBps: int64Ptr(180_000), TxBps: int64Ptr(1_020_000),
			RxTotal: int64Ptr(210_000_000), TxTotal: int64Ptr(880_000_000),
			Blocked: s.cfg.IsBlocked("34:ce:00:aa:bb:cc"),
		},
		{
			MAC: "f0:18:98:55:66:77", IP: "192.168.43.103", Hostname: "iPad-Air",
			Vendor: "Apple", Iface: "softap0", State: "online",
			RSSI: intPtr(-78), SignalBars: intPtr(2),
			OnlineS: int64Ptr(int64(6 * 60)), InactiveMS: intPtr(8_200),
			RxBps: int64Ptr(60_000), TxBps: int64Ptr(310_000),
			RxTotal: int64Ptr(40_000_000), TxTotal: int64Ptr(160_000_000),
			Blocked: s.cfg.IsBlocked("f0:18:98:55:66:77"),
		},
	}
	for i := range clients {
		clients[i].Name = s.cfg.NameOf(clients[i].MAC)
		if spec, ok := s.cfg.Limits[clients[i].MAC]; ok {
			clients[i].LimitDownKbps = spec.DownKbps
			clients[i].LimitUpKbps = spec.UpKbps
		}
	}
	// 演示"新设备"标签：iPad 视为 3 分钟前接入
	clients[2].IsNew = true
	clients[2].FirstSeenS = int64Ptr(180)
	clients[0].FirstSeenS = int64Ptr(2 * 3600)
	clients[1].FirstSeenS = int64Ptr(40 * 60)

	// mock 里关闭热点后要让状态自洽，否则演示"关闭"看不出效果
	if !s.mockActive {
		hot.Active = boolPtr(false)
		hot.Clients = 0
		hot.UptimeS = int64Ptr(0)
		hot.Total = Total{}
		clients = []Client{}
		down, up = 0, 0
	}

	device := Device{
		Model: "Pixel 7", Brand: "Google", Android: "14", SDK: "34",
		Battery: Battery{
			Percent: intPtr(76), Temperature: floatPtr(31.4), VoltageMV: intPtr(4021),
			Status: "充电中", Charging: boolPtr(true),
		},
		Memory:  Memory{TotalMB: intPtr(7640), UsedMB: intPtr(5020), AvailMB: intPtr(2620), Percent: floatPtr(65.7)},
		Storage: Storage{TotalGB: floatPtr(128.0), UsedGB: floatPtr(84.3), Percent: intPtr(66)},
		CPU:     CPU{Cores: 8, AvgMHz: intPtr(1420), MaxMHz: intPtr(2800), PerCoreMHz: []int{1200, 1800, 2800, 2400, 1400, 900, 1200, 1700}},
		Thermal: Thermal{Max: floatPtr(38.6), Hottest: "cpu-1-0", Zones: []ThermalZone{
			{Zone: "cpu-1-0", Temp: 38.6},
			{Zone: "battery", Temp: 31.4},
			{Zone: "gpu", Temp: 35.2},
		}},
		Load: Load{Load1: floatPtr(2.34), Load5: floatPtr(1.88), Load15: floatPtr(1.62), UptimeS: int64Ptr(int64(3*24*3600 + 5*3600))},
	}

	upstream := Upstream{
		Type: "wifi",
		Wifi: WifiUp{
			SSID: "Home-5G", RSSI: intPtr(-48), LinkMbps: intPtr(780), FreqMHz: intPtr(5180),
			Band: "5 GHz", Enabled: boolPtr(true),
		},
		Cellular: Cellular{NetworkType: "5G", Operator: "CHN-UNICOM", Level: intPtr(4), Dbm: intPtr(-76)},
	}

	// mock 里也要有流量账：e2e 断言「设备行带今日用量」时不能是空的
	apply := []struct {
		i        int
		up, down int64
	}{{0, 42_300_000, 610_000_000}, {1, 18_400_000, 205_000_000}, {2, 5_100_000, 62_000_000}}
	for _, a := range apply {
		if a.i < len(clients) {
			clients[a.i].TodayUp = a.up
			clients[a.i].TodayDown = a.down
			clients[a.i].TotalUp = a.up * 3
			clients[a.i].TotalDown = a.down * 3
		}
	}
	items := make([]TrafficItem, 0, len(clients))
	for _, c := range clients {
		items = append(items, TrafficItem{
			MAC: c.MAC, Name: c.Hostname,
			UpToday: c.TodayUp, DownToday: c.TodayDown,
			UpTotal: c.TotalUp, DownTotal: c.TotalDown,
			LastAt: now.Unix(),
		})
	}

	state := s.baseState(now)
	state["hotspot"] = hot
	state["device"] = device
	state["upstream"] = upstream
	state["clients"] = clients
	state["chart"] = map[string]any{"rx": chartRx, "tx": chartTx, "n": chartN}
	state["traffic"] = map[string]any{
		"date":       now.Format("2006-01-02"),
		"items":      items,
		"up_today":   int64(65_800_000),
		"down_today": int64(877_000_000),
		"installed":  true,
	}
	if s.phone != nil {
		state["phone"] = s.phone.Snapshot(s.cfg)
	}
	if s.chime != nil {
		state["chime"] = s.chime.Snapshot()
	}
	return state
}

// mockPass 给 mock 热点一个固定密码，让「读系统配置」这条链路在假数据下也有内容。
func mockPass() string {
	return "mock12345"
}
