package main

// 屏幕画面模块。
//
// 三个能力：
//   1) 截屏。`screencap -p` 直接产出 PNG，原样转发给浏览器最省 CPU——
//      走 RGBA→Go 里再编码 JPEG 要多解一次 PNG，在 1080x2400 上每帧多花
//      几十毫秒，没必要。前端按容器宽度缩放显示，比后端缩图更划算。
//   2) 触摸注入。一律走 `/system/bin/input`，坐标是物理像素，前端按
//      画面实际尺寸换算。越界直接拒，别把点击打到状态栏上。
//   3) 「黑屏但画面照常」。关键不是关屏，是**只把背光写 0**：
//      屏幕的 Display Power 仍是 ON，SurfaceFlinger 照常合成，
//      screencap 拿到的是真实画面；人眼看到的是黑的。这才能一边不打扰
//      用户一边远程点屏幕。
//
// 黑屏的三个坑，都在真机上踩过：
//   · Display Power 一旦 OFF，screencap 出来是全黑图。所以进黑屏前必须先
//     WAKEUP + stayon，否则「黑屏」等于「看不见」。
//   · 自动亮度（screen_brightness_mode=1）会在几秒内把背光调回来。必须关掉
//     自动亮度，并且每 2 秒重写一次 sysfs，压住系统的自动调节。
//   · 进程崩了/模块重启，背光就永久停在 0，用户以为手机坏了。所以状态落盘，
//     启动时和收到退出信号时都强制恢复。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	screenFPS = 6
	// 默认档位（中）：1080 宽按 2 倍下采样 → 540，字还看得清，
	// 但 JPEG 只有几十 KB，弱网也拖得动。具体値见 screenQualities。
	screenGrabTimeout  = 4 * time.Second
	screenBlackoutTick = 2 * time.Second
	// 黑屏最多开这么久，到点自动恢复亮屏（防止进程被硬杀后一直不熄屏）
	screenBlackoutMax = 30 * time.Minute
	screenMaxViewers  = 4
	blackoutStateFile = "screen_blackout.json"
	qualityStateFile  = "screen_quality.json"
)

// 投屏画质三档。宽度决定下采样倍数（1080 → 720 是 1.5 倍，靠 step=1 输出
// 还是 1080 宽再缩放太亏），质量档只动 JPEG quant，不动分辨率。
// 弱网/远程看用 low，局域网看细节用 high。
var screenQualities = map[string]struct {
	Width int
	Q     int
}{
	"high":   {720, 80},
	"medium": {540, 72},
	"low":    {360, 62},
}

// 1×1 透明 PNG：mock 模式下当占位帧，e2e 靠它的头两个字节判断是 PNG。
var mockFramePNG, _ = base64.StdEncoding.DecodeString(
	"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")

var (
	reDisplayState = regexp.MustCompile(`Display Power: state=([A-Za-z]+)`)
	reScreenWake   = regexp.MustCompile(`mWakefulness=([A-Za-z]+)`)
	reWMSize       = regexp.MustCompile(`(\d+)x(\d+)`)
)

// blackoutState 是落盘的「黑屏前快照」，只为崩溃后能还原。
type blackoutState struct {
	At      int64  `json:"at"`
	Node    string `json:"node"`
	Raw     int    `json:"raw"`
	Setting int    `json:"setting"`
	Mode    int    `json:"mode"`
	StayOn  int    `json:"stay_on"`
	Timeout int    `json:"timeout"`
}

type ScreenHub struct {
	mock bool
	dir  string

	mu           sync.Mutex
	blackout     bool
	node         string
	nodeMax      int
	savedRaw     int
	savedSet     int
	savedMode    int
	savedStay    int
	savedTimeout int
	lastErr      string
	blackoutAt   time.Time
	nodeProbeAt  time.Time
	tickStop     chan struct{}

	qMu    sync.Mutex
	qLevel string

	frameMu    sync.Mutex
	frame      []byte
	pixW, pixH int
	frameSeq   int64
	frameAt    time.Time
	frameErr   string
	viewers    int

	stopLoop chan struct{}
}

func NewScreenHub(dir string, mock bool) *ScreenHub {
	h := &ScreenHub{
		mock:     mock,
		dir:      dir,
		qLevel:   "medium",
		stopLoop: make(chan struct{}),
	}
	h.loadQuality()
	go h.loop()
	// 上次是黑屏状态就说明进程没善终，先把背光还原再谈别的。
	h.RestoreFromDisk()
	return h
}

// ---------------------------------------------------------------- 抓帧

func (h *ScreenHub) loop() {
	interval := time.Second / screenFPS
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-h.stopLoop:
			return
		case <-ticker.C:
		}
		h.frameMu.Lock()
		viewers := h.viewers
		h.frameMu.Unlock()
		if viewers == 0 {
			// 没人看还每秒抓两帧 PNG，纯属拿 CPU 换热量。
			continue
		}
		png, err := h.grab()
		h.frameMu.Lock()
		if err == nil {
			h.frame, h.frameAt, h.frameErr = png, time.Now(), ""
			h.frameSeq++
		} else {
			h.frameErr = err.Error()
		}
		h.frameMu.Unlock()
	}
}

func (h *ScreenHub) AddViewer(delta int) {
	h.frameMu.Lock()
	h.viewers += delta
	if h.viewers < 0 {
		h.viewers = 0
	}
	h.frameMu.Unlock()
}

