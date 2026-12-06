package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Rate struct {
	Rx int64
	Tx int64
}

type chartPoint struct {
	At time.Time
	Rx int64
	Tx int64
	N  int
}

type Service struct {
	cfg       *Config
	col       *Collector
	mock      bool
	startedAt time.Time

	mu           sync.Mutex
	prevAt       time.Time
	prev         map[string]Counter
	rates        map[string]Rate
	clientPrevAt time.Time
	clientPrev   map[string]Counter
	clientRates  map[string]Rate
	chart        []chartPoint
	since        time.Time

	firstSeen  map[string]time.Time
	seenInit   bool
	seenPruned time.Time
	mockActive bool

	phone  *PhoneHub
	chime  *ChimeHub
	screen *ScreenHub
	scene  *SceneHub
	power  *PowerHub
	// wake 是后台防冻结（partial wakelock）。手机息屏进 suspend 后，
	// 没有它的话采集/报时/定时任务会整段停摆。
	wake *WakeLockHub
	// dev 是开发者选项 / USB 调试 / 无线调试 的开关
	dev *DevHub
	// hsActive 记住最近一次"开关热点"的结果，场景引擎靠它判断当前状态
	hsMu     sync.Mutex
	hsActive bool
	hsKnown  bool
	hsAt     time.Time

	traffic   *TrafficStore
	phoneHist *PhoneHist
	upstream  UpstreamGuard
	events    *EventLog

	// schedSig 记住「上一次下发的定时断网设备集合」，只在到点/过点时重建规则
	schedSig string

	stopMu          sync.Mutex
	autoStopAt      time.Time
	autoStopJob     *time.Timer
	autoStopWarnJob *time.Timer

	// 配额 / 超员踢人：同一设备同一天只触发一次，避免每轮重复踢
	limitMu    sync.Mutex
	quotaFired map[string]bool
	lastKick   time.Time

	qosRunMu   sync.Mutex // 串行化 tc 执行
	qosStateMu sync.Mutex // 只保护 lastQoS / qosIP
	lastQoS    map[string]string
	qosIP      map[string]string
	qosKick    chan struct{}

	blockMu sync.Mutex

	snapMu sync.Mutex
	snap   map[string]any
	snapAt time.Time

	errMu     sync.Mutex
	lastError string
}

func NewService(cfg *Config, mock bool) *Service {
	s := &Service{
		cfg:         cfg,
		mock:        mock,
		startedAt:   time.Now(),
		prev:        map[string]Counter{},
		rates:       map[string]Rate{},
		clientPrev:  map[string]Counter{},
		clientRates: map[string]Rate{},
		firstSeen:   map[string]time.Time{},
		mockActive:  true,
		qosKick:     make(chan struct{}, 1),
		lastQoS:     map[string]string{},
	}
	if !mock {
		s.col = NewCollector()
	}
	s.phone = NewPhoneHub(mock)
	if !mock {
		s.phone.SetCacheDir(cfg.PathDir())
	}
	s.wake = NewWakeLockHub(cfg.PathDir(), mock)
	s.dev = NewDevHub(mock)
	s.chime = NewChimeHub(cfg, cfg.PathDir(), mock)
	s.screen = NewScreenHub(cfg.PathDir(), mock)
	s.scene = NewSceneHub(cfg, s, mock)
	s.power = NewPowerHub(cfg, cfg.PathDir(), mock)
	s.traffic = NewTrafficStore(cfg.PathDir())
	s.events = NewEventLog(cfg.PathDir())
	s.phoneHist = NewPhoneHist(cfg.PathDir())
	// 起手就先按配置判一次：热点本来就开着的话，不用等第一轮 15 秒的
	// 场景 tick，进程一起来就把锁拿住，避免开机后那十几秒被冻。
	s.applyWake(cfg)
	go s.qosWorker()
	// 开机/启动后 15 秒把开发者调试开关按配置"维持"一次：
	// 太早的话设置服务可能还没就绪，settings put 会偶发失败。
	if !mock {
		go func() {
			time.Sleep(15 * time.Second)
			s.dev.Ensure(s.cfg)
		}()
	}
	go s.phoneLoop()
	go s.chimeLoop()
	go s.sceneLoop()
	return s
}

func (s *Service) resetPrev() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prev = map[string]Counter{}
	s.rates = map[string]Rate{}
	s.clientPrev = map[string]Counter{}
	s.clientRates = map[string]Rate{}
	s.prevAt = time.Time{}
	s.clientPrevAt = time.Time{}
}

// Snapshot 带短缓存：多个浏览器同时连着时只采集一次。
func (s *Service) Snapshot() map[string]any {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()

	ttl := time.Duration(s.cfg.PollSeconds) * time.Second
	if ttl < 2*time.Second {
		ttl = 2 * time.Second
	}
	if s.snap != nil && time.Since(s.snapAt) < ttl/2 {
		return s.snap
	}
	snap := s.build()
	s.snap = snap
	s.snapAt = time.Now()
	return snap
}

