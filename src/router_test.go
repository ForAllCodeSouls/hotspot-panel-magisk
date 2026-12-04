package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 真机 iptables -w -L HSP_CNT -v -n -x 的输出片段（-x 才不会被缩写成 1234K）
const counterDump = `Chain HSP_CNT (1 references)
 pkts      bytes target     prot opt in     out     source               destination
   12     98765432 RETURN     all  --  wlan1  *       192.168.43.100       0.0.0.0/0   /* d:aa:bb:cc:dd:ee:03 */
    8     1234567 RETURN     all  --  *      wlan1   0.0.0.0/0            192.168.43.100      /* u:aa:bb:cc:dd:ee:03 */
    3       4200 RETURN     all  --  wlan1  *       192.168.43.101       0.0.0.0/0   /* d:aa:bb:cc:dd:ee:04 */
    1        900 RETURN     all  --  wlan1  *       192.168.43.102       0.0.0.0/0
`

func TestParseCounterDump(t *testing.T) {
	got := parseCounterDump(counterDump)
	if got["d:aa:bb:cc:dd:ee:03"] != 98765432 {
		t.Fatalf("下行字节没解析对：%v", got)
	}
	if got["u:aa:bb:cc:dd:ee:03"] != 1234567 {
		t.Fatalf("上行字节没解析对：%v", got)
	}
	if got["d:aa:bb:cc:dd:ee:04"] != 4200 {
		t.Fatalf("第二台设备没解析对：%v", got)
	}
	// 没有注释的行必须忽略（不能把空 key 写进账本）
	if len(got) != 3 {
		t.Fatalf("不该出现的条目被收进账本：%v", got)
	}
	// 空输入不能 panic
	if len(parseCounterDump("")) != 0 {
		t.Fatal("空输出应返回空表")
	}
}

func TestTrafficSignatureStable(t *testing.T) {
	a := []Client{{MAC: "aa:bb:cc:dd:ee:01", IP: "192.168.43.101"}, {MAC: "aa:bb:cc:dd:ee:02", IP: "192.168.43.102"}}
	b := []Client{{MAC: "aa:bb:cc:dd:ee:02", IP: "192.168.43.102"}, {MAC: "aa:bb:cc:dd:ee:01", IP: "192.168.43.101"}}
	if trafficSignature("wlan1", a) != trafficSignature("wlan1", b) {
		t.Fatal("顺序不同应当产生同一指纹，否则每轮都会重建 iptables")
	}
	if trafficSignature("wlan1", a) == trafficSignature("wlan0", a) {
		t.Fatal("换接口必须产生新指纹")
	}

	// 非法 / 未拿到 IP 的设备不参与计数规则，但也不能让指纹抖动
	c := append([]Client{}, a...)
	c = append(c, Client{MAC: "bad", IP: "1.2.3"})
	if trafficSignature("wlan1", c) != trafficSignature("wlan1", a) {
		t.Fatal("非法条目应当被忽略")
	}
}

func TestNormalizeACLMode(t *testing.T) {
	cases := map[string]string{
		"":      "off",
		"off":   "off",
		"BLACK": "black",
		"white": "white",
		"乱写":    "off",
	}
	for in, want := range cases {
		if got := normalizeACLMode(in); got != want {
			t.Fatalf("normalizeACLMode(%q)=%q，期望 %q", in, got, want)
		}
	}
}

