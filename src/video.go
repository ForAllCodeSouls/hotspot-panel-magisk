package main

// 投屏视频服务。
//
// 老实现是 `screencap -p` 循环截图，一帧 760ms（PNG 压缩全在 CPU），
// 客户端看到的是 1fps 的幻灯片。这里换成 scrcpy 同款思路：
// 让系统的 MediaCodec 硬编 H.264（screenrecord 直接吐裸码流），
// 服务端只做「切 NAL + 套 mp4 盒子」，一帧几毫秒，真 30fps。
//
// 几个必须处理的现实问题：
//   - screenrecord 单次最长 180 秒，到点自己退出 → 循环重启。重启后
//     码流时间戳会归零，所以 muxer 实例要复用，让时间轴接着往下走，
//     浏览器那边就不用处理 discontinuity。
//   - 画面静止时编码器几乎不出帧（实测 5 秒只有 208 字节）→ 靠心跳
//     重发最后一帧，否则 MSE 会卡住不动。
//   - 多个客户端共享一路编码，不能一人一个 screenrecord。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	videoTimeLimit = 160 // screenrecord 上限 180，留余量
	videoIdleGap   = 700 * time.Millisecond
	videoCacheMax  = 240 // 缓存自上个 IDR 起的段，给新客户端秒开
)

// videoProfile 是一档画质。手机屏幕通常 120Hz，编码器就按 120fps 出帧，
// 弱机或弱网吃不消。给用户一个往下调的档位，比什么都救急。
type videoProfile struct {
	Long    int // 长边像素上限
	Bitrate int
}

var videoProfiles = map[string]videoProfile{
	"low":  {Long: 720, Bitrate: 2000000},  // 324x720
	"std":  {Long: 960, Bitrate: 4500000},  // 432x960
	"high": {Long: 1200, Bitrate: 8000000}, // 540x1200
}

func profileOf(name string) (videoProfile, string) {
	if p, ok := videoProfiles[name]; ok {
		return p, name
	}
	return videoProfiles["std"], "std"
}

// errNoVideoYet 表示编码器还没吐出第一帧，前端可以稍后重试。
var errNoVideoYet = errors.New("编码器还没吐出关键帧")

// videoSub 是一路观看者，ch 里流的是已经封好的字节。
// videoChunk 把数据和它的到达时刻一起带过来，时间轴据此计算。
type videoChunk struct {
	data []byte
	at   time.Time
}

type videoSub struct {
	ch   chan []byte
	once sync.Once
}

func (s *videoSub) close() {
	s.once.Do(func() { close(s.ch) })
}

// ScreenVideo 管理一路 screenrecord 进程和它的订阅者。
type ScreenVideo struct {
	// 诊断用：最近一段时间里「帧数」和「到达间隔合计」，用来比对
	// 时间轴长度和真实墙钟是不是一致。
	statN     int
	statDt    time.Duration
	statAt    time.Time
	statChunk int
	mu        sync.Mutex
	subs      map[*videoSub]struct{}
	init      []byte
	codec     string
	width     int
	height    int
	sps       []byte
	pps       []byte
	cache     [][]byte // 自上个 IDR 起的段
	muxer     *mp4Muxer

	lastNals [][]byte // 最近一帧的裸 NAL，心跳重封用
	lastAt   time.Time

	prof     videoProfile
	profName string
	dropped  int64 // 因跟不上被踢掉的观看者人次，只做诊断

	running  bool
	cancel   context.CancelFunc
	frames   int64
	startAt  time.Time
	lastErr  string
	restarts int
}

func newScreenVideo() *ScreenVideo {
	cleanupStaleRecorder()
	p, name := profileOf("")
	return &ScreenVideo{
		subs:     map[*videoSub]struct{}{},
		muxer:    newMP4Muxer(),
		prof:     p,
		profName: name,
	}
}

// cleanupStaleRecorder 收尸上一次进程留下的 screenrecord。
// 面板被 kill -9 时子进程会变成孤儿继续占着 MediaCodec，再起新的就会互相
// 抢编码器——真机上见过 4 个 screenrecord 并存、画面反而卡成一帧。
// 只按我们独有的参数特征杀，不动用户自己录屏的那个。
func cleanupStaleRecorder() {
	runCmd(`pkill -f "screenrecord --output-format=h264"`, 2*time.Second)
	time.Sleep(300 * time.Millisecond)
}