// WaitFrame 等一帧比 after 新的画面。用 20ms 轮询而不是 sync.Cond，
// 因为 Cond 没有超时，客户端一断开就可能永远挂着 goroutine。
func (h *ScreenHub) WaitFrame(after int64, timeout time.Duration) ([]byte, time.Time, int64, bool) {
	deadline := time.Now().Add(timeout)
	for {
		h.frameMu.Lock()
		seq, frame, at := h.frameSeq, h.frame, h.frameAt
		h.frameMu.Unlock()
		if seq > after && len(frame) > 0 {
			return frame, at, seq, true
		}
		if !time.Now().Before(deadline) {
			return nil, time.Time{}, seq, false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Frame 取一帧：缓存不超过 3 秒就直接用，否则现抓。
func (h *ScreenHub) Frame() ([]byte, error) {
	h.frameMu.Lock()
	frame, at, errText := h.frame, h.frameAt, h.frameErr
	h.frameMu.Unlock()
	if len(frame) > 0 && time.Since(at) < 3*time.Second && errText == "" {
		return frame, nil
	}
	return h.grab()
}

func (h *ScreenHub) grab() ([]byte, error) {
	if h.mock {
		return mockFramePNG, nil
	}
	_, width, quality := h.qualityPx()
	data, w, ht, err := screenCapJPEG(width, quality)
	if err != nil {
		return nil, err
	}
	h.frameMu.Lock()
	h.pixW, h.pixH = w, ht
	h.frameMu.Unlock()
	return data, nil
}

// screenCapJPEG 走 raw 截屏再自己压成 JPEG。
//
// 为什么不用 `screencap -p`：那一帧 740ms 全花在设备端 zlib 压缩上，
// 1080x2400 只能做到 0.8fps，面板看起来就是卡。raw 截屏只要 110ms——
// 系统只做一次内存拷贝，PNG 的压缩完全跳过。代价是 10MB 原始数据要从
// socket 传回来，但那是局域网内存带宽，比 CPU 压缩便宜得多。
// 拿到 RGBA 后自己在 Go 里下采样 2 倍再压 JPEG：几十毫秒，一帧总共 150ms 左右。
func screenCapJPEG(maxW, quality int) ([]byte, int, int, error) {
	var out, errOut bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), screenGrabTimeout)
	defer cancel()

	bin := "/system/bin/screencap"
	if !fileExists(bin) {
		bin = "screencap"
	}
	c := exec.CommandContext(ctx, bin)
	c.Stdout = &out
	c.Stderr = &errOut
	c.WaitDelay = time.Second

	err := c.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, 0, 0, fmt.Errorf("截屏超时（%s）", screenGrabTimeout)
	}
	if err != nil {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, 0, 0, fmt.Errorf("截屏失败：%s", firstLine(msg))
	}
	raw := out.Bytes()
	// raw 头：uint32 width / height / format，小端，共 12 字节。
	if len(raw) < 16 {
		return nil, 0, 0, fmt.Errorf("截屏输出太短（%d 字节）", len(raw))
	}
	w := int(uint32(raw[0]) | uint32(raw[1])<<8 | uint32(raw[2])<<16 | uint32(raw[3])<<24)
	ht := int(uint32(raw[4]) | uint32(raw[5])<<8 | uint32(raw[6])<<16 | uint32(raw[7])<<24)
	if w <= 0 || ht <= 0 || w > 20000 || ht > 20000 {
		return nil, 0, 0, fmt.Errorf("截屏尺寸异常：%dx%d", w, ht)
	}
	need := 12 + w*ht*4
	if len(raw) < need {
		return nil, 0, 0, fmt.Errorf("截屏数据不足：%d < %d", len(raw), need)
	}
	pix := raw[12:need]
	return rgbaToJPEG(pix, w, ht, maxW, quality)
}

var jpegBufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// rgbaToJPEG 按整数倍下采样（最近邻），再编码 JPEG。
// 步长是整数倍，只有在目标宽度不是除数时才退化为间隔更小的采样，
// 这比双线性插值省一个数量级的指令，肉眼看不出差别。
func rgbaToJPEG(pix []byte, w, h, maxW, quality int) ([]byte, int, int, error) {
	step := 1
	for w/step > maxW {
		step++
	}
	ow, oh := w/step, h/step
	if ow <= 0 || oh <= 0 {
		return nil, 0, 0, fmt.Errorf("缩放后尺寸异常：%dx%d", ow, oh)
	}
	img := image.NewRGBA(image.Rect(0, 0, ow, oh))
	for y := 0; y < oh; y++ {
		src := (y * step * w) * 4
		dst := y * img.Stride
		for x := 0; x < ow; x++ {
			i := src + x*step*4
			j := dst + x*4
			img.Pix[j] = pix[i]     // R
			img.Pix[j+1] = pix[i+1] // G
			img.Pix[j+2] = pix[i+2] // B
			img.Pix[j+3] = 0xff
		}
	}
	buf := jpegBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer jpegBufPool.Put(buf)
	if err := jpeg.Encode(buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, fmt.Errorf("JPEG 编码失败：%v", err)
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	return out, ow, oh, nil
}

// frameMIME 按文件头给 Content-Type：mock 下还是 PNG，真机是 JPEG。
func frameMIME(b []byte) string {
	if len(b) > 2 && b[0] == 0xff && b[1] == 0xd8 {
		return "image/jpeg"
	}
	return "image/png"
}

func screenCapPNG() ([]byte, error) {
	var out, errOut bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), screenGrabTimeout)
	defer cancel()

	bin := "/system/bin/screencap"
	if !fileExists(bin) {
		bin = "screencap"
	}
	c := exec.CommandContext(ctx, bin, "-p")
	c.Stdout = &out
	c.Stderr = &errOut
	c.WaitDelay = time.Second

	err := c.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("截屏超时（%s）", screenGrabTimeout)
	}
	if err != nil {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("截屏失败：%s", firstLine(msg))
	}
	data := out.Bytes()
	if len(data) < 8 || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return nil, fmt.Errorf("截屏输出不是 PNG（%d 字节）", len(data))
	}
	return data, nil
}