func TestNormalizeForward(t *testing.T) {
	ok := ForwardRule{Proto: "tcp", Port: 8080, ToIP: "192.168.43.100", ToPort: 80, Note: "微博"}
	got, err := normalizeForward(ok)
	if err != nil {
		t.Fatalf("正常规则被拒：%v", err)
	}
	if got.Proto != "tcp" || got.ToPort != 80 {
		t.Fatalf("规则被改坏：%+v", got)
	}

	// 只写外网端口时，内网端口默认同端口
	got, err = normalizeForward(ForwardRule{Proto: "both", Port: 443, ToIP: "192.168.43.9"})
	if err != nil || got.ToPort != 443 {
		t.Fatalf("内网端口应默认同端口：%+v %v", got, err)
	}

	bad := []ForwardRule{
		{Proto: "sctp", Port: 80, ToIP: "192.168.43.1"},
		{Proto: "tcp", Port: 0, ToIP: "192.168.43.1"},
		{Proto: "tcp", Port: 70000, ToIP: "192.168.43.1"},
		{Proto: "tcp", Port: 80, ToIP: "1.2.3"},
		{Proto: "tcp", Port: 80, ToIP: "192.168.43.1", ToPort: -1},
		{Proto: "tcp", Port: 80, ToIP: "367.1.1.1"},
	}
	for _, r := range bad {
		if _, err := normalizeForward(r); err == nil {
			t.Fatalf("非法规则被放过：%+v", r)
		}
	}

	// 备注超长要截断，不能把网关命令撑爆
	got, _ = normalizeForward(ForwardRule{Proto: "tcp", Port: 80, ToIP: "10.0.0.2", Note: strings.Repeat("备", 40)})
	if len([]rune(got.Note)) > 24 {
		t.Fatalf("备注没截断：%d 字", len([]rune(got.Note)))
	}
}

func TestTrafficStoreRollDate(t *testing.T) {
	dir := t.TempDir()
	st := NewTrafficStore(dir)
	if st == nil {
		t.Fatal("store 没建起来")
	}
	it := st.item("aa:bb:cc:dd:ee:01")
	it.UpToday, it.DownToday, it.UpTotal, it.DownTotal = 5, 7, 100, 700
	st.date = "2026-01-01"

	st.rollDate(time.Date(2026, 5, 2, 0, 1, 0, 0, time.Local))
	if it.UpToday != 0 || it.DownToday != 0 {
		t.Fatalf("跨日今日账没清零：%+v", it)
	}
	if it.UpTotal != 100 || it.DownTotal != 700 {
		t.Fatalf("跨日不能动累计账：%+v", it)
	}
	if st.date != "2026-05-02" {
		t.Fatalf("日期没更新：%s", st.date)
	}
}

func TestTrafficStoreAttachSnapshot(t *testing.T) {
	st := NewTrafficStore(t.TempDir())
	a := st.item("aa:bb:cc:dd:ee:01")
	a.UpToday, a.DownToday, a.UpTotal, a.DownTotal = 1<<20, 5<<20, 10<<20, 50<<20
	b := st.item("aa:bb:cc:dd:ee:02")
	b.DownToday = 1 << 20

	clients := []Client{
		{MAC: "aa:bb:cc:dd:ee:01", IP: "192.168.43.101"},
		{MAC: "aa:bb:cc:dd:ee:02", IP: "192.168.43.102"},
	}
	st.Attach(clients)
	if clients[0].TodayDown != 5<<20 || clients[0].TodayUp != 1<<20 {
		t.Fatalf("Attach 没把今日用量塞进去：%+v", clients[0])
	}

	snap := st.Snapshot(map[string]string{"aa:bb:cc:dd:ee:01": "MacBook"})
	items, _ := snap["items"].([]TrafficItem)
	if len(items) != 2 {
		t.Fatalf("快照条目数不对：%d", len(items))
	}
	if items[0].Name != "MacBook" {
		t.Fatalf("快照没按用量倒序或没带上名称：%v", items[0])
	}

	// 清单台不能连累别人
	st.Reset("aa:bb:cc:dd:ee:01")
	if st.item("aa:bb:cc:dd:ee:01").DownTotal != 0 {
		t.Fatal("清账没清掉")
	}
	if st.item("aa:bb:cc:dd:ee:02").DownToday != 1<<20 {
		t.Fatal("清单台把别的设备也清了")
	}
}