func (s *Service) build() map[string]any {
	now := time.Now()
	if s.mock {
		return mockSnapshot(s, now)
	}

	// 每轮采集先把上一轮的错误清掉：backend.error 应该描述"此刻的状态"，
	// 而不是一条历史记录。之前一次瞬时的 iptables 空操作会被当成失败留在
	// 面板上，用户看到红字却复现不了。
	s.SetErr("")

	dev := s.col.CollectDevice()
	up := s.col.CollectUpstream()

	iface, ifaceIP := s.col.HotspotIface(now)
	raw := s.col.CollectRawClients(iface)
	selfMAC := ""
	if validIface(iface) {
		selfMAC = ifaceHardwareAddr(iface)
	}
	clients, ipByMAC := s.mergeClients(raw, iface, selfMAC)

	// 认不出热点口时，只有邻居表里那个口本身长得像热点口才拿来用。
	// 否则热点关着的时候会把家里的 WiFi（wlan0）当成热点，把一屋子上网设备
	// 当成本热点的客户端。
	if !validIface(iface) && len(raw.Neigh) > 0 && hotspotIfaceName(raw.Neigh[0].Iface) {
		iface = raw.Neigh[0].Iface
		ifaceIP = ""
	}

	// 有些机型的 station dump 会把 AP 自己的接口 MAC 也列进来，形成一台「没有 IP 的幽灵设备」。
	// 它不是客户端，出现在列表里既误导又会被当成在线设备参与统计。

	counters := s.col.CollectCounters()
	s.updateRates(counters, now)
	s.updateClientRates(raw.Stations, now)

	hot := s.col.CollectHotspot(iface, ifaceIP, len(clients))
	if hot.Active != nil && *hot.Active {
		if s.since.IsZero() {
			s.since = now
		}
		uptime := int64(now.Sub(s.since).Seconds())
		hot.UptimeS = &uptime
	} else {
		s.since = time.Time{}
	}

	if rate, ok := s.rates[hot.Iface]; ok {
		hot.Total.RxBps = int64Ptr(rate.Rx)
		hot.Total.TxBps = int64Ptr(rate.Tx)
	}
	if counter, ok := counters[hot.Iface]; ok {
		hot.Total.RxTotal = int64Ptr(counter.RxBytes)
		hot.Total.TxTotal = int64Ptr(counter.TxBytes)
	}

	chart := s.pushChart(now, hot.Total, len(clients))
	s.checkSchedules(now)
	s.trackQoS(ipByMAC)

	// 流量账：先在热点接口上维护计数规则，再采样累加。
	// 规则只在「设备/IP 组合变化」时重建，平时每轮只读一次 iptables。
	if s.traffic != nil {
		if errs := s.traffic.Apply(hot.Iface, clients); len(errs) > 0 {
			s.SetErr(strings.Join(errs, "; "))
		}
		s.traffic.Sample(hot.Iface)
		s.traffic.FlushMinute(now)
		online := map[string]bool{}
		for _, c := range clients {
			if c.State == "online" {
				online[c.MAC] = true
			}
		}
		s.traffic.Decay(online)
		s.traffic.Attach(clients)
	}
	if s.events != nil {
		joins := s.events.Observe(clients, s.cfg.NamesCopy())
		s.notifyJoin(joins)
		s.notifyLeave(s.events.DrainLeaves())
		s.enforceRouterLimits(now, clients)
	}

	state := s.baseState(now)
	state["hotspot"] = hot
	if s.scene != nil {
		state["scene"] = s.scene.Snapshot()
	}
	if s.power != nil {
		state["power"] = s.power.Info()
	}
	state["device"] = dev
	state["upstream"] = up
	if clients == nil {
		// JSON 里 null 会让前端 `d.clients.length` 直接抛异常。
		clients = []Client{}
	}
	state["clients"] = clients
	state["chart"] = chart
	if s.traffic != nil {
		state["traffic"] = s.traffic.Snapshot(s.cfg.NamesCopy())
	}
	if s.phone != nil {
		state["phone"] = s.phone.Snapshot(s.cfg)
		if s.chime != nil {
			state["chime"] = s.chime.Snapshot()
		}
	}
	return state
}

func (s *Service) pushChart(now time.Time, total Total, n int) map[string]any {
	var rx, tx int64
	if total.RxBps != nil {
		rx = *total.RxBps
	}
	if total.TxBps != nil {
		tx = *total.TxBps
	}
	if len(s.chart) > 0 && now.Sub(s.chart[len(s.chart)-1].At) < 800*time.Millisecond {
		s.chart[len(s.chart)-1] = chartPoint{At: now, Rx: rx, Tx: tx, N: n}
	} else {
		s.chart = append(s.chart, chartPoint{At: now, Rx: rx, Tx: tx, N: n})
	}
	if len(s.chart) > 30 {
		s.chart = s.chart[len(s.chart)-30:]
	}

	outRx := make([]int64, len(s.chart))
	outTx := make([]int64, len(s.chart))
	outN := make([]int, len(s.chart))
	for i, p := range s.chart {
		outRx[i] = p.Rx
		outTx[i] = p.Tx
		outN[i] = p.N
	}
	return map[string]any{"rx": outRx, "tx": outTx, "n": outN}
}

func (s *Service) baseState(now time.Time) map[string]any {
	caps := Caps{}
	switch {
	case s.mock:
		caps = mockCaps()
	case s.col != nil:
		caps = s.col.caps
	}

	stopAt, stopLeft := s.autoStopState()

	return map[string]any{
		"ready": true,
		"now":   now.Unix(),
		"config": map[string]any{
			"ssid":         s.cfg.Hotspot.SSID,
			"security":     s.cfg.Hotspot.Security,
			"band":         s.cfg.Hotspot.Band,
			"auto_start":   s.cfg.AutoStart,
			"limits":       s.cfg.LimitsCopy(),
			"global_limit": s.cfg.GlobalLimitCopy(),
			"names":        s.cfg.NamesCopy(),
			"blocked":      s.cfg.BlockedCopy(),
			"has_password": s.cfg.Hotspot.Password != "",
			"poll_seconds": s.cfg.PollSeconds,
			"port":         s.cfg.Port,
		},
		"auto_stop_at":   stopAt,
		"auto_stop_in_s": stopLeft,
		"router":         s.cfg.RouterCopy(),
		"upstream":       s.UpstreamStatus(),
		"wake":           s.WakePayload(),
		"dev":            s.DevPayload(),
		"backend": map[string]any{
			"name":     "hotspotd",
			"version":  Version,
			"caps":     caps,
			"error":    s.Err(),
			"uptime_s": int64(now.Sub(s.startedAt).Seconds()),
		},
	}
}

