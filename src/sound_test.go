package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChimeText(t *testing.T) {
	loc := time.Local
	cases := []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 12, 3, 12, 0, 3, 0, loc), "现在时间 中午 12 点整"},
		{time.Date(2026, 12, 3, 0, 0, 5, 0, loc), "现在时间 午夜 12 点整"},
		{time.Date(2026, 12, 3, 9, 0, 1, 0, loc), "现在时间 上午 9 点整"},
		{time.Date(2026, 12, 3, 13, 0, 2, 0, loc), "现在时间 下午 1 点整"},
		{time.Date(2026, 12, 3, 12, 30, 0, 0, loc), "现在时间 中午 12 点 30 分"},
		{time.Date(2026, 12, 3, 23, 30, 0, 0, loc), "现在时间 晚上 11 点 30 分"},
		{time.Date(2026, 12, 3, 7, 7, 0, 0, loc), "现在时间 上午 7 点 7 分"},
	}
	for _, c := range cases {
		if got := chimeText(c.at); got != c.want {
			t.Errorf("chimeText(%s) = %q, 期望 %q", c.at.Format("15:04:05"), got, c.want)
		}
	}
}

func TestHour12(t *testing.T) {
	for h := 0; h < 24; h++ {
		got := hour12(h)
		if got < 1 || got > 12 {
			t.Fatalf("hour12(%d) = %d，超出 1~12", h, got)
		}
		if (h%12 == 0 && got != 12) || (h%12 != 0 && got != h%12) {
			t.Fatalf("hour12(%d) = %d", h, got)
		}
	}
}

func TestInQuiet(t *testing.T) {
	cases := []struct {
		hour, from, to int
		want           bool
	}{
		{23, 23, 7, true},  // 跨午夜，起点整
		{3, 23, 7, true},   // 跨午夜，凌晨
		{7, 23, 7, false},  // 结束点不算
		{12, 23, 7, false}, // 白天
		{1, 1, 5, true},    // 普通区间
		{5, 1, 5, false},   // 结束点不算
		{0, 1, 5, false},
		{9, 9, 9, false}, // 起止相同 = 不设静默
		{0, 0, 0, false},
	}
	for _, c := range cases {
		if got := inQuiet(c.hour, c.from, c.to); got != c.want {
			t.Errorf("inQuiet(%d, %d, %d) = %v，期望 %v", c.hour, c.from, c.to, got, c.want)
		}
	}
}

func TestShouldChime(t *testing.T) {
	loc := time.Local
	cfg := ChimeConfig{Enabled: true, OnHour: true, OnHalf: false, QuietFrom: 23, QuietTo: 7}
	if !shouldChime(time.Date(2026, 12, 3, 10, 0, 0, 0, loc), cfg) {
		t.Fatal("整点应当报时")
	}
	if shouldChime(time.Date(2026, 12, 3, 10, 30, 0, 0, loc), cfg) {
		t.Fatal("没开半点，30 分不该报时")
	}
	if shouldChime(time.Date(2026, 12, 3, 10, 15, 0, 0, loc), cfg) {
		t.Fatal("15 分不该报时")
	}
	cfg.OnHalf = true
	if !shouldChime(time.Date(2026, 12, 3, 10, 30, 0, 0, loc), cfg) {
		t.Fatal("开了半点，30 分应当报时")
	}
	cfg.Enabled = false
	if shouldChime(time.Date(2026, 12, 3, 10, 0, 0, 0, loc), cfg) {
		t.Fatal("关掉就不该报时")
	}
}

func TestTickWavHeader(t *testing.T) {
	b := tickWavBytes()
	if len(b) < 44 {
		t.Fatalf("WAV 太短：%d 字节", len(b))
	}
	if string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" || string(b[36:40]) != "data" {
		t.Fatalf("WAV 头不对：% x", b[:16])
	}
	riffLen := binary.LittleEndian.Uint32(b[4:8])
	if int(riffLen) != len(b)-8 {
		t.Fatalf("RIFF 长度字段 %d，实际 %d", riffLen, len(b)-8)
	}
	dataLen := binary.LittleEndian.Uint32(b[40:44])
	if int(dataLen) != len(b)-44 {
		t.Fatalf("data 长度字段 %d，实际 %d", dataLen, len(b)-44)
	}
	rate := binary.LittleEndian.Uint32(b[24:28])
	if rate != 8000 {
		t.Fatalf("采样率 %d", rate)
	}
	// 8kHz 下 260ms 大约 2080 采样，落在合理范围
	samples := int(dataLen) / 2
	if samples < 1500 || samples > 3000 {
		t.Fatalf("采样数 %d 不合理", samples)
	}
}

