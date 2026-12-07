package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeNotifyChannels(t *testing.T) {
	// 全是垃圾时必须有兜底通道，否则通知链路会静默断掉
	got := normalizeNotifyChannels([]NotifyChannel{{Type: "sms"}, {Type: ""}})
	if len(got) != 1 || got[0].Type != "system" || !got[0].Enabled {
		t.Fatalf("空列表应回退到一条 system 通道，实际 %+v", got)
	}

	// system 只能有一条，重复的丢掉
	got = normalizeNotifyChannels([]NotifyChannel{
		{Type: "system", Enabled: true},
		{Type: "SYSTEM", Enabled: true},
		{Type: "ntfy", Enabled: true, Topic: " hp "},
	})
	if len(got) != 2 {
		t.Fatalf("期望 2 条（system + ntfy），实际 %d 条 %+v", len(got), got)
	}
	if got[1].Type != "ntfy" || got[1].Topic != "hp" {
		t.Fatalf("ntfy 应被规整成小写并把主题去空格，实际 %+v", got[1])
	}

	// 超过 12 条要截断
	many := []NotifyChannel{}
	for i := 0; i < 20; i++ {
		many = append(many, NotifyChannel{Type: "webhook", URL: "http://x"})
	}
	if n := len(normalizeNotifyChannels(many)); n != 12 {
		t.Fatalf("通道上限应为 12，实际 %d", n)
	}
}

func TestNotifySummary(t *testing.T) {
	if s := notifySummary(nil); s != "没有启用的通道" {
		t.Fatalf("空结果文案不对：%s", s)
	}
	ok := notifySummary([]NotifyResult{{Label: "手机通知栏", OK: true}, {Label: "ntfy · hp", OK: true}})
	if !strings.Contains(ok, "全部送出") {
		t.Fatalf("全成功文案不对：%s", ok)
	}
	bad := notifySummary([]NotifyResult{
		{Label: "手机通知栏", OK: false, Error: "cmd notification 不可用"},
		{Label: "ntfy · hp", OK: true},
	})
	if !strings.Contains(bad, "1 条失败") || !strings.Contains(bad, "cmd notification 不可用") {
		t.Fatalf("失败文案不对：%s", bad)
	}
}

func TestWebhookChannelSend(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = decodeBody(r, &body)
	}))
	defer srv.Close()

	c := NotifyChannel{Type: "webhook", Enabled: true, URL: srv.URL, Token: "tok123"}
	if err := c.Send("开始充电", "当前电量 62%"); err != nil {
		t.Fatalf("webhook 应发送成功：%v", err)
	}
	if body["title"] != "开始充电" || body["body"] != "当前电量 62%" {
		t.Fatalf("载荷不对：%+v", body)
	}

	// 令牌错了要能拿到 401，并且错误里带上状态码
	wrong := NotifyChannel{Type: "webhook", Enabled: true, URL: srv.URL, Token: "bad"}
	err := wrong.Send("x", "y")
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("错误的令牌应报 401，实际 %v", err)
	}
}

func TestWecomChannelSend(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = decodeBody(r, &body)
	}))
	defer srv.Close()

	c := NotifyChannel{Type: "wecom", Enabled: true, URL: srv.URL}
	if err := c.Send("停止充电", "当前电量 80%"); err != nil {
		t.Fatalf("企业微信应发送成功：%v", err)
	}
	if body["msgtype"] != "text" {
		t.Fatalf("企业微信载荷应是 text 类型：%+v", body)
	}
	text, _ := body["text"].(map[string]any)
	if !strings.Contains(strings.Join([]string{text["content"].(string)}, ""), "停止充电") {
		t.Fatalf("企业微信正文没带上标题：%+v", text)
	}
}

