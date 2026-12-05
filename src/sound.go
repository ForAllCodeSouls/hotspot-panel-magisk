package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ChimeConfig 是整点报时的参数。quiet_from == quiet_to 表示不设静默时段。
type ChimeConfig struct {
	Enabled   bool `json:"enabled"`
	OnHour    bool `json:"on_hour"`
	OnHalf    bool `json:"on_half"`
	QuietFrom int  `json:"quiet_from"`
	QuietTo   int  `json:"quiet_to"`
	SpeakTime bool `json:"speak_time"`
	Tick      bool `json:"tick"`
	// BoostVolume：报时前把媒体音量临时抬到听得见的档，播完自动还原。
	// 手机上定这个开关是因为媒体音量常年停在 2/30，「播报听不见」十次有九次是它。
	BoostVolume bool `json:"boost_volume"`
}

// ChimeHub 负责「到点响一下」：判断该不该响、走哪条链路响、记住上次响的结果。
//
// 三条链路按可靠性排序：
//  1. App 在装（com.hotspot.panel）→ 广播给 App，App 用 ToneGenerator 滴答 + TTS 朗读时间；
//  2. 机器上有 tinyplay / stagefright → 直接播放自带的小段 WAV；
//  3. 都不行 → 发一条通知，靠系统通知音（用户没静音时才响）。
type ChimeHub struct {
	mu      sync.Mutex
	cfg     *Config
	dataDir string
	mock    bool
	now     func() time.Time

	lastKey  string
	lastAt   time.Time
	lastVia  string
	lastText string
	lastErr  string

	appInstalled  bool
	appChecked    time.Time
	playerName    string
	playerChecked time.Time

	// 测试注入
	exec func(cmd string, timeout time.Duration) cmdResult
}

// NewChimeHub 建一个报时中枢；mock 模式下只记录不真跑命令。
func NewChimeHub(cfg *Config, dataDir string, mock bool) *ChimeHub {
	return &ChimeHub{
		cfg:     cfg,
		dataDir: dataDir,
		mock:    mock,
		now:     time.Now,
		exec:    runCmd,
	}
}

// ---------------------------------------------------------------- 时间文案

// chimeText 把时刻写成一句中文，例如「现在时间 晚上 6 点 46 分」。
//
// 一开始只念 1~12 点，结果 18:46 被念成"6 点 46 分"，听的人根本分不清是
// 早上还是傍晚——报时最基本的要求就是听完知道现在几点。这里补上时段，
// 并且 12 点/0 点用"中午/午夜"，不带时段反而更自然。
func chimeText(t time.Time) string {
	h := t.Hour()
	prefix := "现在时间"
	period := "凌晨"
	switch {
	case h >= 6 && h < 12:
		period = "上午"
	case h == 12:
		period = "中午"
	case h > 12 && h < 18:
		period = "下午"
	case h >= 18:
		period = "晚上"
	}
	switch {
	case h == 12 && t.Minute() == 0 && t.Second() < 30:
		return fmt.Sprintf("%s 中午 12 点整", prefix)
	case h == 0 && t.Minute() == 0 && t.Second() < 30:
		return fmt.Sprintf("%s 午夜 12 点整", prefix)
	}
	if t.Minute() == 0 && t.Second() < 30 {
		return fmt.Sprintf("%s %s %d 点整", prefix, period, hour12(h))
	}
	return fmt.Sprintf("%s %s %d 点 %d 分", prefix, period, hour12(h), t.Minute())
}

// hour12 把 24 小时制转成口语里的 1~12。
func hour12(h int) int {
	h = h % 12
	if h == 0 {
		return 12
	}
	return h
}

// inQuiet 判断某小时是否落在静默时段，支持跨午夜（如 23 → 7）。
func inQuiet(hour, from, to int) bool {
	if from < 0 || from > 23 {
		from = 23
	}
	if to < 0 || to > 23 {
		to = 7
	}
	if from == to {
		return false
	}
	if from < to {
		return hour >= from && hour < to
	}
	return hour >= from || hour < to
}