func (s *Service) updateRates(counters map[string]Counter, now time.Time) {
	dt := now.Sub(s.prevAt).Seconds()
	if s.prevAt.IsZero() || dt <= 0 || dt > 30 {
		dt = 0
	}
	for name, cur := range counters {
		rate := Rate{}
		if old, ok := s.prev[name]; ok && dt > 0 {
			if cur.RxBytes >= old.RxBytes {
				rate.Rx = int64(float64(cur.RxBytes-old.RxBytes) / dt)
			}
			if cur.TxBytes >= old.TxBytes {
				rate.Tx = int64(float64(cur.TxBytes-old.TxBytes) / dt)
			}
		}
		s.rates[name] = rate
	}
	s.prev = counters
	s.prevAt = now
}

func (s *Service) updateClientRates(stations []Station, now time.Time) {
	cur := map[string]Counter{}
	for _, st := range stations {
		if st.RxBytes == nil || st.TxBytes == nil {
			continue
		}
		cur[st.MAC] = Counter{RxBytes: *st.RxBytes, TxBytes: *st.TxBytes}
	}
	dt := now.Sub(s.clientPrevAt).Seconds()
	if s.clientPrevAt.IsZero() || dt <= 0 || dt > 30 {
		dt = 0
	}
	for mac, c := range cur {
		rate := Rate{}
		if old, ok := s.clientPrev[mac]; ok && dt > 0 {
			if c.RxBytes >= old.RxBytes {
				rate.Rx = int64(float64(c.RxBytes-old.RxBytes) / dt)
			}
			if c.TxBytes >= old.TxBytes {
				rate.Tx = int64(float64(c.TxBytes-old.TxBytes) / dt)
			}
		}
		s.clientRates[mac] = rate
	}
	s.clientPrev = cur
	s.clientPrevAt = now
}

func (s *Service) mergeClients(raw RawClients, iface, selfMAC string) ([]Client, map[string]string) {
	byMAC := map[string]*Client{}
	ipByMAC := map[string]string{}
	defaultIface := iface

	for _, t := range raw.Tether {
		if !validMAC(t.MAC) {
			continue
		}
		byMAC[t.MAC] = &Client{
			MAC:      t.MAC,
			IP:       t.IP,
			Hostname: t.Hostname,
			Iface:    defaultIface,
			State:    "online",
		}
	}

	for _, n := range raw.Neigh {
		if !validMAC(n.MAC) {
			continue
		}
		// 邻居表是所有接口混在一起的：认不出热点口（热点关着）的时候，
		// 家里 WiFi 上的一堆设备也会在表里，不能当成本热点的客户端。
		if iface != "" {
			if n.Iface != iface {
				continue
			}
		} else if !hotspotIfaceName(n.Iface) {
			continue
		}
		if c, ok := byMAC[n.MAC]; ok {
			if c.IP == "" {
				c.IP = n.IP
			}
			if c.Iface == "" {
				c.Iface = n.Iface
			}
			continue
		}
		byMAC[n.MAC] = &Client{MAC: n.MAC, IP: n.IP, Iface: n.Iface, State: "idle"}
	}

	for _, st := range raw.Stations {
		c, ok := byMAC[st.MAC]
		if !ok {
			c = &Client{MAC: st.MAC, State: "online", Iface: defaultIface}
			byMAC[st.MAC] = c
		}
		c.RSSI = st.RSSI
		c.InactiveMS = st.InactiveMS
		if st.ConnectedS != nil {
			seconds := int64(*st.ConnectedS)
			c.OnlineS = &seconds
		}
		c.RxTotal = st.RxBytes
		c.TxTotal = st.TxBytes
	}

	// 幽灵 AP 条目必须在这里就剔掉：markSeen 会发"新设备接入"推送，
	// 如果等 mergeClients 之后再 dropClientMO，就等于先推一次假接入再删掉。
	// 真机上 wlan1 自己的 MAC（fe:5b:2c:…）每轮都被 station dump 列成一台设备。
	var list []Client
	for mac, c := range byMAC {
		if selfMAC != "" && strings.EqualFold(mac, selfMAC) {
			continue
		}
		c.Vendor = vendorOf(mac)
		c.SignalBars = signalBars(c.RSSI)
		c.Name = s.cfg.NameOf(mac)
		s.markSeen(c, mac)
		if rate, ok := s.clientRates[mac]; ok {
			c.RxBps = int64Ptr(rate.Rx)
			c.TxBps = int64Ptr(rate.Tx)
		}
		c.Blocked = s.cfg.IsBlocked(mac)
		if spec, ok := s.cfg.LimitFor(mac); ok {
			c.LimitDownKbps = spec.DownKbps
			c.LimitUpKbps = spec.UpKbps
		}
		if c.IP != "" {
			ipByMAC[mac] = c.IP
		}
		list = append(list, *c)
	}
	sort.Slice(list, func(i, j int) bool {
		oi, oj := ipOrder(list[i].IP), ipOrder(list[j].IP)
		if oi != oj {
			return oi < oj
		}
		return list[i].MAC < list[j].MAC
	})
	s.seenInit = true
	s.pruneSeen()
	return list, ipByMAC
}

// newClientWindow 内接入的设备在面板上标记为"新"。
const newClientWindow = 10 * time.Minute

// markSeen 维护设备首次出现时间：首轮采样把已有设备视为常驻，之后新 MAC 才提示。
func (s *Service) markSeen(c *Client, mac string) {
	now := time.Now()
	if first, ok := s.firstSeen[mac]; ok {
		seconds := int64(now.Sub(first).Seconds())
		if seconds < 0 {
			seconds = 0
		}
		c.FirstSeenS = &seconds
		c.IsNew = now.Sub(first) < newClientWindow
		return
	}
	if !s.seenInit {
		s.firstSeen[mac] = now.Add(-2 * time.Hour)
		seconds := int64(7200)
		c.FirstSeenS = &seconds
		return
	}
	s.firstSeen[mac] = now
	seconds := int64(0)
	c.FirstSeenS = &seconds
	c.IsNew = true
	log.Printf("新设备接入 %s hostname=%s ip=%s", mac, c.Hostname, c.IP)
}