// Pixels 优先用上一次 raw 截屏记下的真实尺寸，
// 退回到 PNG 的 IHDR，最后退回 wm size。
func (h *ScreenHub) Pixels() (int, int) {
	h.frameMu.Lock()
	pixW, pixH := h.pixW, h.pixH
	frame := h.frame
	h.frameMu.Unlock()
	if pixW > 0 && pixH > 0 {
		return pixW, pixH
	}
	// 只有确实是 PNG 才按 PNG 头去读宽高（IHDR 固定在 16~23 字节）。
	// 缓存帧可能是 JPEG（raw 截屏自己压的），JPEG 的这几字节是量化表，
	// 读出来的"宽高"是随机数——之前就因此把 1080x2400 认成几十像素宽，
	// 于是"点一下屏幕"被判成坐标越界。
	if len(frame) >= 24 && frame[1] == 'P' && frame[2] == 'N' && frame[3] == 'G' {
		w := int(frame[16])<<24 | int(frame[17])<<16 | int(frame[18])<<8 | int(frame[19])
		ht := int(frame[20])<<24 | int(frame[21])<<16 | int(frame[22])<<8 | int(frame[23])
		if w > 0 && ht > 0 && w < 20000 && ht < 20000 {
			return w, ht
		}
	}
	if h.mock {
		return 1080, 2400
	}
	out := runText("wm size", 3*time.Second)
	var w, ht int
	// "Physical size: 1080x2400\nOverride size: 1080x2280" —— 取最后一个（override 优先）
	for _, m := range reWMSize.FindAllStringSubmatch(out, -1) {
		w, _ = strconv.Atoi(m[1])
		ht, _ = strconv.Atoi(m[2])
	}
	if w == 0 || ht == 0 {
		return 1080, 2400
	}
	return w, ht
}

// ---------------------------------------------------------------- 背光

// pickNode 找可写的背光节点。优先 panel0-backlight，其次 lcd-backlight，
// 再其次用第一个能读到 max_brightness 的节点。
//
// 这里不能靠进程内 os.Stat/ReadFile 探测：hotspotd 跑在 u:r:magisk:s0 域，
// SELinux enforcing 时直接读 /sys/class/backlight/*/brightness 会 EACCES
// （readIntFile 拿不到值就返回 0，看起来和「节点不存在」一模一样）。
// 真机上一加 8T 明明有 /sys/class/backlight/panel0-backlight 且 max=2047，
// 面板里却显示 node=""、max_brightness=0，黑屏功能整个不可用，就是这么来的。
// 统一走 su 的 shell 探测，和面板其它命令同一个权限面。
func (h *ScreenHub) pickNode() (string, int) {
	script := `for d in /sys/class/backlight/*/brightness /sys/class/leds/*backlight*/brightness; do ` +
		`[ -e "$d" ] || continue; ` +
		`m=$(cat "$(dirname "$d")/max_brightness" 2>/dev/null); ` +
		`echo "$d|$m"; done`
	out := runText(script, 4*time.Second)

	type cand struct {
		path string
		max  int
	}
	var list []cand
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		i := strings.LastIndex(line, "|")
		if i <= 0 {
			continue
		}
		p := strings.TrimSpace(line[:i])
		if !strings.HasPrefix(p, "/sys/") {
			continue
		}
		max := atoiSafe(strings.TrimSpace(line[i+1:]))
		if max <= 0 {
			// 少数 leds 节点没有 max_brightness，按 255 处理
			max = 255
		}
		list = append(list, cand{p, max})
	}
	if len(list) == 0 {
		return "", 0
	}
	for _, want := range []string{"panel0", "lcd-backlight"} {
		for _, c := range list {
			if strings.Contains(c.path, want) {
				return c.path, c.max
			}
		}
	}
	return list[0].path, list[0].max
}

func readIntFile(path string) int {
	if b, err := os.ReadFile(path); err == nil {
		if v, e := strconv.Atoi(strings.TrimSpace(string(b))); e == nil {
			return v
		}
	}
	// 进程内读被 SELinux 拦下时退回 shell
	out := strings.TrimSpace(runText("cat "+path+" 2>/dev/null", 2*time.Second))
	v, _ := strconv.Atoi(out)
	return v
}

func writeIntFile(path string, v int) error {
	s := strconv.Itoa(v)
	if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		_, werr := f.WriteString(s)
		f.Close()
		if werr == nil {
			return nil
		}
	}
	// 进程内写不进去时退回 shell（root 走 su 一定能写）
	out := strings.TrimSpace(runText(fmt.Sprintf("echo %s > %s", s, path), 2*time.Second))
	if out != "" {
		return fmt.Errorf("写 %s 失败：%s", path, out)
	}
	return nil
}

func getSettingInt(ns, key string) int {
	out := strings.TrimSpace(runText(fmt.Sprintf("settings get %s %s", ns, key), 2*time.Second))
	v, _ := strconv.Atoi(out)
	return v
}

func putSettingInt(ns, key string, v int) {
	runText(fmt.Sprintf("settings put %s %s %d", ns, key, v), 2*time.Second)
}

func setStayOn(on bool) {
	arg := "false"
	if on {
		arg = "true"
	}
	runText("svc power stayon "+arg, 2*time.Second)
}

// displayPower 返回 "ON"/"OFF"/"DOZE" 等，以及 mWakefulness。
func displayPower() (string, string) {
	out := runText("dumpsys power", 3*time.Second)
	state, wake := "", ""
	if m := reDisplayState.FindStringSubmatch(out); m != nil {
		state = strings.ToUpper(m[1])
	}
	if m := reScreenWake.FindStringSubmatch(out); m != nil {
		wake = m[1]
	}
	return state, wake
}

// ---------------------------------------------------------------- 黑屏开关

// BlackoutOn 当前是否处于黑屏模式。
func (h *ScreenHub) BlackoutOn() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.blackout
}

func (h *ScreenHub) SetBlackout(on bool) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if on == h.blackout {
		if on {
			return "已经在黑屏模式", nil
		}
		return "当前不是黑屏模式", nil
	}
	if on {
		return h.enableLocked()
	}
	return h.disableLocked()
}

