package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"sync"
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
	Version       string               `json:"version"`

	path string
	mu   sync.Mutex
}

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
		Version:     Version,
		path:        path,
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
	c.Version = Version
	_ = c.Save()
	return c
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
	return os.Rename(tmp, c.path)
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