func TestSendNotificationsSkipsDisabled(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
	}))
	defer srv.Close()

	res := sendNotifications([]NotifyChannel{
		{Type: "webhook", Enabled: false, URL: srv.URL},
		{Type: "webhook", Enabled: true, URL: srv.URL},
	}, "t", "b")
	if len(res) != 1 || !res[0].OK {
		t.Fatalf("只应投递启用的那条，实际 %+v", res)
	}
	if hits != 1 {
		t.Fatalf("停用的通道不该被请求，实际请求 %d 次", hits)
	}
}

// 每种新通道都要能真的组出请求：地址、方法、关键字段缺一不可。
func TestNewChannelSenders(t *testing.T) {
	type probe struct {
		path   string
		method string
		body   string
		query  string
	}
	got := make(chan probe, 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		got <- probe{path: r.URL.Path, method: r.Method, body: string(buf[:n]), query: r.URL.RawQuery}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer srv.Close()

	cases := []struct {
		name string
		ch   NotifyChannel
		want string // body 里必须出现的片段
	}{
		{"gotify", NotifyChannel{Type: "gotify", URL: srv.URL, Token: "apptok"}, `"message"`},
		{"dingtalk", NotifyChannel{Type: "dingtalk", URL: srv.URL}, `"msgtype":"text"`},
		{"dingtalk-sign", NotifyChannel{Type: "dingtalk", URL: srv.URL, Token: "sec"}, `"msgtype":"text"`},
		{"feishu", NotifyChannel{Type: "feishu", URL: srv.URL, Token: "sec"}, `"msg_type":"text"`},
		{"pushplus", NotifyChannel{Type: "pushplus", URL: srv.URL, Token: "tok"}, `"template":"txt"`},
		{"wxpusher", NotifyChannel{Type: "wxpusher", URL: srv.URL, Token: "app", ChatID: "u1, u2"}, `"uids":["u1","u2"]`},
		{"pushdeer", NotifyChannel{Type: "pushdeer", URL: srv.URL, Token: "pk"}, `pushkey=pk`},
		{"discord", NotifyChannel{Type: "discord", URL: srv.URL}, `"content"`},
		{"slack", NotifyChannel{Type: "slack", URL: srv.URL}, `"text"`},
		{"pushover", NotifyChannel{Type: "pushover", URL: srv.URL, Token: "t", ChatID: "u"}, `user=u`},
	}
	for _, c := range cases {
		if err := c.ch.Send("标题", "正文"); err != nil {
			t.Fatalf("%s 发送失败: %v", c.name, err)
		}
		p := <-got

		if p.method != http.MethodPost {
			t.Fatalf("%s 应该用 POST，实际 %s", c.name, p.method)
		}
		if !strings.Contains(p.body, c.want) && !strings.Contains(p.query, c.want) {
			t.Fatalf("%s 请求里缺少 %q，body=%s query=%s", c.name, c.want, p.body, p.query)
		}
		if c.name == "gotify" && !strings.Contains(p.query, "token=apptok") {
			t.Fatalf("gotify 的 token 应该在 query 里，实际 %s", p.query)
		}
		if c.name == "dingtalk-sign" && (!strings.Contains(p.query, "sign=") || !strings.Contains(p.query, "timestamp=")) {
			t.Fatalf("钉钉加签应带上 sign 与 timestamp，实际 %s", p.query)
		}
	}

	// 缺参数时要给出人话，而不是空指针或 500
	if err := (NotifyChannel{Type: "gotify", URL: srv.URL}).Send("t", "b"); err == nil {
		t.Fatal("gotify 缺 token 应该报错")
	}
	if err := (NotifyChannel{Type: "pushover", Token: "t"}).Send("t", "b"); err == nil {
		t.Fatal("pushover 缺 user 应该报错")
	}
}

// wxpusher 用官方域名，不该真的发出去：只验证参数缺失时报错。
func TestWxPusherNeedsToken(t *testing.T) {
	if err := (NotifyChannel{Type: "wxpusher"}).Send("t", "b"); err == nil {
		t.Fatal("wxpusher 缺 appToken 应该报错")
	}
}