func (h *ScreenHub) enableLocked() (string, error) {
	if h.mock {
		h.blackout = true
		h.blackoutAt = time.Now()
		return "已进入黑屏模式（mock）", nil
	}
	node, max := h.pickNode()
	if node == "" {
		return "", fmt.Errorf("本机没有可写的背光节点，黑屏用不了")
	}
	// 熄屏检查必须放在任何 settings put 之前。熄屏时 screencap 本来就是全黑帧，
	// 开黑屏没有意义；而为了"进黑屏"去点亮屏幕，正是用户抱怨"老亮我屏"的来源。
	// 让用户先自己点「唤醒」，再去开黑屏。
	if state, _ := displayPower(); state != "ON" {
		return "", fmt.Errorf("屏幕现在是熄着的，画面本来就是黑的；要开黑屏请先点「唤醒」")
	}
	raw := readIntFile(node)
	if raw <= 0 {
		raw = max / 2
		if raw <= 0 {
			raw = 128
		}
	}
	setting := getSettingInt("system", "screen_brightness")
	mode := getSettingInt("system", "screen_brightness_mode")
	stay := getSettingInt("global", "stay_on_while_plugged_in")
	timeout := getSettingInt("system", "screen_off_timeout")
	if timeout <= 0 {
		timeout = 30000
	}
	// stayon 只对「插电」生效。没插电时系统照旧按息屏超时灭屏，
	// Display Power 一变 OFF，画面就成了全黑图。所以黑屏期间把超时拉长。
	// 只拉 10 分钟：够采几百帧，又不会在进程被硬杀之后让手机 30 分钟不熄屏
	// （真机上就残留过一个 1800000，用户抱怨"老亮我屏"）。
	putSettingInt("system", "screen_off_timeout", 600000)

	setStayOn(true)

	putSettingInt("system", "screen_brightness_mode", 0)
	putSettingInt("system", "screen_brightness", 0)
	if err := writeIntFile(node, 0); err != nil {
		// 回滚必须一个不漏：常亮、息屏超时、亮度模式、亮度。少还任何一个，
		// 都会变成"进了黑屏又没进"却把系统设置改了没还回去。
		setStayOn(stay != 0)
		putSettingInt("system", "screen_off_timeout", timeout)
		putSettingInt("system", "screen_brightness_mode", mode)
		putSettingInt("system", "screen_brightness", setting)
		return "", fmt.Errorf("写背光节点失败：%v", err)
	}
	// 立刻读回一次：读不回 0 说明这个节点是只读的或系统马上覆盖了。
	if got := readIntFile(node); got != 0 {
		h.lastErr = fmt.Sprintf("背光写 0 后读回 %d，可能被系统覆盖", got)
	}

	h.blackout = true
	h.node, h.nodeMax = node, max
	h.savedRaw, h.savedSet, h.savedMode, h.savedStay = raw, setting, mode, stay
	h.savedTimeout = timeout
	h.blackoutAt = time.Now()
	h.lastErr = ""

	h.tickStop = make(chan struct{})
	go h.blackoutLoop(h.tickStop)
	h.saveState()

	return fmt.Sprintf("已进入黑屏模式：画面照常输出，背光关闭（原亮度 %d/%d），%s 后自动恢复",
		raw, max, screenBlackoutMax), nil
}

func (h *ScreenHub) disableLocked() (string, error) {
	if h.tickStop != nil {
		close(h.tickStop)
		h.tickStop = nil
	}

	if h.mock {
		h.blackout = false
		h.removeState()
		return "已恢复亮屏（mock）", nil
	}
	if h.node == "" {
		h.blackout = false
		h.removeState()
		return "已退出黑屏（没有记录到背光节点）", nil
	}

	// 恢复顺序：先还背光，再还设置，最后还 stayon —— 反过来的话
	// stayon=false 可能立刻触发灭屏，写回去的亮度值感觉白写。
	// 但**背光写失败也必须继续还设置**：节点被系统重挂很常见，一旦提前 return，
	// stay_on_while_plugged_in 和 screen_off_timeout 就会永久留在黑屏时的值，
	// 表现成"插着电就永不熄屏"。真机上踩过，就是这么留下 7 和 1800000 的。
	backlightErr := writeIntFile(h.node, h.savedRaw)
	putSettingInt("system", "screen_brightness", h.savedSet)
	putSettingInt("system", "screen_brightness_mode", h.savedMode)
	if h.savedTimeout > 0 {
		putSettingInt("system", "screen_off_timeout", h.savedTimeout)
	}
	setStayOn(h.savedStay != 0)
	h.blackout = false
	h.removeState()
	if backlightErr != nil {
		return "", fmt.Errorf("恢复背光失败：%v（亮度与常亮设置已还原）", backlightErr)
	}
	return fmt.Sprintf("已恢复亮屏（背光 %d）", h.savedRaw), nil
}

// blackoutLoop 每 2 秒压一次背光，每 10 秒查一次 Display Power。
// 自动亮度即使关了模式，某些 ROM 的场景识别仍会写背光，必须持续压住。
func (h *ScreenHub) blackoutLoop(stop chan struct{}) {
	ticker := time.NewTicker(screenBlackoutTick)
	defer ticker.Stop()
	n := 0
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		h.mu.Lock()
		// 忘关的护栏：黑屏最长 screenBlackoutMax，到点自己恢复。
		// 没有这条，一次黑屏没退出就等于把手机的常亮/息屏超时改了一直不还。
		if h.blackout && !h.blackoutAt.IsZero() && time.Since(h.blackoutAt) > screenBlackoutMax {
			if msg, err := h.disableLocked(); err != nil {
				log.Printf("黑屏超时自动恢复失败：%v", err)
			} else {
				log.Printf("黑屏已满 %s，自动恢复：%s", screenBlackoutMax, msg)
			}
			h.mu.Unlock()
			return
		}
		if !h.blackout || h.node == "" {
			h.mu.Unlock()
			return
		}
		node, raw := h.node, h.savedRaw
		h.mu.Unlock()

		if err := writeIntFile(node, 0); err != nil {
			h.mu.Lock()
			h.lastErr = "背光压制失败：" + err.Error()
			h.mu.Unlock()
		}
		// 写完必须复查一次。写背光在锁外，如果正好撞上"关黑屏"，
		// 就会出现 disableLocked 已经写好原亮度、这里又补一刀 0 的情况——
		// 状态显示"已恢复亮屏"，手机却还是黑的。真机上踩过。
		h.mu.Lock()
		still := h.blackout
		h.mu.Unlock()
		if !still {
			writeIntFile(node, raw)
			return
		}
		n++
		if n%2 == 0 {
			state, _ := displayPower()
			if state != "ON" {
				wakeScreen("黑屏保持")
				setStayOn(true)
			}
		}
	}
}

