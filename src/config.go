package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// HotspotConfig 是热点本身的参数（SSID/加密/密码/频段）。
type HotspotConfig struct {
	SSID     string `json:"ssid"`
	Security string `json:"security"`
	Password string `json:"password"`
	Band     string `json:"band"`
}

// LimitSpec 是单设备限速，单位 kbps，0 表示不限。
type LimitSpec struct {
	DownKbps int `json:"down_kbps"`
	UpKbps   int `json:"up_kbps"`
}

// PhoneAlerts 是电量分级告警参数。
type PhoneAlerts struct {
	Enabled     bool `json:"enabled"`
	Warn        int  `json:"warn"`         // 低于等于该值算"偏低"
	Critical    int  `json:"critical"`     // 低于等于该值算"很低"
	Emergency   int  `json:"emergency"`    // 低于等于该值算"告急"
	RenotifyMin int  `json:"renotify_min"` // 同档重复提醒间隔（分钟），告急档最多 5 分钟
}

// ChargeGuard 是充电保护（到上限停充，低于下限恢复）。
//
// MinIntervalMin 是两次动作之间的强制间隔：停充后至少等这么久才允许恢复，
// 恢复后也至少等这么久才允许再停。没有它就会在 stop/resume 之间几分钟一轮
// 地反复充断——停充瞬间电压会回落、电量百分比被 BMS 重算，刚过线就判成"该恢复"，
// 充回去又立刻到上限，来回抖。
type ChargeGuard struct {
	Enabled        bool `json:"enabled"`
	StopAt         int  `json:"stop_at"`
	ResumeAt       int  `json:"resume_at"`
	MinIntervalMin int  `json:"min_interval_min"`
}

// TempGuard 是充电温控：电池温度过高就停充，降下来再恢复。
//
// 和 ChargeGuard 共用同一个停充开关，所以两个控制器谁都不能各管各的写节点，
// 必须在 phone.go 里先把两边的意愿算出来，再合成一次实际动作。
// MinIntervalMin 同理是防抖：温度贴着阈值来回抖时不要反复充断。
type TempGuard struct {
	Enabled        bool `json:"enabled"`
	StopAt         int  `json:"stop_at"`          // ℃
	ResumeAt       int  `json:"resume_at"`        // ℃
	MinIntervalMin int  `json:"min_interval_min"` // 分钟
}

type Config struct {
	PanelPassword string               `json:"panel_password"`
	PanelSecret   string               `json:"panel_secret"`
	AutoStart     bool                 `json:"auto_start_hotspot"`
	Port          int                  `json:"port"`
	Listen        string               `json:"listen"`
	PollSeconds   int                  `json:"poll_seconds"`
	Hotspot       HotspotConfig        `json:"hotspot"`
	Limits        map[string]LimitSpec `json:"limits"`
	GlobalLimit   LimitSpec            `json:"global_limit"`
	Names         map[string]string    `json:"names"`
	Blocked       []string             `json:"blocked"`
	PhoneAlerts   PhoneAlerts          `json:"phone_alerts"`
	Notify        []NotifyChannel      `json:"notify_channels"`
	ChargeGuard   ChargeGuard          `json:"charge_guard"`
	TempGuard     TempGuard            `json:"temp_guard"`
	SmartCharge   SmartCharge          `json:"smart_charge"`
	Router        RouterPolicy         `json:"router"`
	Token         string               `json:"api_token,omitempty"`
	Upstream      UpstreamCfg          `json:"upstream"`
	Update        UpdateCfg            `json:"update"`
	Chime         ChimeConfig          `json:"chime"`
	Scene         SceneConfig          `json:"scene"`
	Power         PowerConfig          `json:"power"`
	Wake          WakeLockCfg          `json:"wake_lock"`
	Dev           DevCfg               `json:"dev"`
	APNOriginal   *APNBackup           `json:"apn_original,omitempty"`
	Version       string               `json:"version"`

	path string
	mu   sync.Mutex
	// rev 每次 Save() 自增。/api/phone 这类接口会把采集结果缓存几秒，
	// 但"刚改完配置立刻回读还是旧值"是绝对不能接受的——面板上点了开关，
	// 三秒后又自己弹回去，看着像没保存。快照拿 rev 做版本号，一变就重采。
	rev atomic.Uint64
}

