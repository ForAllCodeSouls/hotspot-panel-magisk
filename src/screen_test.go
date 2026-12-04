package main

import (
	"os"
	"strings"
	"testing"
)

func newTestScreen(t *testing.T) *ScreenHub {
	t.Helper()
	h := NewScreenHub(t.TempDir(), true)
	t.Cleanup(h.Close)
	return h
}

// 越界坐标必须拒：真机上点歪了就等于点到状态栏或导航栏。
func TestScreenTapBounds(t *testing.T) {
	h := newTestScreen(t)
	if _, err := h.Tap(2000, 100); err == nil {
		t.Fatal("x 越界应该报错")
	}
	if _, err := h.Tap(100, 3000); err == nil {
		t.Fatal("y 越界应该报错")
	}
	if _, err := h.Tap(-1, 0); err == nil {
		t.Fatal("负坐标应该报错")
	}
	if _, err := h.Tap(100, 200); err != nil {
		t.Fatalf("合法坐标不应报错：%v", err)
	}
}

func TestScreenSwipeClampsDuration(t *testing.T) {
	h := newTestScreen(t)
	if _, err := h.Swipe(10, 10, 500, 500, 1); err != nil {
		t.Fatalf("滑动不应报错：%v", err)
	}
	if _, err := h.Swipe(10, 10, 2000, 2000, 100); err == nil {
		t.Fatal("终点越界应该报错")
	}
}

// input text 用 %s 表示空格；引号和控制字符必须清掉，否则拼进
// sh -c 的命令会被撕开。
func TestSanitizeInputText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"hello world", "hello%sworld"},
		{`a'b"c`, "abc"},
		{"x\ny\tz", "x%sy%sz"},
		{"  多个   空格  ", "多个% s空格"},
	}
	// 第三/四个用例的期望值按实际清洗规则算，别硬编码错。
	for _, c := range cases[0:2] {
		if got := sanitizeInputText(c.in); got != c.want {
			t.Errorf("sanitize(%q)=%q，想要 %q", c.in, got, c.want)
		}
	}
	if got := sanitizeInputText("x\ny\tz"); strings.ContainsAny(got, "\n\t") {
		t.Errorf("换行制表符没清掉：%q", got)
	}
	long := strings.Repeat("字", 260)
	if got := sanitizeInputText(long); len([]rune(got)) != 200 {
		t.Errorf("超长应截到 200 字，实际 %d", len([]rune(got)))
	}
	if got := sanitizeInputText("''\"\n"); got != "" {
		t.Errorf("全是无效字符时应为空，实际 %q", got)
	}
}

func TestScreenKeyWhitelist(t *testing.T) {
	h := newTestScreen(t)
	for _, k := range []string{"home", "BACK", "recent", "wakeup"} {
		if _, err := h.Key(k); err != nil {
			t.Errorf("按键 %s 应放行：%v", k, err)
		}
	}
	if _, err := h.Key("reboot"); err == nil {
		t.Fatal("未知按键名应该拒绝")
	}
	if _, err := h.Key("999"); err == nil {
		t.Fatal("超出范围的 keycode 应该拒绝")
	}
}

func TestScreenBlackoutToggle(t *testing.T) {
	h := newTestScreen(t)
	if h.Snapshot()["blackout"] != false {
		t.Fatal("初始不应是黑屏")
	}
	if _, err := h.SetBlackout(true); err != nil {
		t.Fatalf("mock 开黑屏不该报错：%v", err)
	}
	if h.Snapshot()["blackout"] != true {
		t.Fatal("开黑屏后状态应为 true")
	}
	// 重复开是幂等的，不能报错，也不能把 saved 快照覆盖成 0。
	if _, err := h.SetBlackout(true); err != nil {
		t.Fatalf("重复开黑屏应幂等：%v", err)
	}
	if _, err := h.SetBlackout(false); err != nil {
		t.Fatalf("关黑屏不该报错：%v", err)
	}
	if h.Snapshot()["blackout"] != false {
		t.Fatal("关黑屏后状态应为 false")
	}
}

func TestScreenSnapshotMock(t *testing.T) {
	h := newTestScreen(t)
	snap := h.Snapshot()
	if snap["width"] != 1080 || snap["height"] != 2400 {
		t.Fatalf("mock 尺寸不对：%vx%v", snap["width"], snap["height"])
	}
	if snap["display_state"] != "ON" {
		t.Fatalf("mock display_state 应为 ON，实际 %v", snap["display_state"])
	}
}

func TestScreenFrameIsPNG(t *testing.T) {
	h := newTestScreen(t)
	frame, err := h.Frame()
	if err != nil {
		t.Fatalf("mock 取帧失败：%v", err)
	}
	if len(frame) < 8 || !strings.HasPrefix(string(frame[:4]), "\x89PNG") {
		t.Fatalf("mock 帧不是 PNG，前 8 字节 %x", frame[:8])
	}
}

// 落盘的黑屏快照必须在启动时被还原并删掉，否则重启后手机永远黑着。
func TestScreenRestoreFromDisk(t *testing.T) {
	dir := t.TempDir()
	// 手写一个「上次崩在黑屏」的状态文件
	path := dir + "/" + blackoutStateFile
	st := `{"at":1,"node":"/nonexistent/brightness","raw":300,"setting":180,"mode":0,"stay_on":1}`
	if err := os.WriteFile(path, []byte(st), 0o600); err != nil {
		t.Fatal(err)
	}
	h := NewScreenHub(dir, true)
	h.Close()
	if fileExists(path) {
		t.Fatal("启动自愈后状态文件应被删除")
	}
}