// RestoreOnExit 由 main 在收到 SIGTERM 时调用，保证不留黑屏。
func (h *ScreenHub) RestoreOnExit() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.blackout {
		if msg, err := h.disableLocked(); err != nil {
			log.Printf("退出时恢复背光失败：%v", err)
		} else {
			log.Printf("退出时已恢复背光：%s", msg)
		}
	}
}

func (h *ScreenHub) statePath() string {
	return filepath.Join(h.dir, blackoutStateFile)
}

func (h *ScreenHub) saveState() {
	st := blackoutState{
		At:      time.Now().Unix(),
		Node:    h.node,
		Raw:     h.savedRaw,
		Setting: h.savedSet,
		Mode:    h.savedMode,
		StayOn:  h.savedStay,
		Timeout: h.savedTimeout,
	}
	b, _ := json.Marshal(st)
	if err := os.WriteFile(h.statePath(), b, 0o600); err != nil {
		log.Printf("写黑屏状态失败：%v", err)
	}
}

func (h *ScreenHub) removeState() {
	_ = os.Remove(h.statePath())
}

// RestoreFromDisk 启动自愈：上次进程没善终就把背光还回去。
func (h *ScreenHub) RestoreFromDisk() {
	path := h.statePath()
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var st blackoutState
	if err := json.Unmarshal(b, &st); err != nil || st.Node == "" {
		_ = os.Remove(path)
		return
	}
	if st.Node != "" && fileExists(st.Node) {
		if err := writeIntFile(st.Node, st.Raw); err != nil {
			log.Printf("启动恢复背光失败：%v", err)
		} else {
			log.Printf("启动自愈：上次退出时是黑屏模式，已把背光恢复到 %d", st.Raw)
		}
	}
	putSettingInt("system", "screen_brightness", st.Setting)
	putSettingInt("system", "screen_brightness_mode", st.Mode)
	if st.Timeout > 0 {
		putSettingInt("system", "screen_off_timeout", st.Timeout)
	}
	setStayOn(st.StayOn != 0)
	_ = os.Remove(path)
}

// ---------------------------------------------------------------- 触摸 / 按键 / 输入

func (h *ScreenHub) Tap(x, y int) (string, error) {
	w, ht := h.Pixels()
	if x < 0 || y < 0 || x > w || y > ht {
		return "", fmt.Errorf("坐标越界（画面 %dx%d）", w, ht)
	}
	if h.mock {
		return fmt.Sprintf("mock 点击 %d,%d", x, y), nil
	}
	woke := h.ensureAwake("投屏点击")
	res := runCmd(fmt.Sprintf("input tap %d %d", x, y), 3*time.Second)
	if res.Code != 0 {
		return "", fmt.Errorf("点击失败：%s", res.Fail())
	}
	log.Printf("投屏点击 %d,%d", x, y)
	msg := fmt.Sprintf("已点击 %d,%d", x, y)
	if woke {
		msg += "（屏幕本来熄着，已先唤醒再点）"
	}
	return msg, nil
}

func (h *ScreenHub) Swipe(x1, y1, x2, y2, ms int) (string, error) {
	w, ht := h.Pixels()
	for _, p := range [][2]int{{x1, y1}, {x2, y2}} {
		if p[0] < 0 || p[1] < 0 || p[0] > w || p[1] > ht {
			return "", fmt.Errorf("坐标越界（画面 %dx%d）", w, ht)
		}
	}
	if ms < 50 {
		ms = 50
	}
	if ms > 2000 {
		ms = 2000
	}
	if h.mock {
		return fmt.Sprintf("mock 滑动 %d,%d→%d,%d %dms", x1, y1, x2, y2, ms), nil
	}
	log.Printf("投屏滑动 %d,%d→%d,%d %dms", x1, y1, x2, y2, ms)
	woke := h.ensureAwake("投屏滑动")
	res := runCmd(fmt.Sprintf("input swipe %d %d %d %d %d", x1, y1, x2, y2, ms), 4*time.Second)
	if res.Code != 0 {
		return "", fmt.Errorf("滑动失败：%s", res.Fail())
	}
	msg := fmt.Sprintf("已滑动 %d,%d→%d,%d", x1, y1, x2, y2)
	if woke {
		msg += "（屏幕本来熄着，已先唤醒再滑）"
	}
	return msg, nil
}

// keyMap 只放行这几个键。放开任意 keycode 等于把手机变成玩具，
// 一个误触就能把自己锁在开机验证里。
var keyMap = map[string]int{
	"home":       3,
	"back":       4,
	"call":       5,
	"endcall":    6,
	"menu":       82,
	"appswitch":  187,
	"recent":     187,
	"power":      26,
	"wakeup":     224,
	"enter":      66,
	"del":        67,
	"volumeup":   24,
	"volumedown": 25,
	"mute":       164,
}