func TestEnsureTickWav(t *testing.T) {
	dir := t.TempDir()
	h := NewChimeHub(LoadConfig(filepath.Join(dir, "config.json")), dir, true)
	p := h.ensureTickWav()
	if p == "" {
		t.Fatal("WAV 没写出来")
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("WAV 不存在：%v", err)
	}
	if int(fi.Size()) != len(tickWavBytes()) {
		t.Fatalf("WAV 大小 %d 与生成的不一致", fi.Size())
	}
	// 第二次调用应当复用，不重写
	again := h.ensureTickWav()
	if again != p {
		t.Fatalf("路径变了：%s → %s", p, again)
	}
}

func TestChimePollDedup(t *testing.T) {
	dir := t.TempDir()
	cfg := LoadConfig(filepath.Join(dir, "config.json"))
	cfg.SetChime(ChimeConfig{Enabled: true, OnHour: true, OnHalf: false, QuietFrom: 0, QuietTo: 0, SpeakTime: true, Tick: true})

	h := NewChimeHub(cfg, dir, true)
	base := time.Date(2026, 12, 3, 10, 0, 10, 0, time.Local)
	h.Poll(base)
	if h.lastVia != "mock" {
		t.Fatalf("mock 模式下应当记录一次报时，实际 via=%q", h.lastVia)
	}
	first := h.lastAt
	// 同一分钟再 poll 两次，不该重复响
	h.Poll(base.Add(5 * time.Second))
	h.Poll(base.Add(20 * time.Second))
	if !h.lastAt.Equal(first) {
		t.Fatal("同一分钟内重复报时了")
	}
	// 下一分钟（非整点）不该响
	h.Poll(base.Add(1 * time.Minute))
	if !h.lastAt.Equal(first) {
		t.Fatal("非整点分钟不该报时")
	}
}

func TestChimePollSilentHour(t *testing.T) {
	dir := t.TempDir()
	cfg := LoadConfig(filepath.Join(dir, "config.json"))
	cfg.SetChime(ChimeConfig{Enabled: true, OnHour: true, OnHalf: true, QuietFrom: 23, QuietTo: 7, SpeakTime: true, Tick: true})
	h := NewChimeHub(cfg, dir, true)

	h.Poll(time.Date(2026, 12, 3, 2, 0, 0, 0, time.Local)) // 深夜，静默
	if h.lastVia != "" {
		t.Fatalf("静默时段不该响，实际 via=%q", h.lastVia)
	}
	h.Poll(time.Date(2026, 12, 3, 10, 0, 0, 0, time.Local)) // 白天，该响
	if h.lastVia != "mock" {
		t.Fatalf("非静默时段的整点应当响，实际 via=%q", h.lastVia)
	}
}

func TestChimeNextAt(t *testing.T) {
	dir := t.TempDir()
	cfg := LoadConfig(filepath.Join(dir, "config.json"))
	cfg.SetChime(ChimeConfig{Enabled: true, OnHour: true, OnHalf: false, QuietFrom: 23, QuietTo: 7, SpeakTime: true, Tick: true})
	h := NewChimeHub(cfg, dir, true)
	ch := cfg.ChimeCopy()
	h.now = func() time.Time { return time.Date(2026, 12, 3, 21, 40, 0, 0, time.Local) }
	if got := h.nextChime(ch); got != "2026-12-03 22:00" {
		t.Fatalf("下一次应是 22:00，实际 %q", got)
	}
	// 22:40 的下一整点落在静默时段内（23 点），应跳到次日 7 点
	h.now = func() time.Time { return time.Date(2026, 12, 3, 22, 40, 0, 0, time.Local) }
	if got := h.nextChime(ch); got != "2026-12-04 07:00" {
		t.Fatalf("跳过静默后应到次日 07:00，实际 %q", got)
	}
	ch.Enabled = false
	if got := h.nextChime(ch); got != "" {
		t.Fatalf("关闭时不该给下一次时间，实际 %q", got)
	}
}

func TestChimeSetConfigValidation(t *testing.T) {
	dir := t.TempDir()
	cfg := LoadConfig(filepath.Join(dir, "config.json"))
	h := NewChimeHub(cfg, dir, true)

	if err := h.SetConfig(ChimeConfig{Enabled: true, OnHour: false, OnHalf: false, QuietFrom: 23, QuietTo: 7}); err == nil {
		t.Fatal("整点半点都关掉应当报错")
	}
	if err := h.SetConfig(ChimeConfig{Enabled: true, OnHour: true, QuietFrom: 24, QuietTo: 7}); err == nil {
		t.Fatal("静默起始 24 应当报错")
	}
	if err := h.SetConfig(ChimeConfig{Enabled: true, OnHour: true, QuietFrom: 23, QuietTo: -1}); err == nil {
		t.Fatal("静默结束 -1 应当报错")
	}
	if err := h.SetConfig(ChimeConfig{Enabled: true, OnHour: true, OnHalf: true, QuietFrom: 23, QuietTo: 7}); err != nil {
		t.Fatalf("合法配置不该报错：%v", err)
	}
	if got := cfg.ChimeCopy(); !got.OnHalf {
		t.Fatal("配置没落进去")
	}
}