// pruneSeen 防止 firstSeen 无限增长：超过 256 条时清掉 24 小时前的记录。
func (s *Service) pruneSeen() {
	if len(s.firstSeen) <= 256 {
		return
	}
	now := time.Now()
	if !s.seenPruned.IsZero() && now.Sub(s.seenPruned) < 5*time.Minute {
		return
	}
	s.seenPruned = now
	for mac, first := range s.firstSeen {
		if now.Sub(first) > 24*time.Hour {
			delete(s.firstSeen, mac)
		}
	}
}

func ipOrder(ip string) int {
	if !validIP(ip) {
		return 1 << 30
	}
	value := 0
	for _, part := range strings.Split(ip, ".") {
		n, _ := atoi(part)
		value = value*256 + n
	}
	return value
}

// ---------------------------------------------------------------- actions

func (s *Service) StartHotspot(hc HotspotConfig) (string, error) {
	if s.mock {
		s.cfg.Hotspot = hc
		s.mockActive = true
		_ = s.cfg.Save()
		s.markHotspot(true)
		return "mock: 热点已开启", nil
	}
	out, err := s.startHotspot(hc)
	// 接口名要重新探：热点口的探测结果是有缓存的，开热点前那次"没探到"
	// 会让后续策略下发误判成"未识别热点接口"。
	if s.col != nil {
		s.col.InvalidateHotspotIface()
	}
	if err == nil {
		s.markHotspot(true)
	}
	return out, err
}

// CurrentHotspotConfig 决定"这次开热点用什么参数"。
//
// 面板里设过就用面板的；没设过就沿用系统当前的 SoftAp 配置。
// 真机上最常见的就是"用户从没在面板里填过 SSID，热点是手机自己开的"，
// 场景一触发 start-softap "" 直接报"热点名称不能为空"——错误信息是对的，
// 但对用户毫无帮助，所以这里必须先自己找一份能用的配置。
func (s *Service) CurrentHotspotConfig() HotspotConfig {
	hc := s.cfg.HotspotCopy()
	if strings.TrimSpace(hc.SSID) != "" {
		return hc
	}
	if s.mock {
		return hc
	}
	sys := readSoftapXML()
	if sys == nil || strings.TrimSpace(sys.SSID) == "" {
		sys = parseSoftapDetail(runText("dumpsys wifi", 12*time.Second))
	}
	if sys == nil || strings.TrimSpace(sys.SSID) == "" {
		return hc
	}
	hc.SSID = sys.SSID
	switch sys.Security {
	case "wpa3":
		hc.Security = "wpa3"
	case "open", "":
		hc.Security = "open"
	default:
		hc.Security = "wpa2"
	}
	if hc.Security != "open" {
		if sys.Pass == "" {
			// 拿不到明文密码就别装 WPA，宁可开个开放热点也别起不来
			hc.Security = "open"
			hc.Password = ""
		} else {
			hc.Password = sys.Pass
		}
	}
	switch sys.BandCode {
	case 2:
		hc.Band = "5"
	case 3:
		hc.Band = "6"
	default:
		hc.Band = "2"
	}
	return hc
}

func (s *Service) StopHotspot() (string, error) {
	s.cancelAutoStop()
	if s.mock {
		s.mockActive = false
		s.markHotspot(false)
		return "mock: 热点已关闭", nil
	}
	out, err := s.stopHotspot()
	if s.col != nil {
		s.col.InvalidateHotspotIface()
	}
	if err == nil {
		s.markHotspot(false)
	}
	return out, err
}

func (s *Service) RestartHotspot(hc *HotspotConfig) (string, error) {
	target := s.cfg.Hotspot
	if hc != nil {
		target = *hc
	}
	// 用底层 stop，不经过 StopHotspot，避免"仅重启"顺手把定时关闭计划取消
	if s.mock {
		s.mockActive = false
	} else if _, err := s.stopHotspot(); err != nil {
		// 热点本来没开时 stop 会报错，不阻断重启
	}
	time.Sleep(1200 * time.Millisecond)
	return s.StartHotspot(target)
}

func (s *Service) Kick(mac string) (string, error) {
	if s.mock {
		return "mock: 已断开 " + mac, nil
	}
	return s.kickClient(mac)
}

func (s *Service) SetLimit(mac string, down, up int) error {
	if !validMAC(mac) {
		return errorf("MAC 格式不正确")
	}
	if down < 0 || up < 0 {
		return errorf("限速值不能为负")
	}
	if down > 1000000 || up > 1000000 {
		return errorf("单设备限速上限 1000000 kbps")
	}
	s.cfg.SetLimitSpec(mac, down, up)
	if err := s.cfg.Save(); err != nil {
		return err
	}
	s.invalidateSnapshot()
	if s.mock {
		return nil
	}
	if !s.col.caps.Capabilities.RateLimit {
		return errorf("当前权限不支持限速（需要 root + tc），配置已保存但未下发")
	}
	if errs := s.applyQoSSafe(s.clientIPMap()); len(errs) > 0 {
		return errorf(strings.Join(errs, "; "))
	}
	return nil
}

func (s *Service) clientIPMap() map[string]string {
	out := map[string]string{}
	snap := s.Snapshot()
	if clients, ok := snap["clients"].([]Client); ok {
		for _, c := range clients {
			if c.IP != "" {
				out[c.MAC] = c.IP
			}
		}
	}
	return out
}