func (h *ScreenHub) Key(key string) (string, error) {
	low := strings.ToLower(strings.TrimSpace(key))
	code, ok := keyMap[low]
	if !ok {
		// 也允许直接传数字，范围收在 0~300 —— 覆盖常用按键，不至于放出
		// 一些奇怪的厂商私有码。
		n, err := strconv.Atoi(low)
		if err != nil || n < 0 || n > 300 {
			return "", fmt.Errorf("不支持的按键：%s", key)
		}
		code = n
	}
	if h.mock {
		return fmt.Sprintf("mock 按键 %d", code), nil
	}
	woke := h.ensureAwake("投屏按键")
	res := runCmd(fmt.Sprintf("input keyevent %d", code), 3*time.Second)
	if res.Code != 0 {
		return "", fmt.Errorf("按键失败：%s", res.Fail())
	}
	msg := fmt.Sprintf("已按键 %s(%d)", low, code)
	if woke {
		msg += "（屏幕本来熄着，已先唤醒）"
	}
	return msg, nil
}

// TypeText 输入文字。`input text` 用 %s 表示空格，且不认引号里的特殊字符，
// 所以先清洗：去掉单引号、换行、控制字符，再把空格换成 %s。
func (h *ScreenHub) TypeText(text string) (string, error) {
	cleaned := sanitizeInputText(text)
	if cleaned == "" {
		return "", fmt.Errorf("没有可输入的文字")
	}
	if h.mock {
		return "mock 输入 " + cleaned, nil
	}
	woke := h.ensureAwake("投屏输入")
	res := runCmd("input text "+shellQuote(cleaned), 4*time.Second)
	if res.Code != 0 {
		return "", fmt.Errorf("输入失败：%s", res.Fail())
	}
	msg := "已输入：" + strings.ReplaceAll(cleaned, "%s", " ")
	if woke {
		msg += "（屏幕本来熄着，已先唤醒）"
	}
	return msg, nil
}

func sanitizeInputText(text string) string {
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteRune(' ')
		case r < 0x20:
			// 控制字符直接丢
		case r == '\'' || r == '"':
			// input text 的引号处理很不稳，丢掉
		default:
			b.WriteRune(r)
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	if runes := []rune(s); len(runes) > 200 {
		s = string(runes[:200])
	}
	return strings.ReplaceAll(s, " ", "%s")
}

// ---------------------------------------------------------------- 状态

func (h *ScreenHub) Snapshot() map[string]any {
	w, ht := h.Pixels()
	state, wake := "", ""
	if !h.mock {
		state, wake = displayPower()
	} else {
		state, wake = "ON", "Awake"
	}

	h.mu.Lock()
	blackout, node, max, errText := h.blackout, h.node, h.nodeMax, h.lastErr
	saved := h.savedRaw
	probeAt := h.nodeProbeAt
	h.mu.Unlock()

	// 节点探测有可能在最开始那一下失败：面板常常是开机自启，那时屏幕还
	// Dozing，sysfs 的背光目录读不出来，于是 node 一直是空——面板上就会
	// 显示「节点：未找到」，黑屏按钮也用不了。亮屏后补探一次就正常了，
	// 这里做成「亮屏 + 没节点 + 距上次探测超过 10 秒」才重试，别每次
	// 请求都去跑一遍 shell。
	if node == "" && !h.mock && state == "ON" && time.Since(probeAt) > 10*time.Second {
		p, m := h.pickNode()
		h.mu.Lock()
		h.nodeProbeAt = time.Now()
		if p != "" {
			h.node, h.nodeMax = p, m
			node, max = p, m
		}
		h.mu.Unlock()
	}

	h.frameMu.Lock()
	frameAt, frameErr := h.frameAt, h.frameErr
	h.frameMu.Unlock()

	cur := 0
	if node != "" && !h.mock {
		cur = readIntFile(node)
	}

	// 插电常亮 / 息屏超时是黑屏功能会动的两个系统设置。如果上次黑屏没还回去，
	// 表现就是"手机插着电永远不熄屏"——用户完全不知道是谁改的。
	// 这里把真实值报给面板，让面板能直接指出并一键还原。
	stayOn, timeoutMs := 0, 0
	leftover := false
	if !h.mock {
		stayOn = getSettingInt("global", "stay_on_while_plugged_in")
		timeoutMs = getSettingInt("system", "screen_off_timeout")
		leftover = !blackout && stayOn != 0
	}

	qLevel, qWidth, _ := h.qualityPx()
	out := map[string]any{
		"ok":               true,
		"stay_on":          stayOn,
		"screen_off_ms":    timeoutMs,
		"leftover_stay_on": leftover,
		"width":            w,
		"height":           ht,
		"display_state":    state,
		"wakefulness":      wake,
		"blackout":         blackout,
		"brightness":       cur,
		"max_brightness":   max,
		"saved_brightness": saved,
		"node":             node,
		"error":            errText,
		"quality":          qLevel,
		"quality_cn":       qualityCN(qLevel),
		"frame_width":      qWidth,
		"fps":              screenFPS,
		"frame_age_s":      0,
		"frame_error":      frameErr,
	}
	if !frameAt.IsZero() {
		out["frame_age_s"] = int(time.Since(frameAt).Seconds())
	}
	return out
}

// ---------------------------------------------------------------- 画质档位

// loadQuality 读上次选的档位；文件坏了就当没选过，用默认中档。
func (h *ScreenHub) loadQuality() {
	data, err := os.ReadFile(filepath.Join(h.dir, qualityStateFile))
	if err != nil {
		return
	}
	var v struct {
		Level string `json:"level"`
	}
	if json.Unmarshal(data, &v) != nil {
		return
	}
	if _, ok := screenQualities[v.Level]; ok {
		h.qLevel = v.Level
	}
}

// qualityPx 返回当前档位名与对应宽度、JPEG 质量。
func (h *ScreenHub) qualityPx() (string, int, int) {
	h.qMu.Lock()
	level := h.qLevel
	h.qMu.Unlock()
	q, ok := screenQualities[level]
	if !ok {
		level, q = "medium", screenQualities["medium"]
	}
	return level, q.Width, q.Q
}