// APIToken 返回当前 API Token（空串表示没开）。
func (c *Config) APIToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Token
}

// SetAPIToken 设置或清空 Token 并落盘。
func (c *Config) SetAPIToken(t string) error {
	c.mu.Lock()
	c.Token = t
	c.mu.Unlock()
	return c.Save()
}

// Rev 返回配置版本号，配合 Snapshot 判断缓存是否过期。
func (c *Config) Rev() uint64 { return c.rev.Load() }

func randomString(n int, alphabet string) string {
	out := make([]byte, n)
	for i := range out {
		idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			out[i] = alphabet[0]
			continue
		}
		out[i] = alphabet[idx.Int64()]
	}
	return string(out)
}

func randomPassword(n int) string {
	return randomString(n, "abcdefghijkmnpqrstuvwxyz23456789")
}

func randomHex(n int) string {
	return randomString(n, "0123456789abcdef")
}

func newDefaultConfig(path string) *Config {
	return &Config{
		AutoStart:   true,
		Port:        8080,
		Listen:      "0.0.0.0:8080",
		PollSeconds: 2,
		Hotspot:     HotspotConfig{Security: "wpa2", Band: "2"},
		Limits:      map[string]LimitSpec{},
		Names:       map[string]string{},
		Blocked:     []string{},
		PhoneAlerts: PhoneAlerts{Enabled: true, Warn: 30, Critical: 15, Emergency: 5, RenotifyMin: 15},
		Notify:      []NotifyChannel{{Type: "system", Enabled: true}},
		ChargeGuard: ChargeGuard{Enabled: false, StopAt: 80, ResumeAt: 75, MinIntervalMin: 10},
		TempGuard:   TempGuard{Enabled: false, StopAt: 40, ResumeAt: 36, MinIntervalMin: 5},
		SmartCharge: SmartCharge{Enabled: false, Target: 80, From: "23:00", To: "07:00", FillLeadMin: 60, Hysteresis: 3, CoolDownC: 0},
		Router:      RouterPolicy{ACLMode: "off", NotifyJoin: true, Allowed: []string{}, Quotas: map[string]QuotaSpec{}},

		Upstream: defaultUpstreamCfg(),
		Chime:    ChimeConfig{Enabled: true, OnHour: true, OnHalf: false, QuietFrom: 23, QuietTo: 7, SpeakTime: true, Tick: true, BoostVolume: true},
		Scene:    SceneConfig{Boot: BootRule{Enabled: true, DelaySec: 25}, ManualHoldMin: 15, SpeakOn: true, SpeakOff: true, Geo: GeoFence{RadiusM: 50, HysteresisM: 30, Mode: geoHome, MaxAgeMin: 10, AutoEnable: true}, WiFi: WiFiTrigger{Mode: modeOn}},
		Power:    PowerConfig{Enabled: false, Profile: profileBalanced, AutoSaverBelow: 20, AutoRestoreAbove: 30, TempLimitC: 42, KeepForClients: true},
		Wake:     WakeLockCfg{Enabled: true, Mode: wakeModeHotspot, Guard: true, MinLevel: 10},
		Dev:      DevCfg{Enabled: true, Developer: true, USB: true, Wireless: true, Port: devDefaultPort},
		Version:  Version,
		path:     path,
	}
}