func TestEventLogObserve(t *testing.T) {
	e := NewEventLog(t.TempDir())

	online := []Client{
		{MAC: "aa:bb:cc:dd:ee:01", IP: "192.168.43.101", State: "online"},
		{MAC: "aa:bb:cc:dd:ee:02", IP: "192.168.43.102", State: "online"},
	}
	// 首轮：已经在线的设备不该刷 join
	if joins := e.Observe(online, nil); len(joins) != 0 {
		t.Fatalf("首轮不该产生 join：%v", joins)
	}
	if len(e.Snapshot(10)) != 0 {
		t.Fatal("首轮不该写记录")
	}

	// 新设备接入
	online = append(online, Client{MAC: "aa:bb:cc:dd:ee:03", IP: "192.168.43.103", State: "online"})
	joins := e.Observe(online, map[string]string{"aa:bb:cc:dd:ee:03": "iPad"})
	if len(joins) != 1 || joins[0].Name != "iPad" {
		t.Fatalf("新设备没记 join：%v", joins)
	}

	// 抖动期（< leaveGrace）内消失不记 leave
	short := []Client{online[0], online[1]}
	e.presence["aa:bb:cc:dd:ee:03"].LastSeen = time.Now().Add(-10 * time.Second)
	e.Observe(short, nil)
	if len(e.Snapshot(10)) != 1 {
		t.Fatal("抖动期内不该记 leave")
	}

	// 超过 leaveGrace 才记 leave，并清掉在线表
	e.presence["aa:bb:cc:dd:ee:03"].LastSeen = time.Now().Add(-2 * time.Minute)
	e.Observe(short, nil)
	evs := e.Snapshot(10)
	if len(evs) != 2 || evs[0].Kind != "leave" {
		t.Fatalf("超时没记 leave：%v", evs)
	}
	if _, ok := e.presence["aa:bb:cc:dd:ee:03"]; ok {
		t.Fatal("leave 后应从在线表移除")
	}

	// 记录条数要有上限，不能把 events.json 写爆
	for i := 0; i < maxEvents+20; i++ {
		e.appendLocked(Event{At: int64(i), MAC: "aa:bb:cc:dd:ee:ff", Kind: "join"})
	}
	if len(e.Snapshot(maxEvents+50)) > maxEvents {
		t.Fatal("记录没有上限")
	}
}

func TestEventLogPresence(t *testing.T) {
	e := NewEventLog(t.TempDir())
	e.Observe([]Client{{MAC: "aa:bb:cc:dd:ee:01", IP: "192.168.43.101", State: "online"}}, nil)
	p := e.Presence()
	if _, ok := p["aa:bb:cc:dd:ee:01"]; !ok {
		t.Fatal("在线设备应出现在在线表")
	}
	if p["aa:bb:cc:dd:ee:01"] < 0 {
		t.Fatal("连接时长不能是负数")
	}
}