// shouldChime 判断这一分钟是否该报时（不看静默，静默在 Poll 里单独判）。
func shouldChime(t time.Time, cfg ChimeConfig) bool {
	if !cfg.Enabled {
		return false
	}
	switch t.Minute() {
	case 0:
		return cfg.OnHour
	case 30:
		return cfg.OnHalf
	}
	return false
}

// minuteKey 用于同分钟内去重，避免 5 秒一跳的轮询把整点响两遍。
func minuteKey(t time.Time) string {
	return t.Format("20060102-1504")
}

// ---------------------------------------------------------------- WAV 素材

// tickWavBytes 生成一小段「滴—哒」WAV（8kHz 单声道 16bit），约 8KB，
// 用纯正弦叠加淡入淡出，避免爆音。不依赖任何外部素材。
func tickWavBytes() []byte {
	const (
		rate      = 8000
		beepMs    = 95
		gapMs     = 70
		amplitude = 0.55
	)
	total := (beepMs*2 + gapMs) * rate / 1000
	samples := make([]int16, 0, total)

	appendTone := func(freq float64, ms int) {
		n := ms * rate / 1000
		fade := n / 5
		if fade < 1 {
			fade = 1
		}
		for i := 0; i < n; i++ {
			x := float64(i) / float64(rate)
			v := math.Sin(2 * math.Pi * freq * x)
			// 两端线性淡入淡出
			env := 1.0
			if i < fade {
				env = float64(i) / float64(fade)
			} else if i > n-fade {
				env = float64(n-i) / float64(fade)
			}
			samples = append(samples, int16(v*env*amplitude*math.MaxInt16))
		}
	}
	appendTone(1320, beepMs)
	for i := 0; i < gapMs*rate/1000; i++ {
		samples = append(samples, 0)
	}
	appendTone(880, beepMs)

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+len(samples)*2))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))     // fmt 块长度
	binary.Write(&buf, binary.LittleEndian, uint16(1))      // PCM
	binary.Write(&buf, binary.LittleEndian, uint16(1))      // 单声道
	binary.Write(&buf, binary.LittleEndian, uint32(rate))   // 采样率
	binary.Write(&buf, binary.LittleEndian, uint32(rate*2)) // 字节率
	binary.Write(&buf, binary.LittleEndian, uint16(2))      // 块对齐
	binary.Write(&buf, binary.LittleEndian, uint16(16))     // 位深
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(len(samples)*2))
	for _, s := range samples {
		binary.Write(&buf, binary.LittleEndian, s)
	}
	return buf.Bytes()
}

// ensureTickWav 把 WAV 落到数据目录（已存在且长度对就复用），返回路径。
func (h *ChimeHub) ensureTickWav() string {
	path := filepath.Join(h.dataDir, "chime.wav")
	want := tickWavBytes()
	if fi, err := os.Stat(path); err == nil && fi.Size() == int64(len(want)) {
		return path
	}
	if err := os.MkdirAll(h.dataDir, 0o755); err != nil {
		return ""
	}
	if err := os.WriteFile(path, want, 0o644); err != nil {
		return ""
	}
	return path
}

// ---------------------------------------------------------------- 能力探测

// hasApp 判断面板 App 是否装着（缓存 5 分钟），决定要不要走广播链路。
func (h *ChimeHub) hasApp() bool {
	h.mu.Lock()
	if !h.appChecked.IsZero() && h.now().Sub(h.appChecked) < 5*time.Minute {
		v := h.appInstalled
		h.mu.Unlock()
		return v
	}
	h.mu.Unlock()

	if h.mock {
		h.mu.Lock()
		h.appInstalled, h.appChecked = false, h.now()
		h.mu.Unlock()
		return false
	}

	out := h.exec("pm path com.hotspot.panel", 5*time.Second).Text()
	installed := strings.Contains(out, "package:")

	h.mu.Lock()
	h.appInstalled, h.appChecked = installed, h.now()
	h.mu.Unlock()
	return installed
}