func LoadConfig(path string) *Config {
	c := newDefaultConfig(path)
	if data, err := os.ReadFile(path); err == nil {
		// 先放默认值再反序列化，缺失字段保留默认
		_ = json.Unmarshal(data, c)
		c.path = path
	}
	if c.PanelPassword == "" {
		c.PanelPassword = randomPassword(10)
	}
	if c.PanelSecret == "" {
		c.PanelSecret = randomHex(24)
	}
	if c.PollSeconds < 1 {
		c.PollSeconds = 2
	}
	if c.Port == 0 {
		c.Port = 8080
	}
	if c.Listen == "" {
		c.Listen = fmt.Sprintf("0.0.0.0:%d", c.Port)
	}
	if c.Hotspot.Security == "" {
		c.Hotspot.Security = "wpa2"
	}
	if c.Hotspot.Band == "" {
		c.Hotspot.Band = "2"
	}
	if c.Limits == nil {
		c.Limits = map[string]LimitSpec{}
	}
	if c.Names == nil {
		c.Names = map[string]string{}
	}
	if c.Blocked == nil {
		c.Blocked = []string{}
	}
	if c.PhoneAlerts.Warn <= 0 || c.PhoneAlerts.Warn > 100 {
		c.PhoneAlerts.Warn = 30
	}
	if c.PhoneAlerts.Critical <= 0 || c.PhoneAlerts.Critical >= c.PhoneAlerts.Warn {
		c.PhoneAlerts.Critical = c.PhoneAlerts.Warn - 15
		if c.PhoneAlerts.Critical < 1 {
			c.PhoneAlerts.Critical = 15
		}
	}
	if c.PhoneAlerts.Emergency < 0 || c.PhoneAlerts.Emergency >= c.PhoneAlerts.Critical {
		c.PhoneAlerts.Emergency = c.PhoneAlerts.Critical - 10
		if c.PhoneAlerts.Emergency < 1 {
			c.PhoneAlerts.Emergency = 5
		}
	}
	if c.PhoneAlerts.RenotifyMin <= 0 {
		c.PhoneAlerts.RenotifyMin = 15
	}
	if c.ChargeGuard.StopAt < 20 || c.ChargeGuard.StopAt > 100 {
		c.ChargeGuard.StopAt = 80
	}
	if c.ChargeGuard.ResumeAt < 10 || c.ChargeGuard.ResumeAt >= c.ChargeGuard.StopAt {
		c.ChargeGuard.ResumeAt = c.ChargeGuard.StopAt - 5
	}
	// 老配置没有这个字段，读出来是 0；0 在这里表示"没设过"，补 10 分钟。
	// 真要关掉冷却得显式存 -1，面板不会给这个入口。
	if c.ChargeGuard.MinIntervalMin == 0 {
		c.ChargeGuard.MinIntervalMin = 10
	}
	if c.ChargeGuard.MinIntervalMin < 0 || c.ChargeGuard.MinIntervalMin > 180 {
		c.ChargeGuard.MinIntervalMin = 10
	}
	if c.TempGuard.StopAt < 30 || c.TempGuard.StopAt > 70 {
		c.TempGuard.StopAt = 40
	}
	if c.TempGuard.ResumeAt < 20 || c.TempGuard.ResumeAt >= c.TempGuard.StopAt {
		c.TempGuard.ResumeAt = c.TempGuard.StopAt - 4
	}
	// 0 表示老配置没这个字段，补默认 5 分钟；和 ChargeGuard 一样，面板不给关冷却的入口
	if c.TempGuard.MinIntervalMin <= 0 || c.TempGuard.MinIntervalMin > 180 {
		c.TempGuard.MinIntervalMin = 5
	}
	// 老配置没有 smart_charge 段，读出来全是零值；补齐到能用的默认，
	// 但 Enabled 保持 false，别因为升级就把充电方式改了。
	if c.SmartCharge.Target == 0 {
		c.SmartCharge = SmartCharge{Enabled: false, Target: 80, From: "23:00", To: "07:00", FillLeadMin: 60, Hysteresis: 3}
	} else if fixed, err := normalizeSmartCharge(c.SmartCharge); err == nil {
		c.SmartCharge = fixed
	} else {
		c.SmartCharge.Enabled = false
	}
	// 老配置没有 wake_lock 段，读出来 Mode 是空串；补成默认（默认开）。
	// 这是唯一一处"升级即改变行为"的默认，但用户要的就是它：不加锁后台会被冻。
	if c.Wake.Mode == "" && !c.Wake.Enabled {
		c.Wake = WakeLockCfg{Enabled: true, Mode: wakeModeHotspot, Guard: true, MinLevel: 10}
	} else {
		c.Wake = normalizeWakeCfg(c.Wake)
	}
	// 老配置没有 dev 段，Port 是 0；补成"默认全开"——用户要的就是开箱可用
	// 的调试通道，不然每次刷完机还得先去设置里手点。
	if c.Dev.Port == 0 {
		c.Dev = DevCfg{Enabled: true, Developer: true, USB: true, Wireless: true, Port: devDefaultPort}
	} else {
		c.Dev = normalizeDevCfg(c.Dev)
	}
	c.Notify = normalizeNotifyChannels(c.Notify)
	c.Router.ACLMode = normalizeACLMode(c.Router.ACLMode)
	if c.Router.Allowed == nil {
		c.Router.Allowed = []string{}
	}
	// 老配置里没有 router 段，ACLMode 会是空串，这里统一补成 off
	if c.Router.DNS.Server == "" {
		c.Router.DNS.Server = "223.5.5.5"
	}
	// 时段规则逐条校验：改坏了就丢掉那一条，而不是让整份配置起不来
	if len(c.Router.Schedules) > maxSchedules {
		c.Router.Schedules = c.Router.Schedules[:maxSchedules]
	}
	valid := make([]Schedule, 0, len(c.Router.Schedules))
	for _, sc := range c.Router.Schedules {
		if n, err := normalizeSchedule(sc); err == nil {
			valid = append(valid, n)
		}
	}
	c.Router.Schedules = valid
	if c.Chime.QuietFrom < 0 || c.Chime.QuietFrom > 23 {
		c.Chime.QuietFrom = 23
	}
	if c.Chime.QuietTo < 0 || c.Chime.QuietTo > 23 {
		c.Chime.QuietTo = 7
	}
	if !c.Chime.OnHour && !c.Chime.OnHalf {
		c.Chime.OnHour = true
	}
	// 场景段：老配置读出来是零值，这里补齐到"安全默认"——一条规则都不开，
	// 开机自启保持原来的 AutoStart 语义，别因为升级就把用户的热点行为改了。
	if c.Scene.ManualHoldMin < 0 || c.Scene.ManualHoldMin > 720 {
		c.Scene.ManualHoldMin = 15
	}
	if c.Scene.Geo.RadiusM == 0 {
		c.Scene.Geo.RadiusM = 50
	}
	if c.Scene.Geo.HysteresisM == 0 {
		c.Scene.Geo.HysteresisM = 30
	}
	if c.Scene.Geo.Mode == "" {
		c.Scene.Geo.Mode = geoHome
	}
	if c.Scene.Geo.MaxAgeMin == 0 {
		c.Scene.Geo.MaxAgeMin = 10
	}
	if c.Scene.WiFi.Mode == "" {
		c.Scene.WiFi.Mode = modeOn
	}
	if c.Scene.Boot.DelaySec < 0 {
		c.Scene.Boot.DelaySec = 25
	}
	if n, err := normalizeScene(c.Scene); err == nil {
		c.Scene = n
	} else {
		// 规则里有坏数据就只丢掉规则，别让整个场景段起不来
		c.Scene.Schedules = nil
	}
	if c.Power.Profile == "" {
		c.Power.Profile = profileBalanced
	}
	if c.Power.AutoSaverBelow <= 0 || c.Power.AutoSaverBelow > 100 {
		c.Power.AutoSaverBelow = 20
	}
	if c.Power.AutoRestoreAbove <= c.Power.AutoSaverBelow || c.Power.AutoRestoreAbove > 100 {
		c.Power.AutoRestoreAbove = c.Power.AutoSaverBelow + 10
	}
	if c.Power.TempLimitC < 0 || c.Power.TempLimitC > 80 {
		c.Power.TempLimitC = 42
	}
	c.Version = Version
	_ = c.Save()
	return c
}