// SetQuality 换画质档位。换完立刻丢掉缓存帧，否则面板还会先看到旧画质那一帧。
func (h *ScreenHub) SetQuality(level string) (string, error) {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		level = "medium"
	}
	q, ok := screenQualities[level]
	if !ok {
		return "", fmt.Errorf("画质只支持 high（720 宽）/ medium（540 宽）/ low（360 宽）")
	}
	h.qMu.Lock()
	h.qLevel = level
	h.qMu.Unlock()

	h.frameMu.Lock()
	h.frame, h.frameAt, h.frameErr = nil, time.Time{}, ""
	h.frameMu.Unlock()

	_ = os.MkdirAll(h.dir, 0o755)
	data, _ := json.Marshal(map[string]string{"level": level})
	tmp := filepath.Join(h.dir, qualityStateFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, filepath.Join(h.dir, qualityStateFile))
	}
	return fmt.Sprintf("投屏画质已切到 %s（%d 宽，JPEG 质量 %d）", qualityCN(level), q.Width, q.Q), nil
}

func qualityCN(level string) string {
	switch level {
	case "high":
		return "高清"
	case "low":
		return "省流"
	default:
		return "标准"
	}
}

func (h *ScreenHub) Close() {
	select {
	case <-h.stopLoop:
	default:
		close(h.stopLoop)
	}
}

// ---------------------------------------------------------------- HTTP 接口

// handleScreen：GET 返回画面与屏幕状态概览。
func (a *API) handleScreen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	if a.svc.screen == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "屏幕模块还没就绪"})
		return
	}
	writeJSON(w, http.StatusOK, a.svc.screen.Snapshot())
}

// handleScreenRestorePower：把黑屏功能动过的两个系统设置还回正常值。
// 只做"关插电常亮 + 息屏超时不超过 5 分钟"，不碰亮度与自动亮度。
func (a *API) handleScreenRestorePower(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.mock {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "mock 已还原"})
		return
	}
	if a.svc.screen.BlackoutOn() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "现在是黑屏模式，先点「恢复亮屏」"})
		return
	}
	runText("svc power stayon false", 3*time.Second)
	putSettingInt("global", "stay_on_while_plugged_in", 0)
	timeout := getSettingInt("system", "screen_off_timeout")
	if timeout <= 0 || timeout > 300000 {
		putSettingInt("system", "screen_off_timeout", 30000)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"output":     "已关闭插电常亮，息屏超时回到 30 秒",
		"stay_on":    getSettingInt("global", "stay_on_while_plugged_in"),
		"timeout_ms": getSettingInt("system", "screen_off_timeout"),
	})
}

// handleScreenQuality：GET 查当前画质档位，POST {"level":"high|medium|low"} 切换。
func (a *API) handleScreenQuality(w http.ResponseWriter, r *http.Request) {
	if a.svc.screen == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "屏幕模块还没就绪"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		level, width, q := a.svc.screen.qualityPx()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "level": level, "level_cn": qualityCN(level), "width": width, "jpeg_quality": q})
	case http.MethodPost:
		var body struct {
			Level string `json:"level"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		msg, err := a.svc.screen.SetQuality(body.Level)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		level, width, q := a.svc.screen.qualityPx()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg, "level": level, "width": width, "jpeg_quality": q})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

// handleScreenFrame：单帧画面（真机 JPEG，mock 下 PNG）。
func (a *API) handleScreenFrame(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	png, err := a.svc.screen.Frame()
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", frameMIME(png))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(png)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(png)
}

// handleScreenStream：multipart/x-mixed-replace 连续推帧，浏览器 <img> 直接吃。
func (a *API) handleScreenStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "当前连接不支持流式输出"})
		return
	}

	a.mu.Lock()
	if a.streams >= 8 {
		a.mu.Unlock()
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "并发连接过多"})
		return
	}
	a.streams++
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.streams--
		a.mu.Unlock()
	}()

	h := a.svc.screen
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=hpframe")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	h.AddViewer(1)
	defer h.AddViewer(-1)

	var seq int64
	for {
		select {
		case <-r.Context().Done():
			return
		default:
		}
		frame, _, gotSeq, ok := h.WaitFrame(seq, 3*time.Second)
		if !ok {
			// 没等到新帧也别干挂：发个空行保活，让代理和浏览器都知道连接还活着。
			if _, err := fmt.Fprint(w, "\r\n"); err != nil {
				return
			}
			flusher.Flush()
			continue
		}
		seq = gotSeq
		if _, err := fmt.Fprintf(w, "--hpframe\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n", frameMIME(frame), len(frame)); err != nil {
			return
		}
		if _, err := w.Write(frame); err != nil {
			return
		}
		if _, err := fmt.Fprint(w, "\r\n"); err != nil {
			return
		}
		flusher.Flush()
	}
}

// handleScreenTap：点一下。x/y 必填，用指针区分「没传」和「传 0」。
func (a *API) handleScreenTap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		X *int `json:"x"`
		Y *int `json:"y"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	if body.X == nil || body.Y == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "需要 x 和 y 坐标"})
		return
	}
	msg, err := a.svc.screen.Tap(*body.X, *body.Y)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
}

