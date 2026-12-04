package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// NotifyChannel 是一条推送通道。同一个事件可以同时投到多条通道，
// 只要有一两条通道可用，通知就不会丢。
//
// 各通道要填不同的字段，统一成 URL/Token/Topic/ChatID 四个槽：
//
//	system    手机通知栏（cmd notification），不需要任何参数
//	ntfy      URL=服务器（默认 https://ntfy.sh） Topic=主题 Token=可选访问令牌
//	bark      URL=服务器（默认 https://api.day.app） Token=设备 key
//	serverchan Token=SendKey（SCT 开头那串）
//	telegram  Token=bot token  ChatID=会话 id
//	wecom     URL=群机器人 webhook 完整地址
//	webhook   URL=任意接收端，Token 会作为 Bearer 放进 Authorization
type NotifyChannel struct {
	Type    string `json:"type"`
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
	Token   string `json:"token"`
	Topic   string `json:"topic"`
	ChatID  string `json:"chat_id"`
}

var notifyTypes = map[string]string{
	"system":     "手机通知栏",
	"ntfy":       "ntfy",
	"bark":       "Bark",
	"serverchan": "Server酱",
	"telegram":   "Telegram",
	"wecom":      "企业微信机器人",
	"webhook":    "自定义 Webhook",
}

// Label 返回给人看的通道名，带一点参数尾巴方便在一串结果里认出来。
func (c NotifyChannel) Label() string {
	name, ok := notifyTypes[strings.ToLower(strings.TrimSpace(c.Type))]
	if !ok {
		name = c.Type
	}
	switch strings.ToLower(strings.TrimSpace(c.Type)) {
	case "ntfy":
		if t := strings.TrimSpace(c.Topic); t != "" {
			return name + " · " + t
		}
	case "telegram":
		if id := strings.TrimSpace(c.ChatID); id != "" {
			return name + " · " + id
		}
	case "serverchan", "bark":
		if k := strings.TrimSpace(c.Token); len(k) > 6 {
			return name + " · …" + k[len(k)-4:]
		}
	}
	return name
}

var notifyClient = &http.Client{Timeout: 10 * time.Second}

// Send 把一条通知发到这条通道。返回的 error 会原样显示在面板上，
// 所以尽量带上对方返回的片段，别只说"失败了"。
func (c NotifyChannel) Send(title, body string) error {
	switch strings.ToLower(strings.TrimSpace(c.Type)) {
	case "system":
		return notifyAndroid(title, body)

	case "ntfy":
		base := strings.TrimRight(strings.TrimSpace(c.URL), "/")
		if base == "" {
			base = "https://ntfy.sh"
		}
		topic := strings.TrimSpace(c.Topic)
		if topic == "" {
			return fmt.Errorf("ntfy 没填主题")
		}
		// 走 JSON publish：中文标题放 header 会乱码，JSON 里是 UTF-8，稳。
		payload := map[string]any{
			"topic":   topic,
			"title":   title,
			"message": body,
			"tags":    []string{"zap"},
		}
		return postJSON(base, payload, c.Token)

	case "bark":
		base := strings.TrimRight(strings.TrimSpace(c.URL), "/")
		if base == "" {
			base = "https://api.day.app"
		}
		key := strings.TrimSpace(c.Token)
		if key == "" {
			return fmt.Errorf("Bark 没填设备 key")
		}
		u := base + "/" + url.PathEscape(key) + "/" +
			url.PathEscape(title) + "/" + url.PathEscape(body)
		return httpDo(http.MethodGet, u, "", nil, nil)

	case "serverchan":
		key := strings.TrimSpace(c.Token)
		if key == "" {
			return fmt.Errorf("Server酱 没填 SendKey")
		}
		form := url.Values{"title": {title}, "desp": {body}}
		return postForm("https://sctapi.ftqq.com/"+url.PathEscape(key)+".send", form, "")

	case "telegram":
		key := strings.TrimSpace(c.Token)
		chat := strings.TrimSpace(c.ChatID)
		if key == "" || chat == "" {
			return fmt.Errorf("Telegram 需要 bot token 和 chat_id")
		}
		form := url.Values{"chat_id": {chat}, "text": {title + "\n" + body}}
		return postForm("https://api.telegram.org/bot"+url.PathEscape(key)+"/sendMessage", form, "")

	case "wecom":
		hook := strings.TrimSpace(c.URL)
		if hook == "" {
			return fmt.Errorf("企业微信没填 webhook 地址")
		}
		payload := map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": title + "\n" + body},
		}
		return postJSON(hook, payload, "")

	case "webhook":
		hook := strings.TrimSpace(c.URL)
		if hook == "" {
			return fmt.Errorf("Webhook 没填地址")
		}
		payload := map[string]any{
			"title": title,
			"body":  body,
			"ts":    time.Now().Unix(),
			"from":  "hotspotd",
		}
		return postJSON(hook, payload, strings.TrimSpace(c.Token))
	}
	return fmt.Errorf("不认识的通道类型 %q", c.Type)
}

