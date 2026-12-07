package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const sessionCookie = "hp_session"

//go:embed web
var webFS embed.FS

type API struct {
	svc   *Service
	cfg   *Config
	video *ScreenVideo

	mu        sync.Mutex
	fails     int
	lockUntil time.Time
	streams   int
}

func NewAPI(svc *Service, cfg *Config) *API {
	return &API{svc: svc, cfg: cfg, video: newScreenVideo()}
}

func (a *API) Routes() http.Handler {
	mux := http.NewServeMux()
	// 兜底路由：页面文件直接吐 HTML，但 /api/ 下一律回 JSON 404。
	// 之前漏了这一步，接口名打错就会拿到一整页 index.html（200 + HTML），
	// 前端 res.json() 直接抛 "Unexpected token '<'"，排查方向全跑偏。
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "接口不存在：" + r.URL.Path})
			return
		}
		a.serveFile("index.html", "text/html; charset=utf-8")(w, r)
	})
	mux.HandleFunc("/index.html", a.serveFile("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("/style.css", a.serveFile("style.css", "text/css; charset=utf-8"))
	mux.HandleFunc("/app.js", a.serveFile("app.js", "application/javascript; charset=utf-8"))
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/api/login", a.handleLogin)
	mux.HandleFunc("/api/logout", a.handleLogout)
	mux.HandleFunc("/api/health", a.handleHealth)

	mux.HandleFunc("/api/state", a.auth(a.handleState))
	mux.HandleFunc("/api/stream", a.auth(a.handleStream))
	mux.HandleFunc("/api/caps", a.auth(a.handleCaps))
	mux.HandleFunc("/api/hotspot/start", a.auth(a.handleHotspotStart))
	mux.HandleFunc("/api/hotspot/stop", a.auth(a.handleHotspotStop))
	mux.HandleFunc("/api/hotspot/restart", a.auth(a.handleHotspotRestart))
	mux.HandleFunc("/api/hotspot/auto-stop", a.auth(a.handleAutoStop))
	mux.HandleFunc("/api/diag", a.auth(a.handleDiag))
	mux.HandleFunc("/api/selftest", a.auth(a.handleSelfTest))
	mux.HandleFunc("/api/export/clients.csv", a.auth(a.handleClientsCSV))
	mux.HandleFunc("/api/clients/", a.auth(a.handleClientAction))
	// 不带斜杠访问时 Go 的 mux 会 301 到 /api/clients/，前端 fetch 跟着跳一次
	// 很别扭。这里让 /api/clients 直接就是"客户端列表"（和路由器后台一样，
	// GET 列表、POST 到 /api/clients/<mac>/<action> 做动作），一份数据一处入口。
	mux.HandleFunc("/api/clients", a.auth(a.handleClientsList))
	mux.HandleFunc("/api/module", a.auth(a.handleModule))
	mux.HandleFunc("/api/module/restart", a.auth(a.handleModuleRestart))
	mux.HandleFunc("/api/config/export", a.auth(a.handleConfigExport))
	mux.HandleFunc("/api/config/import", a.auth(a.handleConfigImport))
	mux.HandleFunc("/api/log", a.auth(a.handleLog))
	mux.HandleFunc("/api/phone", a.auth(a.handlePhone))
	mux.HandleFunc("/api/phone/apn", a.auth(a.handlePhoneAPN))
	mux.HandleFunc("/api/phone/apn/diag", a.auth(a.handleAPNDiag))
	mux.HandleFunc("/api/phone/apn/restore", a.auth(a.handleAPNRestore))
	mux.HandleFunc("/api/phone/alerts", a.auth(a.handlePhoneAlerts))
	mux.HandleFunc("/api/phone/charge", a.auth(a.handlePhoneCharge))
	mux.HandleFunc("/api/phone/tempguard", a.auth(a.handlePhoneTempGuard))
	mux.HandleFunc("/api/phone/smart", a.auth(a.handlePhoneSmart))
	mux.HandleFunc("/api/phone/notify", a.auth(a.handlePhoneNotify))
	mux.HandleFunc("/api/notify/channels", a.auth(a.handleNotifyChannels))
	mux.HandleFunc("/api/notify/test", a.auth(a.handleNotifyTest))
	mux.HandleFunc("/api/phone/deep", a.auth(a.handlePhoneDeep))
	mux.HandleFunc("/api/router", a.auth(a.handleRouter))
	mux.HandleFunc("/api/router/isolation", a.auth(a.handleRouterIsolation))
	mux.HandleFunc("/api/router/acl", a.auth(a.handleRouterACL))
	mux.HandleFunc("/api/router/allow", a.auth(a.handleRouterAllow))
	mux.HandleFunc("/api/router/forward", a.auth(a.handleRouterForward))
	mux.HandleFunc("/api/router/dns", a.auth(a.handleRouterDNS))
	mux.HandleFunc("/api/router/notify", a.auth(a.handleRouterNotify))
	mux.HandleFunc("/api/router/schedule", a.auth(a.handleRouterSchedule))
	mux.HandleFunc("/api/router/traffic", a.auth(a.handleRouterTraffic))
	mux.HandleFunc("/api/router/history", a.auth(a.handleRouterHistory))
	mux.HandleFunc("/api/router/quota", a.auth(a.handleRouterQuota))
	mux.HandleFunc("/api/router/leases", a.auth(a.handleRouterLeases))
	mux.HandleFunc("/api/phone/history", a.auth(a.handlePhoneHistory))
	mux.HandleFunc("/api/upstream", a.auth(a.handleUpstream))
	mux.HandleFunc("/api/api-token", a.auth(a.handleAPIToken))
	mux.HandleFunc("/api/backup/export", a.auth(a.handleBackupExport))
	mux.HandleFunc("/api/backup/import", a.auth(a.handleBackupImport))
	mux.HandleFunc("/api/update", a.auth(a.handleUpdate))
	mux.HandleFunc("/api/screen/gesture", a.auth(a.handleScreenGesture))
	mux.HandleFunc("/api/screen/save", a.auth(a.handleScreenSave))
	mux.HandleFunc("/api/screen/shots", a.auth(a.handleScreenShots))
	mux.HandleFunc("/api/screen/shot", a.auth(a.handleScreenShot))
	mux.HandleFunc("/api/scene", a.auth(a.handleScene))
	mux.HandleFunc("/api/scene/rule", a.auth(a.handleSceneRule))
	mux.HandleFunc("/api/scene/loc", a.auth(a.handleSceneLoc))
	mux.HandleFunc("/api/scene/run", a.auth(a.handleSceneRun))
	mux.HandleFunc("/api/power", a.auth(a.handlePower))
	mux.HandleFunc("/api/power/profile", a.auth(a.handlePowerProfile))
	mux.HandleFunc("/api/power/wake", a.auth(a.handleWakeLock))
	mux.HandleFunc("/api/dev", a.auth(a.handleDev))
	mux.HandleFunc("/api/power/restore", a.auth(a.handlePowerRestore))
	mux.HandleFunc("/api/power/drain", a.auth(a.handlePowerDrain))
	mux.HandleFunc("/api/sound", a.auth(a.handleSound))
	mux.HandleFunc("/api/sound/test", a.auth(a.handleSoundTest))
	mux.HandleFunc("/api/sound/speak", a.auth(a.handleSoundSpeak))
	mux.HandleFunc("/api/screen", a.auth(a.handleScreen))
	mux.HandleFunc("/api/screen/quality", a.auth(a.handleScreenQuality))
	mux.HandleFunc("/api/screen/frame", a.auth(a.handleScreenFrame))
	mux.HandleFunc("/api/screen/stream", a.auth(a.handleScreenStream))
	mux.HandleFunc("/api/screen/video", a.auth(a.handleScreenVideo))
	mux.HandleFunc("/api/screen/video/info", a.auth(a.handleScreenVideoInfo))
	mux.HandleFunc("/api/screen/tap", a.auth(a.handleScreenTap))
	mux.HandleFunc("/api/screen/swipe", a.auth(a.handleScreenSwipe))
	mux.HandleFunc("/api/screen/text", a.auth(a.handleScreenText))
	mux.HandleFunc("/api/screen/key", a.auth(a.handleScreenKey))
	mux.HandleFunc("/api/screen/blackout", a.auth(a.handleScreenBlackout))
	mux.HandleFunc("/api/screen/wake", a.auth(a.handleScreenWake))
	mux.HandleFunc("/api/screen/restore-power", a.auth(a.handleScreenRestorePower))
	return mux
}

func (a *API) serveFile(name, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := webFS.ReadFile("web/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	}
}

// ---------------------------------------------------------------- auth

func (a *API) signToken(exp int64) string {
	mac := hmac.New(sha256.New, []byte(a.cfg.PanelSecret))
	mac.Write([]byte("session:" + strconv.FormatInt(exp, 10)))
	return strconv.FormatInt(exp, 10) + "." + hex.EncodeToString(mac.Sum(nil))
}

func (a *API) verifyToken(token string) bool {
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return false
	}
	exp, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || exp < time.Now().Unix() {
		return false
	}
	mac := hmac.New(sha256.New, []byte(a.cfg.PanelSecret))
	mac.Write([]byte("session:" + parts[0]))
	want := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(parts[1]), []byte(want))
}