// Info 给前端探测用。
func (v *ScreenVideo) Info() map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := map[string]any{
		"running":  v.running,
		"ready":    v.init != nil,
		"codec":    v.codec,
		"width":    v.width,
		"height":   v.height,
		"fps":      v.fpsLocked(),
		"frames":   v.frames,
		"subs":     len(v.subs),
		"error":    v.lastErr,
		"restarts": v.restarts,
		"profile":  v.profName,
		"dropped":  v.dropped,
	}
	if !v.startAt.IsZero() {
		out["uptime_s"] = int(time.Since(v.startAt).Seconds())
	}
	if !v.lastAt.IsZero() {
		out["last_frame_age_s"] = time.Since(v.lastAt).Seconds()
	}
	return out
}

func (v *ScreenVideo) fpsLocked() int {
	if v.startAt.IsZero() || v.frames < 2 {
		return 0
	}
	el := time.Since(v.startAt).Seconds()
	if el < 1 {
		return 0
	}
	return int(float64(v.frames) / el)
}

// Ensure 确保编码进程在跑。
func (v *ScreenVideo) Ensure() {
	v.mu.Lock()
	if v.running {
		v.mu.Unlock()
		return
	}
	v.running = true
	ctx, cancel := context.WithCancel(context.Background())
	v.cancel = cancel
	v.mu.Unlock()
	go v.loop(ctx)
}

// SetProfile 切换到指定画质档。档位真的变了就重启编码器，
// 老观看者会被断开，前端重连后按新尺寸重新拿 init。
func (v *ScreenVideo) SetProfile(name string) string {
	p, key := profileOf(name)
	v.mu.Lock()
	if v.profName == key {
		v.mu.Unlock()
		return key
	}
	v.prof, v.profName = p, key
	v.mu.Unlock()
	v.Stop()
	v.Ensure()
	return key
}

// Stop 主动停掉编码，释放 MediaCodec。可重复调用。
func (v *ScreenVideo) Stop() {
	v.mu.Lock()
	if !v.running && v.cancel == nil {
		v.mu.Unlock()
		return
	}
	cancel := v.cancel
	v.cancel = nil
	v.running = false
	subs := v.subs
	v.subs = map[*videoSub]struct{}{}
	v.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for s := range subs {
		s.close()
	}
}