func TestChimeSnapshot(t *testing.T) {
	dir := t.TempDir()
	cfg := LoadConfig(filepath.Join(dir, "config.json"))
	h := NewChimeHub(cfg, dir, true)
	snap := h.Snapshot()
	for _, key := range []string{"config", "app_installed", "player", "wav_path", "last_at", "next_at"} {
		if _, ok := snap[key]; !ok {
			t.Fatalf("状态缺少 %q", key)
		}
	}
	if snap["app_installed"] != false || snap["player"] != "" {
		t.Fatalf("mock 下不该探测到 App 或播放器：%v / %v", snap["app_installed"], snap["player"])
	}
}

func TestSanitizeSpeech(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  热点已开  ", "热点已开"},
		{"第一行\n第二行\t带制表符", "第一行 第二行 带制表符"},
		{"多个    空格  压成一个", "多个 空格 压成一个"},
		{"含\x00控制\x07字符", "含控制字符"},
		{"", ""},
		{"   ", ""},
	}
	for _, c := range cases {
		if got := sanitizeSpeech(c.in); got != c.want {
			t.Errorf("sanitizeSpeech(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}

	long := strings.Repeat("热", 300)
	if got := sanitizeSpeech(long); len([]rune(got)) != maxSpeakRunes {
		t.Fatalf("超长文字应截到 %d 字，实际 %d", maxSpeakRunes, len([]rune(got)))
	}

	// 引号与美元符不做特判——拼命令时统一走 shellQuote，这里只要长度和换行对
	if got := sanitizeSpeech("他说：'开灯' $HOME"); got != "他说：'开灯' $HOME" {
		t.Fatalf("普通标点不该被吃掉：%q", got)
	}
}

func TestNormalizeRate(t *testing.T) {
	cases := []struct{ in, want float64 }{
		{0, 0.95},
		{-1, 0.95},
		{0.3, 0.6},
		{0.9, 0.9},
		{2.0, 1.5},
	}
	for _, c := range cases {
		if got := normalizeRate(c.in); got != c.want {
			t.Errorf("normalizeRate(%v) = %v，期望 %v", c.in, got, c.want)
		}
	}
	if got := fmtRate(0.95); got != "0.95" {
		t.Errorf("fmtRate(0.95) = %q", got)
	}
	if got := fmtRate(0); got != "0.95" {
		t.Errorf("fmtRate(0) 应落到默认，实际 %q", got)
	}
}

func TestSpeakMock(t *testing.T) {
	dir := t.TempDir()
	cfg := LoadConfig(filepath.Join(dir, "config.json"))
	h := NewChimeHub(cfg, dir, true)

	via, text, voice, err := h.Speak(SpeechRequest{Text: "热点已开，客人可以连了"})
	if err != nil {
		t.Fatalf("mock 播报不该报错：%v", err)
	}
	if via != "mock" || text != "热点已开，客人可以连了" {
		t.Fatalf("via=%q text=%q", via, text)
	}
	if voice {
		t.Fatal("mock 没装 App，voice 应为 false")
	}

	if _, _, _, err := h.Speak(SpeechRequest{Text: "   "}); err == nil {
		t.Fatal("空白文字应当报错")
	}

	// speak=false 时只响一声，也不该报错
	no := false
	if _, _, _, err := h.Speak(SpeechRequest{Text: "只响一声", Speak: &no}); err != nil {
		t.Fatalf("只响一声不该报错：%v", err)
	}
}

// 报时前的音量探测：真机输出是 "volume is 2 in range [0..30]"。
func TestParseVolume(t *testing.T) {
	if c, m := parseVolume("volume is 2 in range [0..30]"); c != 2 || m != 30 {
		t.Fatalf("得到 %d/%d", c, m)
	}
	if c, m := parseVolume("volume is 11 in range [0..15]"); c != 11 || m != 15 {
		t.Fatalf("得到 %d/%d", c, m)
	}
	if _, m := parseVolume("playback stream is not found"); m != 0 {
		t.Fatalf("读不到时上限应为 0，得到 %d", m)
	}
}