func (a *API) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 脚本 / Home Assistant 走 Authorization: Bearer <token>，
		// 不用去模拟登录拿 cookie（也要能进任何 /api 接口）。
		if tok := a.svc.cfg.APIToken(); tok != "" {
			h := r.Header.Get("Authorization")
			if strings.HasPrefix(h, "Bearer ") && subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(h, "Bearer ")), []byte(tok)) == 1 {
				next(w, r)
				return
			}
		}
		cookie, err := r.Cookie(sessionCookie)
		if err != nil || !a.verifyToken(cookie.Value) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "未登录或登录已过期"})
			return
		}
		next(w, r)
	}
}

func (a *API) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	a.mu.Lock()
	locked := time.Now().Before(a.lockUntil)
	a.mu.Unlock()
	if locked {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"ok":    false,
			"error": "口令错误次数过多，请 30 秒后再试",
		})
		return
	}

	var body struct {
		Password string `json:"password"`
	}
	_ = decodeBody(r, &body)
	password := strings.TrimSpace(body.Password)

	if subtle.ConstantTimeCompare([]byte(password), []byte(a.cfg.PanelPassword)) != 1 {
		a.mu.Lock()
		a.fails++
		if a.fails >= 5 {
			a.fails = 0
			a.lockUntil = time.Now().Add(30 * time.Second)
		}
		a.mu.Unlock()
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "口令不正确"})
		return
	}

	a.mu.Lock()
	a.fails = 0
	a.lockUntil = time.Time{}
	a.mu.Unlock()

	exp := time.Now().Add(12 * time.Hour).Unix()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    a.signToken(exp),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   12 * 3600,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *API) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *API) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"ready":    true,
		"version":  Version,
		"mock":     a.svc.mock,
		"uptime_s": int64(time.Since(a.svc.startedAt).Seconds()),
	})
}

// ---------------------------------------------------------------- state

func (a *API) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.svc.Snapshot())
}

func (a *API) handleCaps(w http.ResponseWriter, r *http.Request) {
	if a.svc.col == nil {
		writeJSON(w, http.StatusOK, mockCaps())
		return
	}
	writeJSON(w, http.StatusOK, a.svc.col.caps)
}

func (a *API) handleStream(w http.ResponseWriter, r *http.Request) {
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

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	send := func() bool {
		data, err := json.Marshal(a.svc.Snapshot())
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !send() {
		return
	}

	interval := time.Duration(a.cfg.PollSeconds) * time.Second
	if interval < time.Second {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}

// ---------------------------------------------------------------- hotspot

func (a *API) handleHotspotStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body HotspotConfig
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	if body.SSID == "" {
		body.SSID = a.cfg.Hotspot.SSID
	}
	if body.Security == "" {
		body.Security = a.cfg.Hotspot.Security
	}
	if body.Band == "" {
		body.Band = a.cfg.Hotspot.Band
	}
	if body.Password == "" && (body.Security == "wpa2" || body.Security == "wpa3") {
		body.Password = a.cfg.Hotspot.Password
	}

	output, err := a.svc.StartHotspot(body)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error(), "output": output})
		return
	}
	a.svc.invalidateSnapshot()
	// 通知客户端多一层保护：热点真起来了才念，播报失败不影响返回值
	a.svc.scene.AnnounceManual(true)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": output})
}

func (a *API) handleHotspotStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	output, err := a.svc.StopHotspot()
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error(), "output": output})
		return
	}
	a.svc.invalidateSnapshot()
	a.svc.scene.AnnounceManual(false)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": output})
}

func (a *API) handleHotspotRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	output, err := a.svc.RestartHotspot(nil)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error(), "output": output})
		return
	}
	a.svc.invalidateSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": output})
}

// ---------------------------------------------------------------- clients

