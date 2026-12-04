package main

import (
	"encoding/json"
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

	// 超过 8 条要截断
	many := []NotifyChannel{}
	for i := 0; i < 12; i++ {
		many = append(many, NotifyChannel{Type: "webhook", URL: "http://x"})
	}
	if n := len(normalizeNotifyChannels(many)); n != 8 {
		t.Fatalf("通道上限应为 8，实际 %d", n)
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
		_ = json.NewDecoder(r.Body).Decode(&body)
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
		_ = json.NewDecoder(r.Body).Decode(&body)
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
