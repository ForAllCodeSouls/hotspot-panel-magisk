package main

import (
	"strings"
	"testing"
)

// SelfTest 必须只读、可重复、条目齐全。
// 这里用临时目录起一个 mock 服务，只校验结构与覆盖度，
// 真机结论由 e2e 与手工自检负责。
func TestSelfTestMock(t *testing.T) {
	dir := t.TempDir()
	old := DataDir
	DataDir = dir
	defer func() { DataDir = old }()
	cfg := LoadConfig(dir + "/config.json")
	_ = cfg.Save()
	svc := NewService(cfg, true)

	rep := svc.SelfTest()

	items, ok := rep["items"].([]SelfTestItem)
	if !ok {
		t.Fatalf("items 类型不对：%T", rep["items"])
	}
	if len(items) < 40 {
		t.Fatalf("自检项太少：%d 条，功能面覆盖不够", len(items))
	}

	// 每个功能组都要有
	groups := map[string]int{}
	for _, it := range items {
		groups[it.Group]++
		if it.Status != stOK && it.Status != stWarn && it.Status != stFail && it.Status != stSkip {
			t.Fatalf("非法状态 %q（%s）", it.Status, it.Name)
		}
		if strings.TrimSpace(it.Name) == "" {
			t.Fatal("有空名字的检查项")
		}
		if strings.TrimSpace(it.Detail) == "" {
			t.Fatalf("检查项 %q 没有详情，出问题没法排查", it.Name)
		}
	}
	for _, g := range []string{"运行环境", "热点", "网络策略", "手机", "场景", "屏幕", "推送", "电源", "开发者调试", "服务与数据"} {
		if groups[g] == 0 {
			t.Fatalf("功能组 %q 没有任何检查项", g)
		}
	}

	// mock 模式下不该因为拿不到真机节点就报 FAIL——那是环境问题，不是功能坏了
	summary := rep["summary"].(map[string]any)
	if n, _ := summary["fail"].(int); n > 0 {
		var bad []string
		for _, it := range items {
			if it.Status == stFail {
				bad = append(bad, it.Name+"："+it.Detail)
			}
		}
		t.Fatalf("mock 模式下不该有失败项：%v", bad)
	}

	text, _ := rep["text"].(string)
	if !strings.Contains(text, "v"+Version) {
		t.Fatal("文本日志里没有版本号，贴出去不知道是哪版")
	}
	if !strings.Contains(text, "合计") {
		t.Fatal("文本日志没有汇总行")
	}
	if strings.Count(text, "\n") < len(items) {
		t.Fatal("文本日志行数少于检查项数")
	}
	for _, want := range []string{"[热点]", "[网络策略]", "[屏幕]", "[推送]"} {
		if !strings.Contains(text, want) {
			t.Fatalf("文本日志缺少分组 %s", want)
		}
	}
}

// 自检不能有副作用：跑两遍结论项数一致，且热点状态不变。
func TestSelfTestRepeatable(t *testing.T) {
	dir := t.TempDir()
	old := DataDir
	DataDir = dir
	defer func() { DataDir = old }()
	cfg := LoadConfig(dir + "/config.json")
	_ = cfg.Save()
	svc := NewService(cfg, true)

	before := svc.HotspotActive()
	a := svc.SelfTest()
	b := svc.SelfTest()
	if svc.HotspotActive() != before {
		t.Fatal("自检改了热点状态，这绝对不允许")
	}
	ai := a["items"].([]SelfTestItem)
	bi := b["items"].([]SelfTestItem)
	if len(ai) != len(bi) {
		t.Fatalf("两次自检项数不一致：%d vs %d", len(ai), len(bi))
	}
	for i := range ai {
		if ai[i].Name != bi[i].Name {
			t.Fatalf("第 %d 项不一致：%s vs %s", i, ai[i].Name, bi[i].Name)
		}
	}
}

// 推送通道缺参数要能指出来（这是自检最容易救人的一项）。
func TestNotifyConfigProblem(t *testing.T) {
	cases := []struct {
		ch   NotifyChannel
		want string
	}{
		{NotifyChannel{Type: "system"}, ""},
		{NotifyChannel{Type: "gotify", URL: "http://1.2.3.4", Token: "t"}, ""},
		{NotifyChannel{Type: "gotify", URL: "http://1.2.3.4"}, "缺应用 token"},
		{NotifyChannel{Type: "dingtalk", URL: "https://x/y"}, ""},
		{NotifyChannel{Type: "dingtalk"}, "缺webhook"},
		{NotifyChannel{Type: "wxpusher", Token: "t", ChatID: "1,2"}, ""},
		{NotifyChannel{Type: "wxpusher", Token: "t"}, "缺uid"},
		{NotifyChannel{Type: "pushover", Token: "t", ChatID: "u"}, ""},
		{NotifyChannel{Type: "nothing"}, ""}, // 未知类型由调用方先过滤
	}
	for _, c := range cases {
		if got := notifyConfigProblem(c.ch); got != c.want {
			t.Fatalf("%s 期望 %q，实际 %q", c.ch.Type, c.want, got)
		}
	}
}