func (a *API) handleAutoStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Minutes int `json:"minutes"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	if err := a.svc.ScheduleAutoStop(body.Minutes); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	a.svc.invalidateSnapshot()
	message := "已取消定时关闭"
	if body.Minutes > 0 {
		message = fmt.Sprintf("%d 分钟后自动关闭热点", body.Minutes)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": message})
}

func (a *API) handleDiag(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	report := a.svc.Diag()
	name := "hotspotd-diag-" + time.Now().Format("20060102-150405") + ".txt"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(report))
}

// handleClientsList 返回当前连在热点上的设备列表。
//
// 面板一直是从 /api/state 里拿 clients 的，但对外讲这就是个"路由器后台"，
// /api/clients 理所当然该有列表；之前这里回 404 只写了"路径应为 ..."，
// 拿接口试的人第一下就撞墙。
func (a *API) handleClientsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET；对单台设备操作请 POST /api/clients/<mac>/<action>"})
		return
	}
	clients := a.svc.currentClients()
	if clients == nil {
		clients = []Client{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"count":   len(clients),
		"clients": clients,
	})
}

func (a *API) handleClientsCSV(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	clients := a.svc.currentClients()

	name := "hotspot-clients-" + time.Now().Format("20060102-150405") + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")

	// Excel 识别 UTF-8 需要 BOM
	_, _ = w.Write([]byte("\xef\xbb\xbf"))
	writer := csv.NewWriter(w)
	_ = writer.Write([]string{
		"MAC", "备注", "主机名", "IP", "厂商", "状态",
		"信号dBm", "在线时长s", "下行累计B", "上行累计B",
		"下行限速kbps", "上行限速kbps", "封禁",
	})
	for _, c := range clients {
		line := []string{
			csvSafe(c.MAC), csvSafe(c.Name), csvSafe(c.Hostname), csvSafe(c.IP),
			csvSafe(c.Vendor), csvSafe(c.State),
			numOrEmpty(c.RSSI), numOrEmpty(c.OnlineS), numOrEmpty(c.TxTotal), numOrEmpty(c.RxTotal),
			strconv.Itoa(c.LimitDownKbps), strconv.Itoa(c.LimitUpKbps),
			boolCN(c.Blocked),
		}
		_ = writer.Write(line)
	}
	writer.Flush()
}

// csvSafe 防公式注入：设备主机名是外部输入，以 = + - @ 开头会被 Excel 当公式执行。
func csvSafe(value string) string {
	if value == "" {
		return value
	}
	switch value[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + value
	}
	return value
}

func numOrEmpty[T ~int | ~int64](value *T) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(int64(*value), 10)
}

func boolCN(value bool) string {
	if value {
		return "是"
	}
	return "否"
}

func (a *API) handleClientAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/clients/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "路径应为 /api/clients/<mac>/<action>"})
		return
	}
	mac := strings.ToLower(parts[0])
	action := parts[1]

	// MAC 是设备表、tc/iptables 规则的键，非法值必须挡在入口，
	// 否则会写进配置并在真机上生成注定报错的命令。
	if mac == "all" {
		if action != "limit" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "all 只支持 limit 动作"})
			return
		}
	} else if !validMAC(mac) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "MAC 地址格式不正确"})
		return
	}

	switch action {
	case "kick":
		output, err := a.svc.Kick(mac)
		replyResult(w, output, err)
	case "limit":
		var body struct {
			DownKbps int `json:"down_kbps"`
			UpKbps   int `json:"up_kbps"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		if body.DownKbps < 0 || body.UpKbps < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "限速值不能为负"})
			return
		}
		if mac == "all" {
			// 一键全局限速：作用于当前所有已连接设备
			output, err := a.svc.SetGlobalLimit(body.DownKbps, body.UpKbps)
			replyResult(w, output, err)
			return
		}
		err := a.svc.SetLimit(mac, body.DownKbps, body.UpKbps)
		replyResult(w, "", err)
	case "name":
		var body struct {
			Name string `json:"name"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		// 长度/字符集属于请求参数问题，用 400 而不是 409，前端和脚本都好判断
		if len([]rune(strings.TrimSpace(body.Name))) > 24 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "备注最多 24 个字"})
			return
		}
		err := a.svc.SetName(mac, body.Name)
		replyResult(w, "", err)
	case "block":
		var body struct {
			Blocked bool `json:"blocked"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		err := a.svc.SetBlock(mac, body.Blocked)
		replyResult(w, "", err)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "未知操作：" + action})
	}
}

func replyResult(w http.ResponseWriter, output string, err error) {
	if err != nil {
		// 软提示：设置已经生效，只是提醒一句（比如热点没开、策略等开热点再下发）。
		// 以前这里统一回 ok:false，用户以为没保存，反复点同一颗按钮。
		if msg, soft := isSoft(err); soft {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": output, "warning": msg})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error(), "output": output})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": output})
}

func writeJSON(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}

// ---------------------------------------------------------------- module