// PathDir 返回配置文件所在目录（报时 WAV 这类附带素材也放这里）。
func (c *Config) PathDir() string {
	return filepath.Dir(c.path)
}

func (c *Config) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path); err != nil {
		return err
	}
	c.rev.Add(1)
	return nil
}

func (c *Config) IsBlocked(mac string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, item := range c.Blocked {
		if item == mac {
			return true
		}
	}
	return false
}

func (c *Config) BlockedCopy() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.Blocked))
	copy(out, c.Blocked)
	return out
}

func (c *Config) SetBlocked(mac string, blocked bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	set := map[string]bool{}
	for _, item := range c.Blocked {
		set[item] = true
	}
	if blocked {
		set[mac] = true
	} else {
		delete(set, mac)
	}
	c.Blocked = c.Blocked[:0]
	for item := range set {
		c.Blocked = append(c.Blocked, item)
	}
	// 稳定顺序，避免每次落盘顺序抖动
	sort.Strings(c.Blocked)
}

func (c *Config) NameOf(mac string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Names[mac]
}

func (c *Config) NamesCopy() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]string, len(c.Names))
	for mac, name := range c.Names {
		out[mac] = name
	}
	return out
}

func (c *Config) SetName(mac, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if name == "" {
		delete(c.Names, mac)
		return
	}
	c.Names[mac] = name
}