func (s *Service) SetBlock(mac string, blocked bool) error {
	if !validMAC(mac) {
		return errorf("MAC 格式不正确")
	}
	s.cfg.SetBlocked(mac, blocked)
	if err := s.cfg.Save(); err != nil {
		return err
	}
	s.invalidateSnapshot()
	if s.mock {
		return nil
	}
	if !s.col.caps.Capabilities.BlockMAC {
		return errorf("当前环境 iptables 不可用，封禁已记录但未生效")
	}
	// 统一走 HSP_ACL。老链 HOTSPOT_BLOCK 只在 v1.10 之前用过，现在由
	// applyRouterPolicy 顺手摘掉挂载，两条链各拦一半的问题不再出现。
	if err := s.SetRouter(s.cfg.RouterCopy()); err != nil {
		return err
	}
	return nil
}

// SetName 保存设备备注名，空字符串表示清除备注。
func (s *Service) SetName(mac, name string) error {
	if !validMAC(mac) {
		return errorf("MAC 格式不正确")
	}
	name = strings.TrimSpace(name)
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	if len([]rune(name)) > 24 {
		return errorf("备注最多 24 个字")
	}
	s.cfg.SetName(mac, name)
	if err := s.cfg.Save(); err != nil {
		return err
	}
	s.invalidateSnapshot()
	return nil
}

// SetGlobalLimit 给当前已连接的所有设备统一下发同一组限速；0/0 表示全部取消。
func (s *Service) SetGlobalLimit(down, up int) (string, error) {
	if down < 0 || up < 0 {
		return "", errorf("限速值不能为负")
	}
	if down > 1000000 || up > 1000000 {
		return "", errorf("限速上限 1000000 kbps")
	}
	if down == 0 && up == 0 {
		s.cfg.ClearLimitSpecs()
		s.cfg.SetGlobalLimitSpec(LimitSpec{})
	} else {
		s.cfg.SetGlobalLimitSpec(LimitSpec{DownKbps: down, UpKbps: up})
		clients := s.currentClients()
		for _, c := range clients {
			s.cfg.SetLimitSpec(c.MAC, down, up)
		}
		if len(clients) == 0 {
			// 先把规则落盘，否则提示"已保存"是假的；等设备接入时由 trackQoS 补下发
			if err := s.cfg.Save(); err != nil {
				return "", err
			}
			s.invalidateSnapshot()
			return "当前没有在线设备，规则已保存，设备接入后自动生效", nil
		}
	}
	if err := s.cfg.Save(); err != nil {
		return "", err
	}
	s.invalidateSnapshot()
	if s.mock {
		return "mock: 全局限速已下发", nil
	}
	if !s.col.caps.Capabilities.RateLimit {
		return "", errorf("当前权限不支持限速（需要 root + tc），规则已保存但未下发")
	}
	if errs := s.applyQoSSafe(s.clientIPMap()); len(errs) > 0 {
		return "", errorf(strings.Join(errs, "; "))
	}
	return "", nil
}

func (s *Service) currentClients() []Client {
	snap := s.Snapshot()
	clients, _ := snap["clients"].([]Client)
	return clients
}

// ScheduleAutoStop 设定 N 分钟后自动关闭热点；minutes <= 0 表示取消。
func (s *Service) ScheduleAutoStop(minutes int) error {
	if minutes < 0 {
		return errorf("分钟数不能为负")
	}
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	if s.autoStopJob != nil {
		s.autoStopJob.Stop()
		s.autoStopJob = nil
	}
	if s.autoStopWarnJob != nil {
		s.autoStopWarnJob.Stop()
		s.autoStopWarnJob = nil
	}
	if minutes == 0 {
		s.autoStopAt = time.Time{}
		return nil
	}
	if minutes > 720 {
		return errorf("最长支持 720 分钟（12 小时）")
	}
	s.autoStopAt = time.Now().Add(time.Duration(minutes) * time.Minute)
	// 提前一分钟打声招呼：热点在别人正在用的时候突然断，比提前说一句招人烦得多。
	if minutes >= 2 {
		s.autoStopWarnJob = time.AfterFunc(time.Duration(minutes-1)*time.Minute, func() {
			s.stopMu.Lock()
			s.autoStopWarnJob = nil
			s.stopMu.Unlock()
			s.scene.Speak("提示：热点还有 1 分钟就要关闭了")
			title, body := "热点即将关闭", "按定时计划，热点还有 1 分钟关闭"
			for _, r := range sendNotifications(s.cfg.NotifyCopy(), title, body) {
				if !r.OK {
					log.Printf("定时关闭提醒发送失败：%s %s", r.Label, r.Error)
				}
			}
		})
	}
	s.autoStopJob = time.AfterFunc(time.Duration(minutes)*time.Minute, func() {
		s.stopMu.Lock()
		s.autoStopAt = time.Time{}
		s.autoStopJob = nil
		s.stopMu.Unlock()
		if _, err := s.StopHotspot(); err != nil {
			log.Printf("定时关闭热点失败：%v", err)
		} else {
			log.Printf("已按定时计划关闭热点")
			s.scene.AnnounceManual(false)
		}
		s.invalidateSnapshot()
	})
	return nil
}

func (s *Service) autoStopState() (int64, int64) {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	if s.autoStopAt.IsZero() {
		return 0, 0
	}
	left := int64(time.Until(s.autoStopAt).Seconds())
	if left < 0 {
		left = 0
	}
	return s.autoStopAt.Unix(), left
}

func (s *Service) cancelAutoStop() {
	s.stopMu.Lock()
	if s.autoStopJob != nil {
		s.autoStopJob.Stop()
		s.autoStopJob = nil
	}
	if s.autoStopWarnJob != nil {
		s.autoStopWarnJob.Stop()
		s.autoStopWarnJob = nil
	}
	s.autoStopAt = time.Time{}
	s.stopMu.Unlock()
}