func (a *API) handleModule(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"version":      Version,
			"mock":         a.svc.mock,
			"password":     a.cfg.PanelPassword,
			"port":         a.cfg.Port,
			"listen":       a.cfg.Listen,
			"auto_start":   a.cfg.AutoStart,
			"poll_seconds": a.cfg.PollSeconds,
			"config_path":  filepath.Join(DataDir, "config.json"),
			"log_path":     filepath.Join(DataDir, "hotspotd.log"),
			"arch":         runtime.GOARCH,
		})
		return
	case http.MethodPost:
		var body struct {
			AutoStart   *bool `json:"auto_start"`
			PollSeconds *int  `json:"poll_seconds"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		if body.AutoStart != nil {
			a.cfg.AutoStart = *body.AutoStart
		}
		if body.PollSeconds != nil {
			value := *body.PollSeconds
			if value < 1 || value > 10 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "采样间隔只支持 1-10 秒"})
				return
			}
			a.cfg.PollSeconds = value
		}
		if err := a.cfg.Save(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

func (a *API) handleModuleRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.mock {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "mock 模式下不重启进程"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "面板进程已退出，由模块守护脚本在 2 秒内重新拉起",
	})
	go func() {
		// 交给 service.sh 的 while 循环重启；直接退出即可
		time.Sleep(600 * time.Millisecond)
		os.Exit(0)
	}()
}

func (a *API) handleLog(w http.ResponseWriter, r *http.Request) {
	lines := 120
	if value, err := strconv.Atoi(r.URL.Query().Get("lines")); err == nil && value > 0 && value <= 500 {
		lines = value
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	level := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("level")))

	logPath := filepath.Join(DataDir, "hotspotd.log")
	var buf bytes.Buffer
	// 轮转出去的 .1 也要读，否则"昨天出的问题"永远搜不到
	if prev, err := os.ReadFile(logPath + ".1"); err == nil {
		buf.Write(prev)
		if len(prev) > 0 && prev[len(prev)-1] != '\n' {
			buf.WriteByte('\n')
		}
	}
	cur, err := os.ReadFile(logPath)
	buf.Write(cur)
	data := buf.Bytes()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "lines": []string{"日志文件暂不可用：" + err.Error()}, "total": 0, "matched": 0})
		return
	}
	// 只留最近 8000 行再过滤：日志长期跑能到几十 MB，全量 split 一遍
	// 在手机上要几百毫秒，而用户要找的问题基本都在尾部。
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	const scanMax = 8000
	if len(all) > scanMax {
		all = all[len(all)-scanMax:]
	}

	var matched []string
	if query != "" || level != "" {
		lq := strings.ToLower(query)
		for _, line := range all {
			if lq != "" && !strings.Contains(strings.ToLower(line), lq) {
				continue
			}
			if !logLevelMatch(line, level) {
				continue
			}
			matched = append(matched, line)
		}
	} else {
		matched = all
	}
	total := len(matched)
	if len(matched) > lines {
		matched = matched[len(matched)-lines:]
	}
	if matched == nil {
		matched = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"lines":   matched,
		"total":   len(all),
		"matched": total,
		"scanned": len(all),
		"trimmed": total > len(matched),
	})
}

// logLevelMatch 按关键字粗分级别。Go 标准库日志没有级别，这里能给的
// 只能是"这行看着像错误 / 像警告"，够用来把几百行噪音筛掉。
func logLevelMatch(line, level string) bool {
	switch level {
	case "err", "error":
		return containsAnyFold(line, "error", "failed", "失败", "报错", "拒绝", "panic", "fatal")
	case "warn", "warning":
		return containsAnyFold(line, "warn", "warning", "警告", "超时", "timeout", "退避", "重试")
	case "speak", "chime":
		return containsAnyFold(line, "播报", "报时", "speak", "chime", "announce")
	}
	return true
}

func containsAnyFold(line string, words ...string) bool {
	lower := strings.ToLower(line)
	for _, word := range words {
		if strings.Contains(lower, strings.ToLower(word)) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- 配置导入导出

// configMutableKeys 是允许通过导入改的顶层键。白名单而不是黑名单：
// path 这类内部字段、以及将来新加的、不该被外部覆盖的字段，默认就进不来。
var configMutableKeys = map[string]bool{
	"auto_start_hotspot": true,
	"port":               true,
	"listen":             true,
	"poll_seconds":       true,
	"hotspot":            true,
	"limits":             true,
	"global_limit":       true,
	"names":              true,
	"blocked":            true,
	"phone_alerts":       true,
	"notify_channels":    true,
	"charge_guard":       true,
	"temp_guard":         true,
	"smart_charge":       true,
	"router":             true,
	"chime":              true,
	"scene":              true,
	"power":              true,
	"wake_lock":          true,
	"dev":                true,
	"upstream":           true,
	"update":             true,
	"api_token":          true,
	"apn_original":       true,
}

// handleConfigExport 把整份配置当文件下载。
// 口令和签名密钥也在里面——这是用户自己的备份，漏了就换口令，但不给
// 就没法做到"刷完机一键恢复"。
func (a *API) handleConfigExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	data, err := json.MarshalIndent(a.cfg, "", "  ")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "导出失败：" + err.Error()})
		return
	}
	name := fmt.Sprintf("hotspot-panel-config-%s.json", time.Now().Format("20060102-1504"))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// handleConfigImport 合并导入：请求体里出现的键才覆盖，没出现的保持原样。
//
// 用"当前配置解成 map → 覆盖键 → 再反序列化回 a.cfg"这条路，而不是新建
// 一个 Config 再整体替换：Config 里有 sync.Mutex 和 path/rev，整体替换
// 既要拷锁（go vet 直接报 copylocks），又会把正在用的 rev 归零，
// 面板会以为自己读到了"新配置"从而丢掉缓存。
func (a *API) handleConfigImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求体失败"})
		return
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(body, &patch); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "不是合法的配置 JSON：" + err.Error()})
		return
	}
	if len(patch) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "配置是空的，没有可导入的内容"})
		return
	}

	curData, err := json.Marshal(a.cfg)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "读取当前配置失败"})
		return
	}
	merged := map[string]json.RawMessage{}
	if err := json.Unmarshal(curData, &merged); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "当前配置解析失败"})
		return
	}

	var applied, skipped []string
	for key, value := range patch {
		if !configMutableKeys[key] {
			skipped = append(skipped, key)
			continue
		}
		merged[key] = value
		applied = append(applied, key)
	}
	if len(applied) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":      false,
			"error":   "请求体里没有可导入的配置项",
			"skipped": skipped,
		})
		return
	}

	final, err := json.Marshal(merged)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "合并配置失败"})
		return
	}
	if err := json.Unmarshal(final, a.cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "配置字段类型不对：" + err.Error()})
		return
	}
	// 兜底：导入的配置把口令/端口写空时，别让面板再也打不开。
	if strings.TrimSpace(a.cfg.PanelPassword) == "" {
		a.cfg.PanelPassword = randomPassword(10)
	}
	if a.cfg.PanelSecret == "" {
		a.cfg.PanelSecret = randomHex(24)
	}
	if a.cfg.Port <= 0 || a.cfg.Port > 65535 {
		a.cfg.Port = 8080
	}
	if a.cfg.PollSeconds < 1 {
		a.cfg.PollSeconds = 2
	}
	if err := a.cfg.Save(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存配置失败：" + err.Error()})
		return
	}
	a.svc.invalidateSnapshot()

	output := fmt.Sprintf("已导入 %d 项配置并保存（%s）", len(applied), strings.Join(applied, "、"))
	if len(skipped) > 0 {
		output += "；忽略了不可导入的键：" + strings.Join(skipped, "、")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"output":  output,
		"applied": applied,
		"skipped": skipped,
	})
}

// ---------------------------------------------------------------- phone// ---------------------------------------------------------------- phone

func (a *API) handlePhone(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	if a.svc.phone == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "phone": map[string]any{}})
		return
	}
	// 走 3 秒快照而不是 Refresh：这个接口每次刷新都会被调，
	// 而 collectSignal 里的 dumpsys telephony.registry 要一两秒。
	// 电量/信号本来就是"几秒级"的量，没必要每次重新采。
	data := a.svc.phone.Snapshot(a.svc.cfg)
	apns, apnErr := a.svc.phone.ListAPN()
	out := map[string]any{
		"ok":    true,
		"phone": data,
		"apn": map[string]any{
			"list":  apns,
			"error": apnErr,
		},
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) handlePhoneAPN(w http.ResponseWriter, r *http.Request) {
	if a.svc.phone == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "手机信息还没就绪"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		list, errText := a.svc.phone.ListAPN()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"list":     list,
			"error":    errText,
			"original": a.cfg.APNOriginalCopy(),
		})
	case http.MethodPost:
		var body struct {
			ID int `json:"id"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		output, attempts, err := a.svc.phone.SwitchAPN(body.ID, a.cfg)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error(), "attempts": attempts})
			return
		}
		a.svc.invalidateSnapshot()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": output, "attempts": attempts})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET/POST"})
	}
}

func (a *API) handleAPNRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.phone == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "手机信息还没就绪"})
		return
	}
	output, attempts, err := a.svc.phone.RestoreAPN(a.cfg)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error(), "attempts": attempts})
		return
	}
	a.svc.invalidateSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": output, "attempts": attempts})
}