// LimitFor 读单设备限速，返回副本语义的零值表示不限。
func (c *Config) LimitFor(mac string) (LimitSpec, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	spec, ok := c.Limits[mac]
	return spec, ok
}

// SetLimitSpec 写单设备限速：0/0 表示移除。
func (c *Config) SetLimitSpec(mac string, down, up int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if down == 0 && up == 0 {
		delete(c.Limits, mac)
		return
	}
	if c.Limits == nil {
		c.Limits = map[string]LimitSpec{}
	}
	c.Limits[mac] = LimitSpec{DownKbps: down, UpKbps: up}
}

func (c *Config) ClearLimitSpecs() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Limits = map[string]LimitSpec{}
}

func (c *Config) LimitsCopy() map[string]LimitSpec {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]LimitSpec, len(c.Limits))
	for mac, spec := range c.Limits {
		out[mac] = spec
	}
	return out
}

func (c *Config) LimitCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.Limits)
}

func (c *Config) GlobalLimitCopy() LimitSpec {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.GlobalLimit
}

func (c *Config) SetGlobalLimitSpec(spec LimitSpec) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.GlobalLimit = spec
}

func (c *Config) PhoneAlertsCopy() PhoneAlerts {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.PhoneAlerts
}

func (c *Config) SetPhoneAlerts(a PhoneAlerts) {
	c.mu.Lock()
	c.PhoneAlerts = a
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) NotifyCopy() []NotifyChannel {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]NotifyChannel, len(c.Notify))
	copy(out, c.Notify)
	return out
}

// SetNotify 落盘前先清洗：类型非法、重复 system、超量都在这里被挡掉。
func (c *Config) SetNotify(ch []NotifyChannel) []NotifyChannel {
	clean := normalizeNotifyChannels(ch)
	c.mu.Lock()
	c.Notify = clean
	c.mu.Unlock()
	_ = c.Save()
	return clean
}

func (c *Config) ChargeGuardCopy() ChargeGuard {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ChargeGuard
}

func (c *Config) SetChargeGuard(g ChargeGuard) {
	c.mu.Lock()
	c.ChargeGuard = g
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) TempGuardCopy() TempGuard {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.TempGuard
}

func (c *Config) SetTempGuard(g TempGuard) {
	c.mu.Lock()
	c.TempGuard = g
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) SmartChargeCopy() SmartCharge {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.SmartCharge
}

func (c *Config) SetSmartCharge(sc SmartCharge) {
	c.mu.Lock()
	c.SmartCharge = sc
	c.mu.Unlock()
	_ = c.Save()
}

// SceneCopy 返回场景配置的深拷贝（Schedules 是切片，必须复制）。
func (c *Config) SceneCopy() SceneConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.Scene
	out.Schedules = make([]SceneRule, len(c.Scene.Schedules))
	for i, r := range c.Scene.Schedules {
		out.Schedules[i] = r
		out.Schedules[i].Days = append([]int(nil), r.Days...)
	}
	out.WiFi.SSIDs = append([]string(nil), c.Scene.WiFi.SSIDs...)
	return out
}

// AdoptHotspot 把"从系统读到的热点配置"记进面板，
// 这样场景开完热点后，面板上的热点卡片不会再显示空白。
func (c *Config) AdoptHotspot(hc HotspotConfig) {
	c.mu.Lock()
	if strings.TrimSpace(c.Hotspot.SSID) == "" {
		c.Hotspot = hc
	}
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) SetScene(sc SceneConfig) {
	c.mu.Lock()
	c.Scene = sc
	c.mu.Unlock()
	_ = c.Save()
}

// PowerCopy 返回省电配置。
func (c *Config) PowerCopy() PowerConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Power
}

func (c *Config) SetPower(p PowerConfig) {
	c.mu.Lock()
	c.Power = p
	c.mu.Unlock()
	_ = c.Save()
}

// SetPowerProfile 只改当前档位（自动省电切档时用），不碰 Enabled。
func (c *Config) SetPowerProfile(profile string) error {
	c.mu.Lock()
	c.Power.Profile = profile
	c.mu.Unlock()
	return c.Save()
}