// boostMediaVolume 临时把媒体音量抬到能听见的档，返回还原函数。
//
// 判据很简单：读当前音量，低于 8 就调到 8（30 档的机器上大约 1/4），
// 报时结束后 15 秒还原。改不动（没权限 / ROM 不支持）就静默跳过，
// 不能因为调音量失败把报时也搭进去。
func (h *ChimeHub) boostMediaVolume() func() {
	out := h.exec("cmd media_session volume --stream 3 --get", 4*time.Second)
	cur, max := parseVolume(out.Out)
	if max <= 0 {
		return func() {}
	}
	target := 8
	if max < 10 {
		target = max / 2
	}
	if target > max {
		target = max
	}
	if cur >= target {
		return func() {}
	}
	if r := h.exec(fmt.Sprintf("cmd media_session volume --stream 3 --set %d", target), 4*time.Second); r.Code != 0 {
		return func() {}
	}
	return func() {
		time.Sleep(15 * time.Second)
		h.exec(fmt.Sprintf("cmd media_session volume --stream 3 --set %d", cur), 4*time.Second)
	}
}

// parseVolume 从 `volume is 2 in range [0..30]` 里取当前值和上限。
func parseVolume(text string) (cur, max int) {
	m := reVolume.FindStringSubmatch(text)
	if m == nil {
		return 0, 0
	}
	cur, _ = strconv.Atoi(m[1])
	max, _ = strconv.Atoi(m[2])
	return cur, max
}

// 注意别写成 [^0-9]*(\d+)：那会把 "[0..30]" 里的 0 当成上限。
var reVolume = regexp.MustCompile(`volume is (\d+) in range \[\d+\.\.(\d+)\]`)

// player 探测本机可用的命令行播放器（缓存 10 分钟），空字符串表示都没有。
func (h *ChimeHub) player() string {
	now := h.now()
	h.mu.Lock()
	if !h.playerChecked.IsZero() && now.Sub(h.playerChecked) < 10*time.Minute {
		name := h.playerName
		h.mu.Unlock()
		return name
	}
	h.mu.Unlock()

	name := ""
	if !h.mock {
		if h.exec("command -v tinyplay", 4*time.Second).Code == 0 && h.ensureTickWav() != "" {
			name = "tinyplay"
		} else if h.exec("command -v stagefright", 4*time.Second).Code == 0 && h.ensureTickWav() != "" {
			name = "stagefright"
		}
	}

	h.mu.Lock()
	h.playerName, h.playerChecked = name, now
	h.mu.Unlock()
	return name
}

// ---------------------------------------------------------------- 发声

// Fire 报「at 这个时刻」的时间。force=true 时无视静默时段（面板上的「试听」用它）。
func (h *ChimeHub) Fire(at time.Time, force bool) (via string, text string, err error) {
	cfg := h.cfg.ChimeCopy()
	text = chimeText(at)
	via, err = h.play(cfg, text, cfg.SpeakTime, defaultSpeechRate)
	h.record(minuteKey(at)+"/"+via, at, via, text, err)
	return via, text, err
}

// play 按链路优先级把这一声放出去，返回实际用的通道名。
// speak=false 时只响提示音、不念文字；rate 是语速倍率（1.0 为正常）。
func (h *ChimeHub) play(cfg ChimeConfig, text string, speak bool, rate float64) (string, error) {
	if h.mock {
		return "mock", nil
	}

	// 调音量放在最前面：App、tinyplay、通知三条链路都吃媒体音量。
	// 还原得丢进 goroutine——这里 sleep 15 秒会把 /api/sound/test 卡成 15 秒才回。
	if cfg.BoostVolume && speak {
		restore := h.boostMediaVolume()
		defer func() { go restore() }()
	}

	if h.hasApp() {
		args := []string{"am", "broadcast", "--user", "0",
			"-a", "com.hotspot.panel.CHIME",
			"-p", "com.hotspot.panel",
			"--es", "text", text,
			"--ez", "tick", boolStr(cfg.Tick),
			"--ez", "speak", boolStr(speak),
			"--ef", "rate", fmtRate(rate)}
		res := h.exec(strings.Join(quoteAll(args), " "), 8*time.Second)
		if res.Code == 0 && !res.TimedOut {
			return "app", nil
		}
		// 广播失败就继续往下走，别让整点哑掉
	}

	switch h.player() {
	case "tinyplay":
		wav := h.ensureTickWav()
		if wav != "" {
			res := h.exec("tinyplay "+shellQuote(wav)+" -D 0 -d 0", 8*time.Second)
			if res.Code == 0 && !res.TimedOut {
				return "tinyplay", nil
			}
		}
		h.mu.Lock()
		h.playerName, h.playerChecked = "", time.Time{}
		h.mu.Unlock()
	case "stagefright":
		wav := h.ensureTickWav()
		if wav != "" {
			res := h.exec("stagefright -a -p "+shellQuote(wav), 8*time.Second)
			if res.Code == 0 && !res.TimedOut {
				return "stagefright", nil
			}
		}
		h.mu.Lock()
		h.playerName, h.playerChecked = "", time.Time{}
		h.mu.Unlock()
	}

	// 最后兜底：通知。系统通知音在有声音的场景下就是「滴」的一声。
	if err := notifyChime(text); err != nil {
		return "", err
	}
	return "notification", nil
}

func boolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// quoteAll 给一串参数里含空格的做引号处理。
func quoteAll(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if strings.ContainsAny(a, " '\"") {
			out[i] = shellQuote(a)
		} else {
			out[i] = a
		}
	}
	return out
}

// notifyChime 用独立 tag 发报时通知，和电量告警的 tag 分开，避免互相顶掉。
func notifyChime(body string) error {
	cmd := fmt.Sprintf("cmd notification post -S bigtext -t %s %s %s",
		shellQuote("整点报时"), shellQuote("hotspot_chime"), shellQuote(body))
	res := runCmd(cmd, 6*time.Second)
	if res.Code != 0 || res.TimedOut {
		txt := res.Text()
		if txt == "" {
			txt = "cmd notification 不可用"
		}
		return fmt.Errorf("%s", firstLine(txt))
	}
	return nil
}

// ---------------------------------------------------------------- 调度

// Poll 由后台 ticker 每几秒调一次：到整点/半点、不在静默段、这一分钟没响过才响。
func (h *ChimeHub) Poll(now time.Time) {
	cfg := h.cfg.ChimeCopy()
	if !shouldChime(now, cfg) {
		return
	}
	if inQuiet(now.Hour(), cfg.QuietFrom, cfg.QuietTo) {
		return
	}
	if h.alreadyDid(minuteKey(now)) {
		return
	}
	_, _, _ = h.Fire(now, false)
}

func (h *ChimeHub) alreadyDid(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastKey == key || strings.HasPrefix(h.lastKey, key+"/")
}

func (h *ChimeHub) record(key string, at time.Time, via, text string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastKey = key
	h.lastAt = at
	h.lastVia = via
	h.lastText = text
	if err != nil {
		h.lastErr = firstLine(err.Error())
	} else {
		h.lastErr = ""
	}
}

// ---------------------------------------------------------------- 对外状态

// Snapshot 给面板用的状态。
func (h *ChimeHub) Snapshot() map[string]any {
	cfg := h.cfg.ChimeCopy()

	h.mu.Lock()
	lastAt := h.lastAt
	lastVia := h.lastVia
	lastText := h.lastText
	lastErr := h.lastErr
	h.mu.Unlock()

	state := map[string]any{
		"config":        cfg,
		"app_installed": h.hasApp(),
		"player":        h.player(),
		"wav_path":      h.ensureTickWav(),
		"last_at":       "",
		"last_via":      lastVia,
		"last_text":     lastText,
		"last_error":    lastErr,
		"next_at":       h.nextChime(cfg),
	}
	if !lastAt.IsZero() {
		state["last_at"] = lastAt.Format("2006-01-02 15:04:05")
	}
	return state
}

// nextChime 算出下一次会响的时刻，面板直接显示，省得用户自己算。
func (h *ChimeHub) nextChime(cfg ChimeConfig) string {
	if !cfg.Enabled {
		return ""
	}
	now := h.now()
	base := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, now.Location())
	for i := 0; i < 48; i++ {
		t := base.Add(time.Duration(i) * 30 * time.Minute)
		if !t.After(now) {
			continue
		}
		if !shouldChime(t, cfg) {
			continue
		}
		if inQuiet(t.Hour(), cfg.QuietFrom, cfg.QuietTo) {
			continue
		}
		return t.Format("2006-01-02 15:04")
	}
	return ""
}