func (a *API) handlePhoneAlerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	// 以现有配置为底再叠加请求体：只改一个字段（比如只传 warn）时，
	// 其余阈值不该被零值抹掉。以前 `POST {}` 会把告警直接关掉、告警阈值
	// 全变 0，用户看到的是"我什么都没改，它自己变成 0 了"。
	body := a.svc.cfg.PhoneAlertsCopy()
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	if body.Enabled {
		if body.Warn <= 0 || body.Warn > 100 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "偏低阈值应在 1~100 之间"})
			return
		}
		if body.Critical <= 0 || body.Critical >= body.Warn {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "很低阈值要小于偏低阈值"})
			return
		}
		if body.Emergency < 0 || body.Emergency >= body.Critical {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "告急阈值要小于很低阈值"})
			return
		}
		if body.RenotifyMin <= 0 || body.RenotifyMin > 720 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "重复提醒间隔应在 1~720 分钟"})
			return
		}
	}
	a.svc.cfg.SetPhoneAlerts(body)
	a.svc.invalidateSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "告警阈值已保存"})
}

func (a *API) handlePhoneCharge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.phone == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "手机信息还没就绪"})
		return
	}
	// 同样是"以现有配置为底"：只改停充阈值时不该把恢复阈值和冷却时间清零，
	// 否则会退化成 0 分钟冷却、一到阈值就反复充停。
	cur := a.svc.cfg.ChargeGuardCopy()
	body := struct {
		Enabled        bool `json:"enabled"`
		StopAt         int  `json:"stop_at"`
		ResumeAt       int  `json:"resume_at"`
		MinIntervalMin int  `json:"min_interval_min"`
	}{cur.Enabled, cur.StopAt, cur.ResumeAt, cur.MinIntervalMin}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	if body.Enabled && a.svc.phone.chargeNodePath() == "" {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "本机没有可写的停充节点，充电保护用不了"})
		return
	}
	if err := a.svc.phone.SetChargeGuard(a.svc.cfg, body.Enabled, body.StopAt, body.ResumeAt, body.MinIntervalMin); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	a.svc.invalidateSnapshot()
	msg := "充电保护已关闭"
	if body.Enabled {
		interval := body.MinIntervalMin
		if interval == 0 {
			interval = 10
		}
		msg = fmt.Sprintf("充电保护已开启：%d%% 停充，降到 %d%% 恢复，两次动作之间至少隔 %d 分钟",
			body.StopAt, body.ResumeAt, interval)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
}

// handlePhoneTempGuard：充电温控。与充电保护共用同一个停充开关，
// 所以这里也只改阈值，实际动作交给仲裁逻辑。
func (a *API) handlePhoneTempGuard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.phone == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "手机信息还没就绪"})
		return
	}
	cur := a.svc.cfg.TempGuardCopy()
	body := struct {
		Enabled        bool `json:"enabled"`
		StopAt         int  `json:"stop_at"`
		ResumeAt       int  `json:"resume_at"`
		MinIntervalMin int  `json:"min_interval_min"`
	}{cur.Enabled, cur.StopAt, cur.ResumeAt, cur.MinIntervalMin}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
		return
	}
	if body.Enabled && a.svc.phone.chargeNodePath() == "" {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "本机没有可写的停充节点，温控用不了"})
		return
	}
	if err := a.svc.phone.SetTempGuard(a.svc.cfg, body.Enabled, body.StopAt, body.ResumeAt, body.MinIntervalMin); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	a.svc.invalidateSnapshot()
	interval := body.MinIntervalMin
	if interval == 0 {
		interval = 5
	}
	msg := fmt.Sprintf("阈值已保存（%d℃ 停 / %d℃ 恢复 / 间隔 %d 分钟），但温控当前是关闭的：勾上开关才生效",
		body.StopAt, body.ResumeAt, interval)
	if body.Enabled {
		msg = fmt.Sprintf("充电温控已开启：%d℃ 停充，降到 %d℃ 恢复，两次动作之间至少隔 %d 分钟",
			body.StopAt, body.ResumeAt, interval)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
}

// handlePhoneSmart：智慧充电。保护时段内守目标电量，出门前再放行充满。
func (a *API) handlePhoneSmart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.phone == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "手机信息还没就绪"})
		return
	}
	body := a.svc.cfg.SmartChargeCopy()
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
		return
	}
	if body.Enabled && a.svc.phone.chargeNodePath() == "" {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "本机没有可写的停充节点，智慧充电用不了"})
		return
	}
	if err := a.svc.phone.SetSmartCharge(a.svc.cfg, body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	a.svc.invalidateSnapshot()
	msg := fmt.Sprintf("参数已保存（目标 %d%%、时段 %s~%s），但智慧充电当前是关闭的：勾上开关才生效",
		body.Target, body.From, body.To)
	if body.Enabled {
		msg = fmt.Sprintf("智慧充电已开启：%s~%s 之间保持 %d%%，%s 前 %d 分钟放行充满（回差 %d%%）",
			body.From, body.To, body.Target, body.To, body.FillLeadMin, body.Hysteresis)
		if body.CoolDownC > 0 {
			msg += fmt.Sprintf("；电池到 %d℃ 时目标再降 5%%", body.CoolDownC)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
}

func (a *API) handlePhoneNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.phone == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "手机信息还没就绪"})
		return
	}
	msg, err := a.svc.phone.TestNotify(a.svc.cfg.NotifyCopy())
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
}