func TestParseHM(t *testing.T) {
	cases := map[string]int{"22:00": 1320, "7:5": 425, "0:00": 0, "23:59": 1439}
	for in, want := range cases {
		got, err := parseHM(in)
		if err != nil || got != want {
			t.Fatalf("parseHM(%q)=%d,%v，期望 %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "24:00", "12:60", "1200", "aa:bb"} {
		if _, err := parseHM(in); err == nil {
			t.Fatalf("非法时间被放过：%q", in)
		}
	}
}

func TestNormalizeSchedule(t *testing.T) {
	sc, err := normalizeSchedule(Schedule{MAC: "AA:BB:CC:DD:EE:01", From: "7:5", To: "22:30", Enabled: true})
	if err != nil {
		t.Fatalf("合法规则被拒：%v", err)
	}
	if sc.MAC != "aa:bb:cc:dd:ee:01" || sc.From != "07:05" || sc.To != "22:30" {
		t.Fatalf("规则没规范化：%+v", sc)
	}
	if len(sc.Days) != 7 {
		t.Fatalf("未指定星期应当视为每天：%v", sc.Days)
	}

	// 星期去重 + 排序
	sc, _ = normalizeSchedule(Schedule{MAC: "aa:bb:cc:dd:ee:01", From: "12:00", To: "13:00", Days: []int{3, 1, 3, 9}})
	if len(sc.Days) != 2 || sc.Days[0] != 1 || sc.Days[1] != 3 {
		t.Fatalf("星期没去重排序：%v", sc.Days)
	}

	bad := []Schedule{
		{MAC: "zz", From: "08:00", To: "09:00"},
		{MAC: "aa:bb:cc:dd:ee:01", From: "08:00", To: "08:00"},
		{MAC: "aa:bb:cc:dd:ee:01", From: "08:00", To: "09:00", Days: []int{8, 9}},
	}
	for _, b := range bad {
		if _, err := normalizeSchedule(b); err == nil {
			t.Fatalf("非法规则被放过：%+v", b)
		}
	}
}

func TestScheduleActive(t *testing.T) {
	all := []int{0, 1, 2, 3, 4, 5, 6}
	night := Schedule{MAC: "aa:bb:cc:dd:ee:01", From: "22:00", To: "07:00", Days: all, Enabled: true}

	cases := []struct {
		at   time.Time
		want bool
		desc string
	}{
		{time.Date(2026, 12, 4, 23, 30, 0, 0, time.Local), true, "跨零点窗口内（晚上）"},
		{time.Date(2026, 12, 5, 6, 0, 0, 0, time.Local), true, "跨零点窗口内（早上）"},
		{time.Date(2026, 12, 5, 7, 0, 0, 0, time.Local), false, "刚好到结束点应解除"},
		{time.Date(2026, 12, 4, 21, 59, 0, 0, time.Local), false, "还没开始"},
		{time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local), false, "中午"},
	}
	for _, c := range cases {
		if got := scheduleActive(night, c.at); got != c.want {
			t.Fatalf("%s：得到 %v", c.desc, got)
		}
	}

	// 只在周五晚上断：周六凌晨算「周五开的窗」，周六晚上不算
	fri := Schedule{MAC: "aa:bb:cc:dd:ee:01", From: "22:00", To: "07:00", Days: []int{5}, Enabled: true}
	if !scheduleActive(fri, time.Date(2026, 12, 5, 3, 0, 0, 0, time.Local)) {
		t.Fatal("周五的窗跨到周六凌晨应当仍然生效")
	}
	if scheduleActive(fri, time.Date(2026, 12, 5, 23, 0, 0, 0, time.Local)) {
		t.Fatal("周六晚上不该断（只配了周五）")
	}
	if !scheduleActive(fri, time.Date(2026, 12, 4, 23, 0, 0, 0, time.Local)) {
		t.Fatal("周五晚上应当生效")
	}

	// 白天窗口（不跨零点）
	noon := Schedule{MAC: "aa:bb:cc:dd:ee:01", From: "12:00", To: "14:00", Days: all, Enabled: true}
	if !scheduleActive(noon, time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)) {
		t.Fatal("白天窗口起点应生效")
	}
	if scheduleActive(noon, time.Date(2026, 12, 4, 14, 0, 0, 0, time.Local)) {
		t.Fatal("白天窗口终点应解除")
	}
	if scheduleActive(noon, time.Date(2026, 12, 4, 2, 0, 0, 0, time.Local)) {
		t.Fatal("白天窗口不该在凌晨生效")
	}

	// 关掉的不生效
	off := noon
	off.Enabled = false
	if scheduleActive(off, time.Date(2026, 12, 4, 13, 0, 0, 0, time.Local)) {
		t.Fatal("关掉的规则不该生效")
	}
}

func TestActiveScheduleMACs(t *testing.T) {
	all := []int{0, 1, 2, 3, 4, 5, 6}
	now := time.Date(2026, 12, 4, 23, 0, 0, 0, time.Local)
	list := []Schedule{
		{MAC: "aa:bb:cc:dd:ee:02", From: "22:00", To: "07:00", Days: all, Enabled: true},
		{MAC: "aa:bb:cc:dd:ee:01", From: "22:00", To: "07:00", Days: all, Enabled: true},
		{MAC: "aa:bb:cc:dd:ee:03", From: "12:00", To: "13:00", Days: all, Enabled: true},
	}
	got := activeScheduleMACs(list, now)
	if len(got) != 2 || got[0] != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("活跃集合不对：%v", got)
	}
}

// ---------------- 流量账：真机那次"永远是 0"的回归测试 ----------------

// 一次真机 iptables -L HSP_CNT -v -n -x 的原始输出（对齐空格、注释在行尾）。
const counterDumpA = `Chain HSP_CNT (2 references)
    pkts      bytes target     prot opt in     out     source               destination
       0        0 RETURN     all  --  wlan1  *       192.168.43.82        0.0.0.0/0            /* u:ca:e2:18:a1:5b:92 */
       0        0 RETURN     all  --  *      wlan1   0.0.0.0/0            192.168.43.82        /* d:ca:e2:18:a1:5b:92 */
     100     1000 RETURN     all  --  wlan1  *       192.168.43.110       0.0.0.0/0            /* u:36:e5:c5:59:b6:7f */
     309    28714 RETURN     all  --  *      wlan1   0.0.0.0/0            192.168.43.110       /* d:36:e5:c5:59:b6:7f */
`