// SetConfig 校验并保存报时参数。
func (h *ChimeHub) SetConfig(c ChimeConfig) error {
	if c.QuietFrom < 0 || c.QuietFrom > 23 {
		return fmt.Errorf("静默起始小时应在 0~23")
	}
	if c.QuietTo < 0 || c.QuietTo > 23 {
		return fmt.Errorf("静默结束小时应在 0~23")
	}
	if !c.OnHour && !c.OnHalf {
		return fmt.Errorf("整点和半点至少要选一个，否则永远不响")
	}
	h.cfg.SetChime(c)
	return nil
}

// Test 面板「试听」：立刻响一次，返回用的链路，顺带把 WAV 准备好。
func (h *ChimeHub) Test() map[string]any {
	via, text, err := h.Fire(h.now(), true)
	out := map[string]any{"via": via, "text": text}
	if err != nil {
		out["error"] = firstLine(err.Error())
	}
	return out
}

// ---------------------------------------------------------------- 自定义播报

const (
	maxSpeakRunes     = 200  // 一条播报最长 200 个字，再长 TTS 会念到天荒地老
	defaultSpeechRate = 0.95 // 和 App 侧默认一致
)

// SpeechRequest 是「把一段文字念出来」的请求。字段留得比现在需要的宽一点，
// 后面接真正的 TTS（本地引擎或在线服务）时不用改协议。
type SpeechRequest struct {
	Text  string  `json:"text"`
	Tick  *bool   `json:"tick"`  // 先响一声「滴—哒」再念，缺省 true
	Speak *bool   `json:"speak"` // 是否真的朗读，缺省 true；false 只响提示音/发通知
	Rate  float64 `json:"rate"`  // 语速倍率，0.6~1.5，0 或缺省用默认 0.95
}

// sanitizeSpeech 清掉换行与控制字符、压缩空白、按字数截断。
// 直接把这串东西拼进 shell 命令，所以必须先把危险字符清掉。
func sanitizeSpeech(text string) string {
	var b strings.Builder
	prevSpace := false
	count := 0
	for _, r := range text {
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		if r == ' ' {
			if prevSpace {
				continue
			}
			prevSpace = true
		} else {
			prevSpace = false
		}
		b.WriteRune(r)
		count++
		if count >= maxSpeakRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// normalizeRate 把语速倍率夹到 0.6~1.5，0 视为默认。
func normalizeRate(v float64) float64 {
	if v <= 0 {
		return defaultSpeechRate
	}
	if v < 0.6 {
		return 0.6
	}
	if v > 1.5 {
		return 1.5
	}
	return v
}

// fmtRate 给 am broadcast --ef 用的定长小数（避免科学计数法）。
func fmtRate(v float64) string {
	return strconv.FormatFloat(normalizeRate(v), 'f', 2, 64)
}

// Speak 播一段任意文字。返回实际走的通道，以及「有没有真的念出来」。
// 没装 App 时只有 tinyplay/stagefright 的滴答或一条通知，文字念不出来，
// 这时 voice=false，调用方可以据此提示用户。
func (h *ChimeHub) Speak(req SpeechRequest) (via string, text string, voice bool, err error) {
	text = sanitizeSpeech(req.Text)
	if text == "" {
		return "", "", false, fmt.Errorf("要播的文字是空的")
	}
	rate := normalizeRate(req.Rate)
	speak := true
	if req.Speak != nil {
		speak = *req.Speak
	}
	cfg := h.cfg.ChimeCopy()
	if req.Tick != nil {
		cfg.Tick = *req.Tick
	}

	via, err = h.play(cfg, text, speak, rate)
	if err != nil {
		return via, text, false, err
	}
	voice = speak && via == "app"
	h.record(minuteKey(h.now())+"/speak", h.now(), via, text, nil)
	return via, text, voice, nil
}