// handleNotifyChannels：GET 读通道列表，POST 保存（会先清洗再落盘）。
func (a *API) handleNotifyChannels(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"channels": a.svc.cfg.NotifyCopy(),
			"types":    notifyTypeList(),
		})
	case http.MethodPost:
		var body struct {
			Channels []NotifyChannel `json:"channels"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
			return
		}
		clean := a.svc.cfg.SetNotify(body.Channels)
		enabled := 0
		for _, c := range clean {
			if c.Enabled {
				enabled++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"channels": clean,
			"output":   fmt.Sprintf("已保存 %d 条通道，其中 %d 条启用", len(clean), enabled),
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET/POST"})
	}
}

// handleNotifyTest 给指定通道（或全部启用通道）发一条测试通知，
// 返回逐条结果——哪条通了、哪条为什么没通，面板上直接能看到。
func (a *API) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Index *int `json:"index"`
	}
	// 允许空 body：不传 index 就是全场测试。
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body)

	ch := a.svc.cfg.NotifyCopy()
	probe := ch
	if body.Index != nil && *body.Index >= 0 && *body.Index < len(ch) {
		probe = []NotifyChannel{ch[*body.Index]}
	}
	res := sendNotifications(probe, "热点管理面板", "这是一条测试通知：电量告警、插拔电源、充电保护都走这些通道")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"results": res,
		"output":  notifySummary(res),
	})
}

// handleSound：GET 读报时配置与状态，POST 改配置。
func (a *API) handleSound(w http.ResponseWriter, r *http.Request) {
	if a.svc.chime == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "报时模块还没就绪"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "chime": a.svc.chime.Snapshot()})
	case http.MethodPost:
		var body ChimeConfig
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
			return
		}
		if err := a.svc.chime.SetConfig(body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		msg := "整点报时已关闭"
		if body.Enabled {
			parts := []string{}
			if body.OnHour {
				parts = append(parts, "整点")
			}
			if body.OnHalf {
				parts = append(parts, "半点")
			}
			msg = fmt.Sprintf("整点报时已开启：%s，静默 %d 点~%d 点", strings.Join(parts, " + "), body.QuietFrom, body.QuietTo)
			if body.QuietFrom == body.QuietTo {
				msg = fmt.Sprintf("整点报时已开启：%s，不设静默时段", strings.Join(parts, " + "))
			}
		}
		a.svc.invalidateSnapshot()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

// handleSoundTest：面板「试听」，立刻响一次，回传实际用的通道。
func (a *API) handleSoundTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.chime == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "报时模块还没就绪"})
		return
	}
	// 先确保 WAV 素材落盘，面板能直接看到路径与是否就绪
	res := a.svc.chime.Test()
	via, _ := res["via"].(string)
	text, _ := res["text"].(string)
	out := map[string]any{"ok": true, "via": via, "text": text, "output": "已试听：" + text}
	if e, ok := res["error"].(string); ok && e != "" {
		out["ok"] = false
		out["error"] = e
		out["output"] = "没响出来：" + e
		writeJSON(w, http.StatusConflict, out)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleSoundSpeak：把一段任意文字念出来（后面接真 TTS 服务时协议不用改）。
func (a *API) handleSoundSpeak(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.chime == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "报时模块还没就绪"})
		return
	}
	var req SpeechRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
		return
	}
	// 只说"响一声"的时候也算一次有效请求，所以默认 tick=true
	via, text, voice, err := a.svc.chime.Speak(req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	out := map[string]any{
		"ok":     true,
		"via":    via,
		"text":   text,
		"voice":  voice,
		"output": "已播报：" + text,
	}
	wantsVoice := req.Speak == nil || *req.Speak
	if wantsVoice && !voice {
		out["output"] = "没念出来（本机没装 App），文字已发到通知栏：" + text
	}
	if !wantsVoice {
		out["output"] = "已响一声提示音：" + text
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAPNDiag：把 APN 切换用到的现场信息一次性回给面板。
func (a *API) handleAPNDiag(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	if a.svc.phone == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "手机信息还没就绪"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "diag": a.svc.phone.DiagnoseAPN()})
}

// handlePhoneDeep 是深度诊断入口：一次跑十几个 dumpsys，结果缓存 15 秒。
// 单独开接口而不是塞进 /api/state，是因为它太慢，会拖住每秒推送。
func (a *API) handlePhoneDeep(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	if a.svc.phone == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "手机信息还没就绪"})
		return
	}
	force := r.URL.Query().Get("force") == "1"
	if force {
		a.svc.phone.deep = deepCache{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deep": a.svc.phone.CollectDeep()})
}

// ---------------------------------------------------------------- 路由器策略

func (a *API) handleRouter(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	snap := a.svc.RouterSnapshot()
	snap["ok"] = true
	snap["caps"] = map[string]any{
		"root": a.svc.col != nil && a.svc.col.caps.Level == "root",
	}
	writeJSON(w, http.StatusOK, snap)
}

func (a *API) handleRouterIsolation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	replyResult(w, "", a.svc.SetIsolation(body.Enabled))
}

func (a *API) handleRouterACL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Mode     string   `json:"mode"`
		AutoMACs []string `json:"auto_macs"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	if !validACLMode(body.Mode) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "mode 只能是 off / white / black",
		})
		return
	}
	replyResult(w, "访问模式："+normalizeACLMode(body.Mode), a.svc.SetACLMode(body.Mode, body.AutoMACs))
}

func (a *API) handleRouterAllow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		MAC     string `json:"mac"`
		Allowed bool   `json:"allowed"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	mac := strings.ToLower(strings.TrimSpace(body.MAC))
	if !validMAC(mac) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "MAC 地址格式不正确"})
		return
	}
	if err := a.svc.SetAllowed(mac, body.Allowed); err != nil {
		replyResult(w, "", err)
		return
	}
	// 以前这里回 {"ok":true} 但不带任何话，面板弹个空提示，用户不知道到底
	// 加进去了没有。白名单模式里加白名单才有意义，模式不对时要说清楚。
	mode := normalizeACLMode(a.svc.cfg.RouterCopy().ACLMode)
	var msg string
	switch {
	case body.Allowed && mode != "white":
		msg = "已加入白名单：" + mac + "（当前访问模式不是白名单，暂不生效）"
	case body.Allowed:
		msg = "已加入白名单：" + mac
	case !body.Allowed && mode == "black":
		msg = "已加入黑名单：" + mac
	case !body.Allowed:
		msg = "已移出白名单：" + mac
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg, "mac": mac, "allowed": body.Allowed, "acl_mode": mode})
}

func (a *API) handleRouterForward(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Action string `json:"action"`
		Proto  string `json:"proto"`
		Port   int    `json:"port"`
		ToIP   string `json:"to_ip"`
		ToPort int    `json:"to_port"`
		Note   string `json:"note"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	switch body.Action {
	case "add":
		rule := ForwardRule{Proto: body.Proto, Port: body.Port, ToIP: strings.TrimSpace(body.ToIP), ToPort: body.ToPort, Note: body.Note}
		replyResult(w, "", a.svc.AddForward(rule))
	case "remove":
		replyResult(w, "", a.svc.RemoveForward(body.Proto, body.Port))
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "action 只能是 add / remove"})
	}
}

func (a *API) handleRouterDNS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Enabled bool   `json:"enabled"`
		Server  string `json:"server"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	replyResult(w, "", a.svc.SetDNSPolicy(body.Enabled, strings.TrimSpace(body.Server)))
}

func (a *API) handleRouterNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Enabled     *bool `json:"enabled"`
		NotifyLeave *bool `json:"notify_leave"`
		MaxClients  *int  `json:"max_clients"`
		KickIdle    *bool `json:"kick_idle"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	p := a.svc.cfg.RouterCopy()
	var parts []string
	if body.Enabled != nil {
		p.NotifyJoin = *body.Enabled
		if *body.Enabled {
			parts = append(parts, "接入通知已开（走所有启用的推送通道）")
		} else {
			parts = append(parts, "接入通知已关")
		}
	}
	if body.NotifyLeave != nil {
		p.NotifyLeave = *body.NotifyLeave
		if *body.NotifyLeave {
			parts = append(parts, "断开通知已开")
		} else {
			parts = append(parts, "断开通知已关")
		}
	}
	if body.MaxClients != nil {
		n := *body.MaxClients
		if n < 0 || n > 64 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "最大连接数只能是 0~64（0 = 不限）"})
			return
		}
		p.MaxClients = n
		if n == 0 {
			parts = append(parts, "连接数不限")
		} else {
			parts = append(parts, fmt.Sprintf("最多 %d 台在线", n))
		}
	}
	if body.KickIdle != nil {
		p.KickIdle = *body.KickIdle
		if *body.KickIdle {
			parts = append(parts, "超员时踢最久空闲")
		} else {
			parts = append(parts, "超员不自动踢")
		}
	}
	if len(parts) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "没有可修改的字段"})
		return
	}
	replyResult(w, strings.Join(parts, "；"), a.svc.SetRouter(p))
}