// applyQoSSafe 串行化 tc 操作：两次下发若并发执行会互相清掉对方刚建好的规则。
func (s *Service) applyQoSSafe(ipByMAC map[string]string) []string {
	s.qosRunMu.Lock()
	defer s.qosRunMu.Unlock()
	s.qosStateMu.Lock()
	s.lastQoS = cloneIPMap(ipByMAC)
	s.qosStateMu.Unlock()
	return s.applyQoS(ipByMAC)
}

func cloneIPMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for mac, ip := range in {
		out[mac] = ip
	}
	return out
}

// trackQoS 发现限速设备的 IP 变了（DHCP 续租或重连）就排一次重建任务。
// 这里只做比对和投递，绝不持 tc 锁，否则采集会被一条慢命令卡住十几秒。
func (s *Service) trackQoS(ipByMAC map[string]string) {
	if s.mock || s.col == nil || s.cfg.LimitCount() == 0 {
		return
	}
	if !s.col.caps.Capabilities.RateLimit {
		return
	}
	s.qosStateMu.Lock()
	changed := false
	for mac, spec := range s.cfg.LimitsCopy() {
		if spec.DownKbps <= 0 && spec.UpKbps <= 0 {
			continue
		}
		if s.lastQoS[mac] != ipByMAC[mac] {
			changed = true
			break
		}
	}
	if changed {
		s.qosIP = cloneIPMap(ipByMAC)
	}
	s.qosStateMu.Unlock()
	if !changed {
		return
	}
	// 队列满就丢弃本次：worker 手上那轮读的是最新 qosIP，结果等价
	select {
	case s.qosKick <- struct{}{}:
	default:
	}
}

func (s *Service) qosWorker() {
	for range s.qosKick {
		s.qosStateMu.Lock()
		ip := cloneIPMap(s.qosIP)
		s.qosStateMu.Unlock()
		if len(ip) == 0 {
			continue
		}
		if errs := s.applyQoSSafe(ip); len(errs) > 0 {
			msg := strings.Join(errs, "; ")
			s.SetErr(msg)
			log.Printf("按 IP 变化重建限速失败：%s", msg)
		}
	}
}

// SetErr / Err 保护最近一次下发错误，采集与动作在并发读写这个字段。
func (s *Service) SetErr(msg string) {
	s.errMu.Lock()
	s.lastError = msg
	s.errMu.Unlock()
}

func (s *Service) Err() string {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.lastError
}

func (s *Service) Reapply() {
	if s.mock || s.col == nil {
		return
	}
	if s.col.caps.Capabilities.RateLimit && s.cfg.LimitCount() > 0 {
		if errs := s.applyQoSSafe(s.clientIPMap()); len(errs) > 0 {
			s.SetErr(strings.Join(errs, "; "))
		}
	}
	if errs := s.applyRouterPolicy(); len(errs) > 0 {
		s.SetErr(strings.Join(errs, "; "))
	}
}

// notifyJoin 有新设备连上时推一条系统通知。默认开，可在面板关掉。
// pushNotice 把一条消息送到所有启用的通道。
//
// 以前"新设备接入"直接写死 notifyAndroid，绕过了用户自己配的 ntfy/Telegram/
// webhook：没装 APK、或者开了勿扰，就一条都收不到，看着像功能坏了。
// 现在统一走这里，一个通道都没启用时才退回系统通知。
func (s *Service) pushNotice(title, body string) {
	res := sendNotifications(s.cfg.NotifyCopy(), title, body)
	if len(res) == 0 {
		if err := notifyAndroid(title, body); err != nil {
			log.Printf("系统通知发送失败：%v", err)
		}
		return
	}
	for _, r := range res {
		if !r.OK {
			log.Printf("通知发送失败 [%s]：%s", r.Label, r.Error)
		}
	}
}

// deviceLabel 给设备起个能认得出的名字：用户起的别名 > 主机名 > 厂商 > MAC。
func deviceLabel(ev Event) string {
	if ev.Name != "" {
		return ev.Name
	}
	if v := vendorOf(ev.MAC); v != "" {
		return v
	}
	return "未知设备"
}

func (s *Service) notifyJoin(joins []Event) {
	if len(joins) == 0 || !s.cfg.RouterCopy().NotifyJoin {
		return
	}
	for _, ev := range joins {
		body := fmt.Sprintf("%s 连上了热点（%s）", deviceLabel(ev), ev.MAC)
		if ev.IP != "" {
			body += " · " + ev.IP
		}
		s.pushNotice("新设备接入", body)
	}
}

// notifyLeave 设备断开。默认关：家里进进出出的人多，开着会一直响。
func (s *Service) notifyLeave(leaves []Event) {
	if len(leaves) == 0 || !s.cfg.RouterCopy().NotifyLeave {
		return
	}
	for _, ev := range leaves {
		body := fmt.Sprintf("%s 断开了热点（%s）", deviceLabel(ev), ev.MAC)
		if ev.IP != "" {
			body += " · " + ev.IP
		}
		s.pushNotice("设备断开", body)
	}
}

func errorf(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}

// invalidateSnapshot 让下一次 Snapshot 重新采集，动作下发后立即生效。
func (s *Service) invalidateSnapshot() {
	s.snapMu.Lock()
	s.snap = nil
	s.snapMu.Unlock()
}