func newTestTraffic(t *testing.T) *TrafficStore {
	t.Helper()
	return &TrafficStore{
		path:     filepath.Join(t.TempDir(), "traffic.json"),
		date:     "2026-12-05",
		items:    map[string]*TrafficItem{},
		last:     map[string]int64{},
		baseline: true,
	}
}

// 首轮采样即使算不出增量，也必须把设备条目建出来：
// 否则面板上"设备接了但流量栏是空的"，看起来像功能没生效。
func TestIngestCreatesItemOnFirstSight(t *testing.T) {
	ts := newTestTraffic(t)
	ts.mu.Lock()
	ts.ingestLocked(counterDumpA, time.Unix(100, 0))
	ts.mu.Unlock()

	if len(ts.items) != 2 {
		t.Fatalf("应建出 2 台设备的条目，实际 %d", len(ts.items))
	}
	if _, ok := ts.items["36:e5:c5:59:b6:7f"]; !ok {
		t.Fatal("在线设备条目缺失")
	}
	if ts.items["36:e5:c5:59:b6:7f"].DownToday != 0 {
		t.Fatal("基线轮不应累计历史值")
	}
	if !ts.installed {
		t.Fatal("解析出规则后 installed 应为 true")
	}
}

// 第二轮按差值累加，方向要分对。
func TestIngestAccumulatesDelta(t *testing.T) {
	ts := newTestTraffic(t)
	ts.mu.Lock()
	ts.ingestLocked(counterDumpA, time.Unix(100, 0))
	ts.mu.Unlock()

	next := strings.Replace(counterDumpA, "     100     1000", "     200     3000", 1)
	next = strings.Replace(next, "     309    28714", "     400    58714", 1)

	ts.mu.Lock()
	ts.ingestLocked(next, time.Unix(110, 0))
	ts.mu.Unlock()

	it := ts.items["36:e5:c5:59:b6:7f"]
	if it.UpToday != 2000 {
		t.Fatalf("上行增量应为 2000，实际 %d", it.UpToday)
	}
	if it.DownToday != 30000 {
		t.Fatalf("下行增量应为 30000，实际 %d", it.DownToday)
	}
	if it.UpBps != 200 {
		t.Fatalf("上行速率应为 200 B/s，实际 %d", it.UpBps)
	}
}

// 计数被清零（链重建过）时不能把负增量记成天文数字。
func TestIngestIgnoresCounterReset(t *testing.T) {
	ts := newTestTraffic(t)
	ts.mu.Lock()
	ts.ingestLocked(counterDumpA, time.Unix(100, 0))
	ts.mu.Unlock()

	ts.mu.Lock()
	ts.ingestLocked(strings.Replace(counterDumpA, "     309    28714", "      10      900", 1), time.Unix(110, 0))
	ts.mu.Unlock()

	if got := ts.items["36:e5:c5:59:b6:7f"].DownToday; got != 0 {
		t.Fatalf("计数回绕不应累加，实际 %d", got)
	}
}

// 空快照要给出可读原因，而不是让面板静默显示 0。
func TestIngestEmptyDumpSetsReason(t *testing.T) {
	ts := newTestTraffic(t)
	ts.mu.Lock()
	ts.ingestLocked("Chain HSP_CNT (1 references)\n", time.Unix(100, 0))
	ts.mu.Unlock()
	if ts.readErr == "" {
		t.Fatal("空计数链应给出原因")
	}
	if ts.installed {
		t.Fatal("空计数链不应标记 installed")
	}
}

// 失败描述不能是"无输出"这种废话：退出码必须带出来。
func TestCmdResultFailText(t *testing.T) {
	if got := (cmdResult{Code: 2}).Fail(); got != "命令执行失败（退出码 2）" {
		t.Fatalf("空输出的失败描述不对：%q", got)
	}
	if got := (cmdResult{TimedOut: true, Code: 124}).Fail(); got != "命令超时" {
		t.Fatalf("超时描述不对：%q", got)
	}
	if got := (cmdResult{Out: "iptables: Chain already exists.", Code: 1}).Fail(); !strings.Contains(got, "already exists") {
		t.Fatalf("有输出时应保留原文：%q", got)
	}
}