func (a *API) handleScreenSwipe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		X1 *int `json:"x1"`
		Y1 *int `json:"y1"`
		X2 *int `json:"x2"`
		Y2 *int `json:"y2"`
		MS int  `json:"ms"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	if body.X1 == nil || body.Y1 == nil || body.X2 == nil || body.Y2 == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "需要起点和终点坐标"})
		return
	}
	msg, err := a.svc.screen.Swipe(*body.X1, *body.Y1, *body.X2, *body.Y2, body.MS)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
}

func (a *API) handleScreenText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	msg, err := a.svc.screen.TypeText(body.Text)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
}

func (a *API) handleScreenKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	msg, err := a.svc.screen.Key(body.Key)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
}

// handleScreenBlackout：GET 读状态，POST 开关「黑屏但画面照常」。
func (a *API) handleScreenBlackout(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.svc.screen.Snapshot())
	case http.MethodPost:
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		if body.Enabled == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "需要 enabled"})
			return
		}
		msg, err := a.svc.screen.SetBlackout(*body.Enabled)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

// wakeScreen 是唯一允许点亮屏幕的入口。
//
// 以前 `input keyevent 224` 散在三处（黑屏循环、手动唤醒、投屏），谁点亮
// 了屏幕在日志里查不出来，用户只看到"手机莫名其妙亮了"。现在每处都带
// 来源标签，日志里一行就能定位。
func wakeScreen(tag string) {
	log.Printf("点亮屏幕[%s]", tag)
	runText("input keyevent 224", 2*time.Second)
}

// ensureAwake 在注入输入前确认显示器是亮的，返回是否补了唤醒。
//
// 熄屏（Dozing / Display OFF）时 InputDispatcher 会直接丢弃触摸事件，
// input tap 依然返回 0 —— 于是面板上"点了没反应"，日志里也看不到任何错误。
// 用户碰到"鼠标点不动画面"就是这个原因，所以这里先补一次 KEYCODE_WAKEUP 再注入。
func (h *ScreenHub) ensureAwake(tag string) bool {
	if h.mock {
		return false
	}
	if state, _ := displayPower(); state == "ON" {
		return false
	}
	wakeScreen(tag)
	for i := 0; i < 4; i++ {
		time.Sleep(120 * time.Millisecond)
		if state, _ := displayPower(); state == "ON" {
			return true
		}
	}
	return true
}

// handleScreenWake：把屏幕点亮，供「屏幕熄了画面是黑的」时手动唤醒。
// clientTag 把请求来源压成 "ip ua短名"，用来追"到底是谁点的唤醒"。
func clientTag(r *http.Request) string {
	ua := r.UserAgent()
	switch {
	case strings.Contains(ua, "HotspotPanel"):
		ua = "app"
	case strings.Contains(ua, "Chrome"):
		ua = "chrome"
	case strings.Contains(ua, "curl"):
		ua = "curl"
	default:
		if len(ua) > 24 {
			ua = ua[:24]
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return host + " " + ua
}

func (a *API) handleScreenWake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.mock {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "mock 唤醒"})
		return
	}
	wakeScreen("手动点唤醒 " + clientTag(r))
	state, wake := displayPower()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"output":        "已发送唤醒",
		"display_state": state,
		"wakefulness":   wake,
	})
}

// ---------------------------------------------------------------- 视频投屏（H.264）

// handleScreenVideoInfo：前端探测用。编码器是否就绪、用什么 codec、帧率多少。
func (a *API) handleScreenVideoInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	if a.video == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "视频模块没就绪"})
		return
	}
	// 点探测就顺手把编码器拉起来，等前端连流时已经有关键帧了
	a.video.Ensure()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "video": a.video.Info()})
}

// handleScreenVideo：一路裸 fMP4 字节流。
//
// 客户端用 fetch + ReadableStream 读，喂给 MediaSource——这是浏览器里
// 延迟最低的玩法，比 <img> 刷 MJPEG 少一层解码。响应体就是 init segment
// 紧接着一帧一个 moof+mdat，整个 body 可以无限长。
func (a *API) handleScreenVideo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "当前连接不支持流式输出"})
		return
	}
	if a.video == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "视频模块没就绪"})
		return
	}

	a.mu.Lock()
	if a.streams >= 8 {
		a.mu.Unlock()
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "并发连接过多"})
		return
	}
	a.streams++
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.streams--
		a.mu.Unlock()
	}()

	// 屏幕熄着就没必要起编码器：screenrecord 在 Dozing 下不出帧，
	// 起来也只能让前端干等 4 秒。
	//
	// 只有用户当次点击「实时画面」（带 wake=1）才允许点亮屏幕——那是一个
	// 明确的"我要看手机"的动作。自动重连、页面定时刷新一律不带，免得
	// 用户半夜被自己手机亮醒还找不到原因。
	// 唤醒只发 KEYCODE_WAKEUP，不碰锁屏：画面停在锁屏页，解锁仍需本人。
	if !a.svc.mock && !screenIsAwake() {
		if r.URL.Query().Get("wake") == "1" {
			wakeScreen("投屏带wake " + clientTag(r))
			waitScreenAwake(3 * time.Second)
		}
		if !screenIsAwake() {
			st, _ := displayPower()
			if st == "" {
				st = "OFF"
			}
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok":            false,
				"error":         errScreenAsleep.Error(),
				"display_state": st,
			})
			return
		}
	}

	// 画质档：?q=low|std|high。换档会重启编码器，前端重连后吃新尺寸。
	if q := r.URL.Query().Get("q"); q != "" {
		a.video.SetProfile(q)
	}
	a.video.Ensure()

	// 等第一组 SPS/PPS 到位，最多 4 秒（冷启动要拉 MediaCodec）。
	// 但如果编码器已经明确报错（没 root、screenrecord 不存在），就别让
	// 前端干等 4 秒才看到失败——给 800ms 宽限后直接返回错误。
	var sub *videoSub
	var err error
	start := time.Now()
	deadline := start.Add(4 * time.Second)
	for {
		sub, err = a.video.Subscribe()
		if err == nil {
			break
		}
		info := a.video.Info()
		if msg, _ := info["error"].(string); msg != "" && time.Since(start) > 800*time.Millisecond {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": msg})
			return
		}
		if time.Now().After(deadline) || r.Context().Err() != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(80 * time.Millisecond):
		}
	}
	defer a.video.Unsubscribe(sub)

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	if c := a.video.Info()["codec"]; c != nil {
		if cs, ok := c.(string); ok && cs != "" {
			w.Header().Set("X-Screen-Codec", cs)
		}
	}
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case buf, ok := <-sub.ch:
			if !ok {
				return
			}
			if _, err := w.Write(buf); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