// Diag 生成纯文本诊断报告：贴回聊天就能定位绝大多数"某个功能不生效"的问题。
func (s *Service) Diag() string {
	var b strings.Builder
	now := time.Now()
	fmt.Fprintf(&b, "热点控制台诊断包 v%s\n", Version)
	fmt.Fprintf(&b, "生成时间：%s\n", now.Format("2006-01-02 15:04:05"))

	caps := Caps{}
	switch {
	case s.mock:
		caps = mockCaps()
		b.WriteString("运行模式：mock（未执行真实命令，下面的检测项不代表真机结论）\n")
	case s.col != nil:
		caps = s.col.caps
	}
	fmt.Fprintf(&b, "设备：%s / Android %s (API %s)\n",
		strings.TrimSpace(caps.Brand+" "+caps.Model), caps.Android, caps.SDK)
	fmt.Fprintf(&b, "权限：level=%s uid=%d 热点接口=%s ip=%s\n", caps.Level, caps.UID, caps.Iface, caps.IfaceIP)

	b.WriteString("\n[能力检查]\n")
	for _, check := range caps.Checks {
		mark := "OK  "
		if !check.OK {
			mark = "FAIL"
		}
		fmt.Fprintf(&b, "  %s %s：%s\n", mark, check.Label, check.Detail)
	}
	if len(caps.Notes) > 0 {
		b.WriteString("\n[说明]\n")
		for _, note := range caps.Notes {
			fmt.Fprintf(&b, "  - %s\n", note)
		}
	}

	if s.mock {
		s.writeDiagConfig(&b, true)
		b.WriteString("\n（mock 模式跳过内核、命令与规则探测）\n")
		return b.String()
	}

	b.WriteString("\n[内核模块]\n")
	for _, mod := range []string{
		"sch_htb", "sch_ingress", "cls_flower", "cls_u32",
		"xt_mac", "iptable_filter", "nf_tables",
	} {
		state := "缺失"
		if fileExists("/sys/module/" + mod) {
			state = "已加载"
		}
		fmt.Fprintf(&b, "  %-16s %s\n", mod, state)
	}

	b.WriteString("\n[工具版本]\n")
	for _, item := range []struct{ name, cmd string }{
		{"iptables", "iptables -V"},
		{"tc", "tc -V"},
		{"ip", "ip -V 2>&1 || toybox ip -V 2>&1"},
		{"iw", "iw --version 2>&1 || iw help 2>&1 | head -n1"},
	} {
		fmt.Fprintf(&b, "  %-9s %s\n", item.name, firstLine(runText(item.cmd, 4*time.Second)))
	}

	b.WriteString("\n[命令可用性]\n")
	for _, cmd := range []string{"cmd wifi", "dumpsys", "ip", "iw", "iptables", "tc", "ip neigh"} {
		// command -v 只认单个词，带子命令的项按首个词探测
		bin := strings.Fields(cmd)[0]
		where := "未找到"
		if out := strings.TrimSpace(runText("command -v "+bin+" 2>/dev/null | head -n1", 3*time.Second)); out != "" {
			where = out
		}
		fmt.Fprintf(&b, "  %-10s %s\n", cmd, where)
	}

	iface := s.ifaceName()
	b.WriteString("\n[当前规则]\n")
	fmt.Fprintf(&b, "  接口：%s\n", iface)
	block := runText("iptables -t filter -L HOTSPOT_BLOCK -n 2>&1 | head -n 20", 5*time.Second)
	fmt.Fprintf(&b, "  HOTSPOT_BLOCK：\n%s\n", indent(block, "    "))
	if validIface(iface) {
		qdisc := runText("tc qdisc show dev "+shellQuote(iface)+" 2>&1", 5*time.Second)
		fmt.Fprintf(&b, "  tc qdisc：\n%s\n", indent(qdisc, "    "))
	}

	s.writeDiagConfig(&b, true)
	return b.String()
}

// writeDiagConfig 输出配置摘要（密码打码）与最近的运行日志。
// mock 模式也会调用，方便在没有真机时自检。
func (s *Service) writeDiagConfig(b *strings.Builder, withLog bool) {
	b.WriteString("\n[配置]\n")
	def := s.cfg.Hotspot
	fmt.Fprintf(b, "  SSID=%q security=%s band=%s 密码=%s\n",
		def.SSID, def.Security, def.Band, maskPassword(def.Password))
	fmt.Fprintf(b, "  限速设备=%d 封禁设备=%d 采样间隔=%ds 开机自启热点=%s\n",
		s.cfg.LimitCount(), len(s.cfg.BlockedCopy()), s.cfg.PollSeconds, boolCN(s.cfg.AutoStart))
	if !withLog {
		return
	}

	b.WriteString("\n[后台日志 40 行]\n")
	if data, err := os.ReadFile(filepath.Join(DataDir, "hotspotd.log")); err == nil {
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		if len(lines) > 40 {
			lines = lines[len(lines)-40:]
		}
		fmt.Fprintf(b, "%s\n", indent(strings.Join(lines, "\n"), "  "))
	} else {
		fmt.Fprintf(b, "  读取失败：%v\n", err)
	}
}

func indent(text, prefix string) string {
	if strings.TrimSpace(text) == "" {
		return prefix + "（空）"
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}

func maskPassword(password string) string {
	runes := []rune(password)
	if len(runes) == 0 {
		return "（未设置）"
	}
	if len(runes) <= 2 {
		return "**"
	}
	return string(runes[0]) + strings.Repeat("*", len(runes)-2) + string(runes[len(runes)-1])
}

// phoneLoop 每 5 秒看一次电量：执行充电保护，并按分级阈值决定要不要发通知。
//
// 原来是 30 秒一轮，两个问题：一是充电保护的动作最多晚 30 秒，冷却设 1 分钟时
// 误差能到一半；二是 ticker 是定速的，某一轮慢了就把后面的 tick 丢掉，真机上
// 出现过"冷却早到期、状态却没动"——实际是轮询线程卡了一分多钟。现在 5 秒一轮，
// 单轮成本是一次 dumpsys（约 300ms），电池层面完全负担得起。
func (s *Service) phoneLoop() {
	if s.phone == nil {
		return
	}
	// 启动后先等一轮，避免开机时 dumpsys 还没就绪
	time.Sleep(10 * time.Second)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		s.phone.Tick(s.cfg)
		s.samplePhone()
		// 5 秒一次心跳，比场景循环的 15 秒更细：一旦系统把进程冻住，
		// 这里的心跳间隔会立刻暴露，面板上的"冻结次数/最长停摆"就是它。
		if s.wake != nil {
			s.wake.Beat(time.Now())
		}
	}
}