// WakeCopy 返回后台防冻结（partial wakelock）配置。
func (c *Config) WakeCopy() WakeLockCfg {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Wake
}

// SetWake 保存后台防冻结配置并落盘。
func (c *Config) SetWake(w WakeLockCfg) error {
	c.mu.Lock()
	c.Wake = normalizeWakeCfg(w)
	c.mu.Unlock()
	return c.Save()
}

// DevCopy 返回开发者/调试开关配置。
func (c *Config) DevCopy() DevCfg {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Dev
}

// SetDev 保存开发者/调试开关配置并落盘。
func (c *Config) SetDev(d DevCfg) error {
	c.mu.Lock()
	c.Dev = normalizeDevCfg(d)
	c.mu.Unlock()
	return c.Save()
}

// HotspotCopy 返回热点参数副本。
func (c *Config) HotspotCopy() HotspotConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Hotspot
}

func (c *Config) ChimeCopy() ChimeConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Chime
}

func (c *Config) SetChime(v ChimeConfig) {
	c.mu.Lock()
	c.Chime = v
	c.mu.Unlock()
	_ = c.Save()
}

// APNBackup 是「切换前那一刻」preferapn 行的完整快照。
//
// switchAPN 用的是真机上唯一生效的路径：把目标 APN 的字段抄进 preferapn 那一行
// （改 id 或调 setPreferredApn 都被系统静默丢弃）。代价是这一行的原内容被覆盖，
// 而用户自建的 APN（如 5gnet-pro）在 carriers 表里往往只有这一行，
// 切到别的 APN 之后就再也找不回来了。所以首次切换前必须整行存一份。
type APNBackup struct {
	ID              int    `json:"id"`
	APN             string `json:"apn"`
	Name            string `json:"name"`
	Type            string `json:"type"`
	User            string `json:"user"`
	Password        string `json:"password"`
	Proxy           string `json:"proxy"`
	Port            string `json:"port"`
	Server          string `json:"server"`
	Protocol        string `json:"protocol"`
	RoamingProtocol string `json:"roaming_protocol"`
	SubID           int    `json:"sub_id"`
	At              string `json:"at"`
}

// APNOriginalCopy 返回原 APN 备份的副本，没有备份时返回 nil。
func (c *Config) APNOriginalCopy() *APNBackup {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.APNOriginal == nil {
		return nil
	}
	cp := *c.APNOriginal
	return &cp
}

// SetAPNOriginal 写入/清除原 APN 备份。传 nil 表示清除。
func (c *Config) SetAPNOriginal(b *APNBackup) {
	c.mu.Lock()
	if b == nil {
		c.APNOriginal = nil
	} else {
		cp := *b
		c.APNOriginal = &cp
	}
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) RouterCopy() RouterPolicy {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.Router
	// 切片是引用，拷一份出去，避免调用方改到配置本体
	out.Allowed = append([]string{}, c.Router.Allowed...)
	out.Forwards = append([]ForwardRule{}, c.Router.Forwards...)
	out.Schedules = append([]Schedule{}, c.Router.Schedules...)
	return out
}

func (c *Config) SetRouter(p RouterPolicy) {
	c.mu.Lock()
	p.ACLMode = normalizeACLMode(p.ACLMode)
	p.Allowed = append([]string{}, p.Allowed...)
	p.Forwards = append([]ForwardRule{}, p.Forwards...)
	p.Schedules = append([]Schedule{}, p.Schedules...)
	c.Router = p
	c.mu.Unlock()
	_ = c.Save()
}

// AddAllowed 把一台设备加进白名单（同时从黑名单里拿掉，否则会自相矛盾）。
func (c *Config) AddAllowed(mac string) {
	valid := validMAC(mac)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !valid {
		return
	}
	for _, item := range c.Router.Allowed {
		if item == mac {
			return
		}
	}
	c.Router.Allowed = append(c.Router.Allowed, mac)
	sort.Strings(c.Router.Allowed)
}

func (c *Config) RemoveAllowed(mac string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.Router.Allowed[:0]
	for _, item := range c.Router.Allowed {
		if item != mac {
			out = append(out, item)
		}
	}
	c.Router.Allowed = out
}