func postJSON(u string, payload any, bearer string) error {
	buf, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("组装请求体失败: %v", err)
	}
	h := map[string]string{"Content-Type": "application/json"}
	if bearer != "" {
		h["Authorization"] = "Bearer " + bearer
	}
	return httpDo(http.MethodPost, u, "", bytes.NewReader(buf), h)
}

func postForm(u string, form url.Values, bearer string) error {
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	if bearer != "" {
		h["Authorization"] = "Bearer " + bearer
	}
	return httpDo(http.MethodPost, u, "", strings.NewReader(form.Encode()), h)
}

// httpDo 统一发请求，并把对方返回的前 160 字节带进错误里——
// 推送服务（尤其企业微信、Server酱）失败时原因都在 body 里。
func httpDo(method, u, contentType string, body io.Reader, headers map[string]string) error {
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return fmt.Errorf("地址不合法: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := notifyClient.Do(req)
	if err != nil {
		return fmt.Errorf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 160))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d：%s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// NotifyResult 是一次投递的逐通道结果。
type NotifyResult struct {
	Label string `json:"label"`
	Type  string `json:"type"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// sendNotifications 并发投递到所有启用的通道。
// 串行发不行：每条最长 10 秒超时，五条就是 50 秒，会把轮询线程堵死。
func sendNotifications(channels []NotifyChannel, title, body string) []NotifyResult {
	active := make([]NotifyChannel, 0, len(channels))
	for _, c := range channels {
		if c.Enabled {
			active = append(active, c)
		}
	}
	if len(active) == 0 {
		return nil
	}

	out := make([]NotifyResult, len(active))
	var wg sync.WaitGroup
	for i, c := range active {
		wg.Add(1)
		go func(i int, c NotifyChannel) {
			defer wg.Done()
			lbl := c.Label()
			if err := c.Send(title, body); err != nil {
				out[i] = NotifyResult{Label: lbl, Type: c.Type, OK: false, Error: firstLine(err.Error())}
				return
			}
			out[i] = NotifyResult{Label: lbl, Type: c.Type, OK: true}
		}(i, c)
	}
	wg.Wait()
	return out
}

// notifySummary 把逐通道结果压成一行，失败的要显眼。
func notifySummary(res []NotifyResult) string {
	if len(res) == 0 {
		return "没有启用的通道"
	}
	fail := 0
	for _, r := range res {
		if !r.OK {
			fail++
		}
	}
	if fail == 0 {
		return fmt.Sprintf("%d 条通道全部送出", len(res))
	}
	parts := []string{}
	for _, r := range res {
		if !r.OK {
			parts = append(parts, r.Label+"："+r.Error)
		}
	}
	return fmt.Sprintf("%d 条通道，%d 条失败（%s）", len(res), fail, strings.Join(parts, "；"))
}

// normalizeNotifyChannels 清洗用户提交的通道列表。
// 规则：类型不在白名单就丢；system 最多一条；总量封顶 8 条；
// 全被丢光时退回一条 system，保证通知链路永远有出口。
func normalizeNotifyChannels(in []NotifyChannel) []NotifyChannel {
	out := make([]NotifyChannel, 0, len(in))
	sysSeen := false
	for _, c := range in {
		t := strings.ToLower(strings.TrimSpace(c.Type))
		if _, ok := notifyTypes[t]; !ok {
			continue
		}
		if t == "system" {
			if sysSeen {
				continue
			}
			sysSeen = true
		}
		c.Type = t
		c.URL = strings.TrimSpace(c.URL)
		c.Token = strings.TrimSpace(c.Token)
		c.Topic = strings.TrimSpace(c.Topic)
		c.ChatID = strings.TrimSpace(c.ChatID)
		out = append(out, c)
		if len(out) >= 8 {
			break
		}
	}
	if len(out) == 0 {
		return []NotifyChannel{{Type: "system", Enabled: true}}
	}
	return out
}

// notifyTypeList 给前端下拉用：类型、显示名、每个通道要填哪几个字段。
func notifyTypeList() []map[string]string {
	return []map[string]string{
		{"type": "system", "name": "手机通知栏", "hint": "不需要参数，靠 root 调 cmd notification"},
		{"type": "ntfy", "name": "ntfy", "hint": "服务器留空即 ntfy.sh；需要 主题，私有主题再填访问令牌"},
		{"type": "bark", "name": "Bark", "hint": "填设备 key（Bark App 里那串），点对点推 iPhone"},
		{"type": "serverchan", "name": "Server酱", "hint": "填 SendKey（SCT 开头），推到微信"},
		{"type": "telegram", "name": "Telegram", "hint": "填 bot token 与 chat_id"},
		{"type": "wecom", "name": "企业微信机器人", "hint": "填群机器人 webhook 完整地址"},
		{"type": "webhook", "name": "自定义 Webhook", "hint": "填地址即可；令牌会以 Bearer 放进 Authorization"},
	}
}