// samplePhone 每分钟记一个点，给"昨晚为什么掉电"这种问题留证据。
func (s *Service) samplePhone() {
	if s.phoneHist == nil || s.phone == nil {
		return
	}
	b := s.phone.LastBattery()
	if !b.OK {
		return
	}
	charging := b.Status == 2 || b.Status == 5
	s.phoneHist.Add(time.Now(), b.Level, b.TempC, s.phone.CachedSignal(), charging)
}

// chimeLoop 每 5 秒看一次表：整点误差控制在 5 秒内，又不会像每秒轮询那样白耗 CPU。
func (s *Service) chimeLoop() {
	if s.chime == nil {
		return
	}
	time.Sleep(5 * time.Second)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for t := range ticker.C {
		s.chime.Poll(t)
	}
}

// sceneLoop 每 15 秒跑一轮自动场景，并顺带把 CPU 省电档按电量/温度调一下。
//
// 15 秒是折中：定时规则的精度够用（分钟级），又不会因为频繁读 dumpsys
// 反而把电耗上去。定位读的是系统缓存，WiFi 读缓存 15 秒，两条都不贵。
func (s *Service) sceneLoop() {
	if s.scene == nil {
		return
	}
	time.Sleep(8 * time.Second)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for t := range ticker.C {
		s.scene.Tick(t)
		b := PhoneBattery{}
		if s.phone != nil {
			b = s.phone.LastBattery()
		}
		clients := 0
		if s.col != nil {
			clients = len(s.currentClients())
		}
		if s.power != nil && s.phone != nil {
			s.power.Tick(b, clients > 0)
		}
		// 后台防冻结：热点开着（且有设备在线，视配置）时挡住 suspend，
		// 否则息屏后这里的定时规则、报时、上游探测会整段停摆。
		if s.wake != nil {
			s.wake.Tick(s.cfg, s.HotspotActive(), clients, b.Level, t)
		}
		s.checkUpstream(t)
	}
}

// hotspotActiveTTL 是「开关热点」结果的缓存时长。测试里会改小。
var hotspotActiveTTL = 2 * time.Second

// HotspotActive 报告热点当前是开还是关。
//
// 不用每轮跑 dumpsys 去探（贵且慢），而是维护一个"已知状态"：
// 面板/场景每次成功开关都会记下来；进程刚起来时不知道，就先问一次系统。
func (s *Service) HotspotActive() bool {
	s.hsMu.Lock()
	known, active, at := s.hsKnown, s.hsActive, s.hsAt
	s.hsMu.Unlock()
	// 缓存只留 2 秒。以前这里是"记住就永不过期"，结果热点被系统的
	// 「无客户端自动关闭」关掉之后，面板还认为它开着：点开启回"已在运行"，
	// 场景引擎也永远不再重开。真机上踩过，热点消失 20 分钟面板一直显示开启。
	if known && time.Since(at) < hotspotActiveTTL {
		return active
	}
	if s.mock {
		s.hsMu.Lock()
		s.hsActive, s.hsKnown, s.hsAt = s.mockActive, true, time.Now()
		active = s.mockActive
		s.hsMu.Unlock()
		return active
	}
	// 真机：热点口在、带地址，就算开着——不依赖具体网段。
	// 再退一步用 192.168.4x 网段兜底，覆盖"热点口名字不在白名单里"的老 ROM。
	active = false
	if s.col != nil {
		if name, ip := s.col.HotspotIface(time.Now()); validIface(name) && ip != "" {
			active = true
		} else if snap, ok := s.col.quickHotspotActive(); ok && snap {
			active = true
		}
	}
	s.hsMu.Lock()
	s.hsActive, s.hsKnown, s.hsAt = active, true, time.Now()
	s.hsMu.Unlock()
	return active
}

// markHotspot 由开关热点的成功路径调用，记下最新状态。
func (s *Service) markHotspot(on bool) {
	s.hsMu.Lock()
	s.hsActive, s.hsKnown, s.hsAt = on, true, time.Now()
	s.hsMu.Unlock()
}

// ifaceHardwareAddr 读网卡自身的 MAC（sysfs，不需要 root 也能读）。
func ifaceHardwareAddr(iface string) string {
	if !validIface(iface) {
		return ""
	}
	b, err := os.ReadFile("/sys/class/net/" + iface + "/address")
	if err != nil {
		return ""
	}
	addr := strings.ToLower(strings.TrimSpace(string(b)))
	if !validMAC(addr) {
		return ""
	}
	return addr
}

// dropClientMO 把与热点接口 MAC 相同的条目剔掉（幽灵 AP 条目）。
// 现在这条过滤已经收进 mergeClients（要在发"新设备接入"推送之前），
// 保留这个函数给测试和历史调用。
func dropClientMO(clients []Client, mac string) []Client {
	out := clients[:0]
	for _, c := range clients {
		if strings.EqualFold(c.MAC, mac) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// checkSchedules 每轮采样调用：只有在「到点/过点」这种集合变化时才重建 iptables，
// 平时完全零开销（一次比较字符串）。
func (s *Service) checkSchedules(now time.Time) {
	if s.mock || s.col == nil {
		return
	}
	active := activeScheduleMACs(s.cfg.RouterCopy().Schedules, now)
	sig := strings.Join(active, ",")
	if sig == s.schedSig {
		return
	}
	s.schedSig = sig
	if errs := s.applyRouterPolicy(); len(errs) > 0 {
		s.SetErr(strings.Join(errs, "; "))
	}
}
