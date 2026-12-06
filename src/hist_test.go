package main

import (
	"path/filepath"
	"testing"
	"time"
)

func newHistStore(t *testing.T) *TrafficStore {
	t.Helper()
	return &TrafficStore{
		path:     filepath.Join(t.TempDir(), "traffic.json"),
		date:     time.Now().Format("2006-01-02"),
		items:    map[string]*TrafficItem{},
		last:     map[string]int64{},
		histMAC:  map[string]bool{},
		baseline: true,
	}
}

// 同一分钟内多次采样只累加，不落点；跨过分钟边界才结成一个桶。
func TestFlushMinuteBuckets(t *testing.T) {
	ts := newHistStore(t)
	now := time.Now().Truncate(time.Minute)

	ts.mu.Lock()
	ts.ingestLocked(counterDumpA, now)
	ts.mu.Unlock()

	// 分钟内不结桶
	ts.FlushMinute(now.Add(30 * time.Second))
	if len(ts.hist) != 0 {
		t.Fatalf("同一分钟内不该结桶，实际 %d 个", len(ts.hist))
	}

	// 跨分钟后，基线轮产出一个全 0 的点（代表"这一分钟没流量"）
	ts.FlushMinute(now.Add(65 * time.Second))
	if len(ts.hist) != 1 {
		t.Fatalf("跨分钟后应结 1 个桶，实际 %d 个", len(ts.hist))
	}
	if b := ts.hist[0]; b.Down != 0 || b.Up != 0 {
		t.Fatalf("基线轮不该有流量，实际 down=%d up=%d", b.Down, b.Up)
	}

	// 下一分钟有真实增量
	ts.mu.Lock()
	ts.ingestLocked(replaceBytes(counterDumpA), now.Add(70*time.Second))
	ts.mu.Unlock()
	ts.FlushMinute(now.Add(125 * time.Second))
	if len(ts.hist) != 2 {
		t.Fatalf("应结出第 2 个桶，实际 %d 个", len(ts.hist))
	}
	p := ts.hist[1]
	if p.Down != 30000 || p.Up != 2000 {
		t.Fatalf("桶内流量算错：down=%d up=%d", p.Down, p.Up)
	}
	if p.N != 1 {
		t.Fatalf("该分钟只有 1 台设备活动，实际 %d", p.N)
	}
}

// History 只返回窗口内的点，并把未结算的当前分钟也算进去。
func TestHistoryWindow(t *testing.T) {
	ts := newHistStore(t)
	now := time.Now()
	ts.hist = []HistPoint{
		{T: now.Add(-3 * time.Hour).Unix(), Down: 999},
		{T: now.Add(-10 * time.Minute).Unix(), Down: 500, Up: 100, N: 2},
	}
	ts.histMin = now.Truncate(time.Minute).Unix()
	ts.histDown = 42
	ts.histUp = 8
	ts.histMAC = map[string]bool{"aa:bb:cc:dd:ee:ff": true}

	got := ts.History(60)
	pts, _ := got["points"].([]HistPoint)
	if len(pts) != 2 {
		t.Fatalf("60 分钟窗口应剩 2 个点（含当前分钟），实际 %d", len(pts))
	}
	if pts[len(pts)-1].Down != 42 {
		t.Fatalf("当前分钟没带上，最后一点 down=%d", pts[len(pts)-1].Down)
	}
	if got["down"].(int64) != 542 {
		t.Fatalf("窗口内下行合计算错：%v", got["down"])
	}
	if got["peak_down"].(int64) != 500 {
		t.Fatalf("峰值算错：%v", got["peak_down"])
	}
}

// 时长参数兜底：0 和负数按默认 180，超大按 1440。
func TestHistoryMinutesClamp(t *testing.T) {
	ts := newHistStore(t)
	if got := ts.History(0)["minutes"]; got != 180 {
		t.Fatalf("0 分钟应回落 180，实际 %v", got)
	}
	if got := ts.History(-5)["minutes"]; got != 180 {
		t.Fatalf("负数应回落 180，实际 %v", got)
	}
	if got := ts.History(99999)["minutes"]; got != 1440 {
		t.Fatalf("超上限应夹到 1440，实际 %v", got)
	}
}

// 跨零点把曲线清掉，否则昨天的峰会把今天压平。
func TestRollDateClearsHist(t *testing.T) {
	ts := newHistStore(t)
	ts.date = "2026-12-05"
	ts.hist = []HistPoint{{T: 1, Down: 100}}
	ts.mu.Lock()
	ts.rollDate(time.Date(2026, 12, 6, 0, 1, 0, 0, time.Local))
	ts.mu.Unlock()
	if len(ts.hist) != 0 {
		t.Fatalf("跨日应清空曲线，实际剩 %d 个", len(ts.hist))
	}
}

func replaceBytes(dump string) string {
	out := dump
	out = replaceOnce(out, "     100     1000", "     200     3000")
	out = replaceOnce(out, "     309    28714", "     400    58714")
	return out
}

func replaceOnce(s, old, new string) string {
	if i := indexOf(s, old); i >= 0 {
		return s[:i] + new + s[i+len(old):]
	}
	return s
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestPhoneHistSameMinuteOverwrite(t *testing.T) {
	dir := t.TempDir()
	h := NewPhoneHist(dir)
	base := time.Now().Truncate(time.Minute)
	h.Add(base.Add(5*time.Second), 80, 35.0, -95, false)
	h.Add(base.Add(25*time.Second), 79, 35.6, -97, true)
	data := h.History(10)
	pts, _ := data["points"].([]PhonePoint)
	if len(pts) != 1 {
		t.Fatalf("同一分钟应该只有一个点，实际 %d", len(pts))
	}
	if pts[0].Level != 79 || !pts[0].Charging || pts[0].N != 2 {
		t.Fatalf("后到的样本应覆盖前一个：%+v", pts[0])
	}
}

func TestPhoneHistWindow(t *testing.T) {
	dir := t.TempDir()
	h := NewPhoneHist(dir)
	now := time.Now()
	h.Add(now.Add(-90*time.Minute), 50, 30, -110, false)
	h.Add(now.Add(-10*time.Minute), 90, 40, -80, true)
	data := h.History(60)
	pts, _ := data["points"].([]PhonePoint)
	if len(pts) != 1 {
		t.Fatalf("60 分钟窗口应只含 1 个点，实际 %d", len(pts))
	}
	if pts[0].Level != 90 {
		t.Fatalf("窗口内应是新点，实际 %+v", pts[0])
	}
	if got := data["min_level"].(int); got != 90 {
		t.Fatalf("min_level 应为 90，实际 %d", got)
	}
}

func TestQuotaActionNormalize(t *testing.T) {
	cases := map[string]string{
		"":           "throttle",
		"limit":      "throttle",
		"BLOCK":      "block",
		"deny":       "block",
		"kick":       "kick",
		"disconnect": "kick",
	}
	for in, want := range cases {
		got, err := normalizeQuotaAction(in)
		if err != nil {
			t.Fatalf("%q 不该报错：%v", in, err)
		}
		if got != want {
			t.Fatalf("%q → %q，期望 %q", in, got, want)
		}
	}
	if _, err := normalizeQuotaAction("reboot"); err == nil {
		t.Fatal("未知动作应该报错")
	}
}

func TestBytesCNAndLeaseParse(t *testing.T) {
	if got := bytesCN(1536); got != "1.5 KB" {
		t.Fatalf("bytesCN(1536) = %q", got)
	}
	if got := bytesCN(3 << 30); got != "3.0 GB" {
		t.Fatalf("bytesCN(3GB) = %q", got)
	}
}