func (v *ScreenVideo) loop(ctx context.Context) {
	for ctx.Err() == nil {
		err := v.runOnce(ctx)
		if err == nil || ctx.Err() != nil {
			continue
		}
		asleep := errors.Is(err, errScreenAsleep)
		v.mu.Lock()
		v.lastErr = err.Error()
		if !asleep {
			v.restarts++
		}
		subs := len(v.subs)
		v.mu.Unlock()
		// 屏幕熄着不是故障，是常态：别一秒一次地重启编码器刷日志、
		// 也别让面板显示"重启了 800 次"。
		//
		// 真机上熄屏一整夜时，5 秒一次 fork screenrecord 纯属白烧电——每次
		// 起来才发现"还是黑的"。改成 20 秒看一眼；连观众都没有（没人开
		// 实时画面）就 30 秒，等有人点「实时画面」自然会重连。
		// 熄屏也不计入 restarts，那个计数是给"真故障"看的。
		wait := time.Second
		if asleep {
			wait = 20 * time.Second
			if subs == 0 {
				wait = 30 * time.Second
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// screenArgs 按屏幕尺寸算录制参数。
func screenArgs(p videoProfile) []string {
	args := []string{
		"--output-format=h264",
		fmt.Sprintf("--bit-rate=%d", p.Bitrate),
		fmt.Sprintf("--time-limit=%d", videoTimeLimit),
	}
	if w, h := probeScreenSize(); w > 0 {
		tw, th := fitSize(w, h, p.Long)
		args = append(args, fmt.Sprintf("--size=%dx%d", tw, th))
	}
	return append(args, "-")
}

// fitSize 等比缩到长边不超过 max，取偶数（编码器要求）。
func fitSize(w, h, max int) (int, int) {
	long := w
	if h > long {
		long = h
	}
	if long <= 0 {
		return 0, 0
	}
	if long <= max {
		return w &^ 1, h &^ 1
	}
	tw := (w * max / long) &^ 1
	th := (h * max / long) &^ 1
	if tw < 2 {
		tw = 2
	}
	if th < 2 {
		th = 2
	}
	return tw, th
}

// probeScreenSize 读 `wm size`，形如 "Physical size: 1080x2400"。
func probeScreenSize() (int, int) {
	r := runCmd("wm size", 3*time.Second)
	if r.Code != 0 || r.Out == "" {
		return 0, 0
	}
	out := r.Out
	for _, line := range strings.Split(out, "\n") {
		i := strings.Index(line, "size:")
		if i < 0 {
			continue
		}
		part := strings.TrimSpace(line[i+5:])
		if j := strings.IndexByte(part, ' '); j > 0 {
			part = part[:j]
		}
		wh := strings.SplitN(part, "x", 2)
		if len(wh) != 2 {
			continue
		}
		w, _ := strconv.Atoi(strings.TrimSpace(wh[0]))
		h, _ := strconv.Atoi(strings.TrimSpace(wh[1]))
		if w > 0 && h > 0 {
			return w, h
		}
	}
	return 0, 0
}

// screenIsAwake 屏幕当前是不是真亮着。
func screenIsAwake() bool {
	r := runCmd("dumpsys power | grep -m1 mWakefulness=", 2*time.Second)
	return strings.Contains(r.Out, "mWakefulness=Awake")
}

// waitScreenAwake 等屏幕真的翻成 Awake，最多等 d。
//
// 发完 KEYCODE_WAKEUP 立刻查 mWakefulness 大概率还是 Dozing：Display 从
// Dozing 到 Awake 要走几百毫秒到两秒。真机上就出现过"点了实时画面、屏幕
// 明明亮了，接口却回 409 屏幕熄着"，所以这里必须轮询等，不能睡 350ms 就查。
func waitScreenAwake(d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if screenIsAwake() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// errScreenAsleep 屏幕熄着，screenrecord 不会出帧。
//
// 这里原来会主动 `input keyevent 224` 叫醒屏幕、再 `wm dismiss-keyguard` 过锁屏。
// 结果是：只要有人（面板页、App、别的脚本）连着投屏流，进程一重启手机就被点亮，
// 锁屏还被抹掉——用户完全不知道是谁干的，只觉得"这玩意儿老搞我手机亮屏"。
// 点亮和解锁都必须是用户自己点「唤醒」才做的事，投屏只负责看。
var errScreenAsleep = errors.New("屏幕熄着（Dozing/OFF），先点「唤醒」再看实时画面")

// runOnce 起一次 screenrecord 并读到它自己退出（160 秒上限）。
func (v *ScreenVideo) runOnce(ctx context.Context) error {
	// 真机实测：屏幕 Dozing 时起的 screenrecord 会一直活着但永不出帧
	// （frames 恒为 0）。叫醒屏幕是"改动用户设备状态"的动作，不在这里做，
	// 直接报错让面板引导用户自己点「唤醒」。
	if !screenIsAwake() {
		return errScreenAsleep
	}

	v.mu.Lock()
	prof := v.prof
	// 换档后旧 init 已经不是这个尺寸了，必须清掉，让 Subscribe 重等关键帧
	v.init = nil
	v.cache = v.cache[:0]
	v.width, v.height = 0, 0
	v.mu.Unlock()

	cmd := exec.CommandContext(ctx, "/system/bin/screenrecord", screenArgs(prof)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 screenrecord 失败：%w", err)
	}

	// 每次退出都必须 Wait 回收：只 Kill 不 Wait 会留下僵尸进程，
	// 真机上测到过 4 个 Z 状态的 screenrecord 挂在面板进程下面。
	var waitOnce sync.Once
	wait := func() { waitOnce.Do(func() { _ = cmd.Wait() }) }
	defer wait()

	v.mu.Lock()
	v.startAt = time.Now()
	v.frames = 0
	v.lastErr = ""
	v.lastAt = time.Time{}
	v.mu.Unlock()

	chunks := make(chan videoChunk, 256)
	go func() {
		defer close(chunks)
		buf := make([]byte, 64<<10)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				select {
				case chunks <- videoChunk{data: cp, at: time.Now()}:
				case <-ctx.Done():
					return // 别卡在发送上泄漏 goroutine
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// emit 把一帧封成 moof+mdat 并广播给所有订阅者。
	// ticks 必须由调用方算好：管道一次 Read 会带回好几帧，它们的到达时间
	// 几乎相同，如果每帧各自取"距上一帧的间隔"，除第一帧外全会被压到下限，
	// 时间轴被压短（真机上实测快放 1.5 倍）。所以按"本批到达间隔 ÷ 本批帧数"
	// 均摊，下面的调用点就是这么算的。
	emit := func(nals [][]byte, idr bool, ticks uint32, hb bool) {
		if len(nals) == 0 {
			return
		}
		v.mu.Lock()
		seg := v.muxer.Segment(nals, idr, ticks)
		if seg == nil {
			v.mu.Unlock()
			return
		}
		if !hb {
			v.frames++
		}
		v.lastAt = time.Now()
		v.lastNals = nals
		if idr {
			v.cache = v.cache[:0]
		}
		if len(v.cache) < videoCacheMax {
			v.cache = append(v.cache, seg)
		}
		// 广播必须在锁内做：失败就直接把这一路关掉，而关 channel 必须和
		// 发送互斥，否则另一路 emit 正在发就会 panic。
		// 注意这里**绝不能丢单帧**：H.264 的 P 帧依赖前帧，丢一个之后
		// MSE 会整段拒收，画面永久定住——这正是"看着看着就不动了"的由来。
		for s := range v.subs {
			select {
			case s.ch <- seg:
			default:
				s.close()
				delete(v.subs, s)
				v.dropped++
				log.Printf("投屏观众跟不上，已断开这一路（会让前端重连拿新关键帧）")
			}
		}
		v.mu.Unlock()
	}

	// pending 是"还没凑齐的一帧"（一个帧可能被拆在两个 chunk 里），
	// 凑齐后在下面按批排放。
	var pending [][]byte
	pendingIDR := false
	flush := func() {
		if len(pending) > 0 {
			emit(pending, pendingIDR, v.gapLocked(), false)
		}
		pending = nil
		pendingIDR = false
	}

	parser := newAnnexBParser()
	ticker := time.NewTicker(videoIdleGap / 2)
	defer ticker.Stop()

	var lastChunkAt time.Time

	for {
		select {
		case <-ctx.Done():
			if cmd.Process != nil {
				cmd.Process.Kill()
			}
			wait()
			return nil

		case c, ok := <-chunks:
			if !ok {
				flush()
				wait()
				if msg := strings.TrimSpace(errBuf.String()); msg != "" {
					return fmt.Errorf("screenrecord 退出：%s", firstLine(msg))
				}
				return nil
			}
			// 用「数据到达时刻」而不是「出队时刻」：读 goroutine 会提前把
			// 好几批塞进 channel，出队间隔反映的是本进程的处理速度，
			// 拿它算帧时长会把时间轴压短（真机实测压了 40%）。
			dt := c.at.Sub(lastChunkAt)
			lastChunkAt = c.at
			chunk := c.data
			v.mu.Lock()
			v.statChunk++
			v.mu.Unlock()

			// 先把这批数据切成完整帧，尾部不完整的留在 pending 里等下一批。
			var frames [][][]byte
			var idrs []bool
			for _, nal := range parser.feed(chunk) {
				switch nalType(nal) {
				case 7:
					v.setParam(nal, nil)
				case 8:
					v.setParam(nil, nal)
				case 1, 5:
					if len(pending) > 0 && firstSliceOfFrame(nal) {
						frames = append(frames, pending)
						idrs = append(idrs, pendingIDR)
						pending = nil
						pendingIDR = false
					}
					pending = append(pending, nal)
					if nalType(nal) == 5 {
						pendingIDR = true
					}
				}
			}
			if len(frames) == 0 {
				continue
			}
			if dt <= 0 {
				// 第一批发出去时还没有参照点，按 80fps 估一个，后面就准了
				dt = time.Duration(len(frames)) * 12 * time.Millisecond
			}
			// 本批的到达间隔摊到本批排出的帧上，保证时间轴跟着真实时间走。
			per := dt / time.Duration(len(frames))
			ticks := uint32(per.Seconds() * 90000)
			if ticks < 555 {
				ticks = 555 // 上限约 160fps，再快的编码器也不至于
			}
			if ticks > 4500 {
				ticks = 4500 // 50ms：管道偶尔攒一批时别把时间轴拉长
			}
			v.mu.Lock()
			v.statN += len(frames)
			v.statDt += dt
			if v.statAt.IsZero() {
				v.statAt = time.Now()
			}
			diag := time.Since(v.statAt) > 3*time.Second
			var sn, sc int
			var sd time.Duration
			var sw time.Duration
			if diag {
				sn, sc, sd = v.statN, v.statChunk, v.statDt
				sw = time.Since(v.statAt)
				v.statN, v.statDt, v.statChunk, v.statAt = 0, 0, 0, time.Now()
			}
			v.mu.Unlock()
			if diag {
				log.Printf("视频节拍：%d 帧 / %d 批 / dt 合计 %.2fs / 墙钟 %.2fs",
					sn, sc, sd.Seconds(), sw.Seconds())
			}
			for i, f := range frames {
				emit(f, idrs[i], ticks, false)
			}

		case <-ticker.C:
			// 心跳：画面静止时编码器不出帧，MSE 会停住。
			// 用同一份 NAL 重新封一帧（内容不变，只推进时间轴），
			// 顺带让缓冲区的 currentTime 一直往前走。
			v.mu.Lock()
			ready := v.init != nil
			idle := time.Since(v.lastAt)
			nals := v.lastNals
			v.mu.Unlock()
			if ready && len(nals) > 0 && idle > videoIdleGap {
				cp := make([][]byte, len(nals))
				copy(cp, nals)
				hb := uint32(idle.Seconds() * 90000)
				if hb < 3000 {
					hb = 3000
				}
				if hb > 9000 {
					hb = 9000
				}
				emit(cp, false, hb, true)
			}
		}
	}
}

// setParam 收下 SPS/PPS，齐了就重建 init segment。
func (v *ScreenVideo) setParam(sps, pps []byte) {
	v.mu.Lock()
	if len(sps) > 0 {
		v.sps = append([]byte{}, sps...)
	}
	if len(pps) > 0 {
		v.pps = append([]byte{}, pps...)
	}
	if len(v.sps) == 0 || len(v.pps) == 0 {
		v.mu.Unlock()
		return
	}
	w, h := v.width, v.height
	if w == 0 {
		pw, ph := probeScreenSize()
		w, h = fitSize(pw, ph, v.prof.Long)
	}
	v.muxer.setParam(v.sps, v.pps, w, h)
	init := v.muxer.Init()
	v.codec = v.muxer.Codec()
	v.width, v.height = w, h
	hadInit := v.init != nil
	changed := !bytes.Equal(v.init, init)
	v.init = init

	// 分辨率/编码参数真的变了（典型是旋转屏幕），旧客户端的 avcC 已经对不上
	// 新码流了。MSE 不允许往同一个 SourceBuffer 里再塞一个 init segment，
	// 所以这里直接把老连接踢掉，让它们重连拿新 init——比让画面花掉清楚得多。
	var kick []*videoSub
	var subs []*videoSub
	if changed {
		if hadInit {
			for s := range v.subs {
				kick = append(kick, s)
			}
			v.subs = map[*videoSub]struct{}{}
		} else {
			for s := range v.subs {
				subs = append(subs, s)
			}
		}
	}
	v.mu.Unlock()

	for _, s := range kick {
		s.close()
	}
	for _, s := range subs {
		select {
		case s.ch <- init:
		default:
		}
	}
}

// gapLocked 按到上一帧的实际间隔算时长（90kHz），夹在 1~100ms。
//
// 下限必须是 1ms 而不是 10ms：Android 11 的 screenrecord 没有 --max-fps，
// 它按屏幕刷新率出帧，120Hz 机器上实测能到 54fps（18ms/帧）。如果按 10ms
// 封时间戳，60fps 的码流会被写成 100fps，播放时整体快放。
func (v *ScreenVideo) gapLocked() uint32 {
	if v.lastAt.IsZero() {
		return 3000
	}
	d := uint32(time.Since(v.lastAt).Seconds() * 90000)
	if d < 90 {
		d = 90
	}
	if d > 9000 {
		d = 9000
	}
	return d
}

// Subscribe 注册一路观看者，立刻拿到 init + 缓存的关键帧，做到秒开。
func (v *ScreenVideo) Subscribe() (*videoSub, error) {
	v.mu.Lock()
	if v.init == nil {
		v.mu.Unlock()
		return nil, errNoVideoYet
	}
	s := &videoSub{ch: make(chan []byte, 512)}
	v.subs[s] = struct{}{}
	init := v.init
	cache := append([][]byte{}, v.cache...)
	v.mu.Unlock()

	s.ch <- init
	for _, seg := range cache {
		select {
		case s.ch <- seg:
		default:
		}
	}
	return s, nil
}

func (v *ScreenVideo) Unsubscribe(s *videoSub) {
	v.mu.Lock()
	delete(v.subs, s)
	n := len(v.subs)
	v.mu.Unlock()
	s.close()
	if n > 0 {
		return
	}
	// 最后一个观众走了，先别急着停：刷新页面、切标签都会造成瞬间断连，
	// 立刻停再起重一次 screenrecord 会白闪一下，还可能两个实例抢屏幕。
	// 等 8 秒，期间有人回来就直接复用。
	go func() {
		time.Sleep(8 * time.Second)
		v.mu.Lock()
		idle := len(v.subs) == 0 && v.running
		v.mu.Unlock()
		if idle {
			v.Stop()
		}
	}()
}