func (a *API) handleRouterTraffic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		MAC string `json:"mac"`
	}
	_ = decodeBody(r, &body)
	if body.MAC != "" && !validMAC(strings.ToLower(body.MAC)) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "MAC 地址格式不正确"})
		return
	}
	if a.svc.traffic != nil {
		a.svc.traffic.Reset(strings.ToLower(body.MAC))
	}
	a.svc.invalidateSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "流量账已清零"})
}

// handleRouterHistory 返回分钟级流量曲线（24 小时内）。
func (a *API) handleRouterHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	if a.svc.traffic == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "points": []any{}, "minutes": 180})
		return
	}
	minutes := 180
	if v, err := strconv.Atoi(r.URL.Query().Get("minutes")); err == nil && v > 0 {
		minutes = v
	}
	writeJSON(w, http.StatusOK, a.svc.traffic.History(minutes))
}

// handleRouterQuota 单设备日流量配额：set / remove。
func (a *API) handleRouterQuota(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Action  string `json:"action"`
		MAC     string `json:"mac"`
		DailyMB int    `json:"daily_mb"`
		Act     string `json:"act"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	mac := strings.ToLower(strings.TrimSpace(body.MAC))
	if !validMAC(mac) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "MAC 地址格式不正确"})
		return
	}
	p := a.svc.cfg.RouterCopy()
	if p.Quotas == nil {
		p.Quotas = map[string]QuotaSpec{}
	}
	switch strings.ToLower(body.Action) {
	case "remove", "del", "delete":
		if _, ok := p.Quotas[mac]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "这台设备没有配额"})
			return
		}
		delete(p.Quotas, mac)
		replyResult(w, "已取消该设备的流量配额", a.svc.SetRouter(p))
	case "set", "add", "":
		if body.DailyMB <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "配额要大于 0 MB（要取消请用 remove）"})
			return
		}
		if body.DailyMB > 1024*1024 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "配额上限 1048576 MB"})
			return
		}
		act, err := normalizeQuotaAction(body.Act)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		p.Quotas[mac] = QuotaSpec{DailyMB: body.DailyMB, Action: act}
		name := a.svc.cfg.NamesCopy()[mac]
		if name == "" {
			name = mac
		}
		replyResult(w, fmt.Sprintf("%s：每天超过 %d MB 自动%s", name, body.DailyMB, quotaActionCN(act)), a.svc.SetRouter(p))
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "action 只支持 set / remove"})
	}
}

func quotaActionCN(act string) string {
	switch act {
	case "block":
		return "断网"
	case "kick":
		return "踢下线"
	default:
		return "限速（512/256 kbps）"
	}
}

// handleRouterLeases 读 DHCP 租约。
func (a *API) handleRouterLeases(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	if a.svc.mock {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"leases": []Lease{{Expiry: time.Now().Add(2 * time.Hour).Unix(), LeftS: 7200, MAC: "aa:bb:cc:dd:ee:ff", IP: "192.168.43.101", Hostname: "mock-laptop"}},
			"source": "mock",
		})
		return
	}
	leases, src := ReadLeases()
	out := map[string]any{"ok": true, "leases": leases}
	if len(leases) == 0 {
		out["error"] = src
	} else {
		out["source"] = src
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRouterSchedule 定时断网：add / remove / toggle。
func (a *API) handleRouterSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Action  string `json:"action"`
		MAC     string `json:"mac"`
		From    string `json:"from"`
		To      string `json:"to"`
		Days    []int  `json:"days"`
		Enabled bool   `json:"enabled"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	var err error
	switch body.Action {
	case "add":
		err = a.svc.AddSchedule(Schedule{
			MAC: body.MAC, From: body.From, To: body.To, Days: body.Days, Enabled: body.Enabled,
		})
	case "remove":
		err = a.svc.RemoveSchedule(body.MAC, body.From, body.To)
	case "toggle":
		err = a.svc.ToggleSchedule(body.MAC, body.From, body.To, body.Enabled)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "action 只能是 add/remove/toggle"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "policy": a.svc.cfg.RouterCopy()})
}

// ---------------------------------------------------------------- 自动场景

func (a *API) handleScene(w http.ResponseWriter, r *http.Request) {
	if a.svc.scene == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "场景引擎还没就绪"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "scene": a.svc.scene.Snapshot()})
	case http.MethodPost:
		var body SceneConfig
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		// 这里是把整份场景配置覆盖写进去，多一个不认识的字段就说明调错了接口
		// （比如把 {"op":"add","rule":{...}} 发给 /api/scene 而不是 /api/scene/rule），
		// 静默接受等于把用户的定时规则、围栏、报时全部清零，所以直接拒。
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法的场景配置（多字段少字段都会覆盖整份配置，加删单条规则请用 /api/scene/rule）：" + err.Error()})
			return
		}
		if err := a.svc.scene.SetConfig(body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		a.svc.invalidateSnapshot()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "场景配置已保存", "scene": a.svc.scene.Snapshot()})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

// handleSceneRule 单条定时规则的新增/修改/删除，避免整份配置来回覆盖。
func (a *API) handleSceneRule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	// Enabled 用指针：没传就默认"启用"。
	// 直接嵌 SceneRule 的话，调用方漏传 enabled 会得到一条静默的废规则，
	// 面板上看着有、实际永远不生效——这种坑必须在协议层堵掉。
	var body struct {
		SceneRule
		Enabled *bool `json:"enabled"`
		Delete  bool  `json:"delete"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
		return
	}
	rule := body.SceneRule
	rule.Enabled = body.Enabled
	sc, err := a.svc.scene.UpsertRule(rule, body.Delete)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	a.svc.invalidateSnapshot()
	msg := "规则已保存"
	if body.Delete {
		msg = "规则已删除"
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg, "scene": a.svc.scene.Snapshot(), "schedules": sc.Schedules})
}

// handleSceneLoc 接收 App / 手机浏览器上报的实时坐标，顺手回报当前距离。
//
// 为什么要这个接口：Android 11 没有 shell 取"当前定位"的能力，只能读
// dumpsys 里各 provider 的缓存。App 在前台时拿一次 LocationManager 的
// 实时值推到面板上，围栏才真正准。
func (a *API) handleSceneLoc(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		f := a.svc.scene.ReadLocation()
		en, ssid := a.svc.scene.ReadWiFi()
		writeJSON(w, http.StatusOK, map[string]any{"ok": f.OK, "location": f, "wifi": map[string]any{"enabled": en, "ssid": ssid}})
		return
	}
	var body struct {
		Lat         float64 `json:"lat"`
		Lon         float64 `json:"lon"`
		Acc         float64 `json:"acc"`
		UseAsCenter bool    `json:"use_as_center"`
		Label       string  `json:"label"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
		return
	}
	if body.Lat < -90 || body.Lat > 90 || body.Lon < -180 || body.Lon > 180 || (body.Lat == 0 && body.Lon == 0) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "坐标不合法"})
		return
	}
	a.svc.scene.SetOverride(body.Lat, body.Lon, body.Acc)
	if body.UseAsCenter {
		sc := a.svc.cfg.SceneCopy()
		sc.Geo.Lat, sc.Geo.Lon = body.Lat, body.Lon
		if body.Label != "" {
			sc.Geo.Label = body.Label
		}
		if err := a.svc.scene.SetConfig(sc); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	a.svc.invalidateSnapshot()
	f := a.svc.scene.ReadLocation()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "坐标已更新", "location": f})
}

// handleSceneRun 立刻跑一轮场景判断，方便调试"为什么现在不开/不开"。
func (a *API) handleSceneRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Force    bool `json:"force"` // 强制按决策执行一次（忽略手动冷却）
		DumpOnly bool `json:"dump_only"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&body)
	if body.Force {
		sceneManualMu.Lock()
		sceneManualUntil = time.Time{}
		sceneManualMu.Unlock()
	}
	if !body.DumpOnly {
		a.svc.scene.Tick(time.Now())
	}
	a.svc.invalidateSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "scene": a.svc.scene.Snapshot()})
}

// ---------------------------------------------------------------- 省电与耗电诊断

func (a *API) handlePower(w http.ResponseWriter, r *http.Request) {
	if a.svc.power == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "性能模块还没就绪"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "power": a.svc.power.Info()})
	case http.MethodPost:
		var body PowerConfig
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
			return
		}
		if body.Profile != profilePerf && body.Profile != profileBalanced && body.Profile != profileSaver && body.Profile != profileUltra {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "档位只能是 perf / balanced / saver / ultra"})
			return
		}
		if body.AutoSaverBelow <= 0 || body.AutoSaverBelow > 100 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "自动省电阈值应在 1~100"})
			return
		}
		if body.AutoRestoreAbove <= body.AutoSaverBelow {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "恢复阈值要大于省电阈值"})
			return
		}
		a.svc.cfg.SetPower(body)
		a.svc.invalidateSnapshot()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "省电配置已保存", "power": a.svc.power.Info()})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

// handlePowerProfile 立刻切档，或恢复基线。
func (a *API) handlePowerProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Profile string `json:"profile"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
		return
	}
	if err := a.svc.power.Apply(body.Profile); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	a.svc.invalidateSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"output": fmt.Sprintf("已切到「%s」：各簇上限已按 %d%% 重设", profileName(body.Profile), cpuPercent(body.Profile)),
		"power":  a.svc.power.Info(),
	})
}

func (a *API) handlePowerRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if err := a.svc.power.Restore(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	a.svc.invalidateSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "已还原到改之前的频率上限", "power": a.svc.power.Info()})
}

func (a *API) handlePowerDrain(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1"
	rep := a.svc.power.Diagnose(force)
	items := make([]map[string]any, 0, len(rep.Items))
	for _, it := range rep.Items {
		items = append(items, map[string]any{
			"label":   it.Label,
			"uid":     it.Uid,
			"package": it.Package,
			"mah":     it.Mah,
			"share":   int(it.Share*10) / 10,
			"detail":  it.Detail,
			"kv":      kvs(it.Detail),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    rep.OK,
		"error": rep.Error,
		"drain": map[string]any{
			"at":          rep.At,
			"capacity":    rep.Capacity,
			"computed":    rep.Computed,
			"actual_low":  rep.ActualLow,
			"actual_high": rep.ActualHigh,
			"unaccounted": rep.Unaccounted,
			"on_screen":   rep.OnScreen,
			"off_screen":  rep.OffScreen,
			"doze":        rep.Doze,
			"wakefulness": rep.Wakefulness,
			"items":       items,
			"notes":       rep.Notes,
		},
	})
}

// handleWakeLock 后台防冻结（partial wakelock）：GET 看状态，POST 改配置。
func (a *API) handleWakeLock(w http.ResponseWriter, r *http.Request) {
	if a.svc.wake == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "wakelock 模块还没就绪"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "wake": a.svc.WakePayload()})
	case http.MethodPost:
		var body struct {
			Enabled  *bool   `json:"enabled"`
			Mode     *string `json:"mode"`
			Guard    *bool   `json:"guard"`
			MinLevel *int    `json:"min_level"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
			return
		}
		cur := a.svc.cfg.WakeCopy()
		if body.Enabled != nil {
			cur.Enabled = *body.Enabled
		}
		if body.Mode != nil {
			m := strings.ToLower(strings.TrimSpace(*body.Mode))
			if m != wakeModeHotspot && m != wakeModeClients && m != wakeModeAlways {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "模式只能是 hotspot / clients / always"})
				return
			}
			cur.Mode = m
		}
		if body.Guard != nil {
			cur.Guard = *body.Guard
		}
		if body.MinLevel != nil {
			if *body.MinLevel < 0 || *body.MinLevel > 60 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "保命电量应在 0~60（0 表示不限）"})
				return
			}
			cur.MinLevel = *body.MinLevel
		}
		if err := a.svc.cfg.SetWake(cur); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存失败：" + err.Error()})
			return
		}
		st := a.svc.applyWake(a.svc.cfg)
		a.svc.invalidateSnapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"output": "已保存并立即生效",
			"wake":   a.svc.WakePayload(),
			"status": st,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

// handleDev 开发者选项 / USB 调试 / 无线调试：GET 看系统实际值，POST 改开关。
func (a *API) handleDev(w http.ResponseWriter, r *http.Request) {
	if a.svc.dev == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "调试开关模块还没就绪"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dev": a.svc.DevPayload()})
	case http.MethodPost:
		var body struct {
			Enabled   *bool `json:"enabled"`
			Developer *bool `json:"developer"`
			USB       *bool `json:"usb"`
			WiFi      *bool `json:"wifi"`
			Port      *int  `json:"port"`
			Restart   bool  `json:"restart"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体不是合法 JSON"})
			return
		}
		cur := a.svc.cfg.DevCopy()
		if body.Enabled != nil {
			cur.Enabled = *body.Enabled
		}
		if body.Developer != nil {
			cur.Developer = *body.Developer
		}
		if body.USB != nil {
			cur.USB = *body.USB
		}
		if body.WiFi != nil {
			cur.Wireless = *body.WiFi
		}
		if body.Port != nil {
			if *body.Port < 0 || *body.Port > 65535 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "端口应在 0~65535（0 表示不接管）"})
				return
			}
			cur.Port = *body.Port
		}
		if err := a.svc.cfg.SetDev(cur); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存失败：" + err.Error()})
			return
		}
		output, _ := a.svc.dev.Apply(normalizeDevCfg(cur), body.Restart)
		a.svc.invalidateSnapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"output": output,
			"dev":    a.svc.DevPayload(),
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}
