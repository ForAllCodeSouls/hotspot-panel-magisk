package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// handlePhoneHistory 手机状态（电量 / 温度 / 信号）分钟曲线。
func (a *API) handlePhoneHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	minutes := 720
	if v, err := strconv.Atoi(r.URL.Query().Get("minutes")); err == nil && v > 0 {
		minutes = v
	}
	if a.svc.phoneHist == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "minutes": minutes, "points": []PhonePoint{}})
		return
	}
	// 打开面板时补采一个点：手机息屏后系统会把后台进程冻住，
	// 采集循环可能几分钟不动，光靠 5 秒 ticker 曲线会缺一整段。
	a.svc.samplePhone()
	writeJSON(w, http.StatusOK, a.svc.phoneHist.History(minutes))
}

// handleUpstream 上游断网守护：GET 看状态，POST 改配置。
func (a *API) handleUpstream(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.svc.UpstreamStatus())
	case http.MethodPost:
		var body struct {
			Enabled  *bool   `json:"enabled"`
			Target   *string `json:"target"`
			Interval *int    `json:"interval"`
			Fails    *int    `json:"fails"`
			Speak    *bool   `json:"speak"`
			Notify   *bool   `json:"notify"`
			Probe    bool    `json:"probe"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		c := a.svc.upstreamCfg()
		if body.Enabled != nil {
			c.Enabled = *body.Enabled
		}
		if body.Target != nil {
			t := strings.TrimSpace(*body.Target)
			if t != "" && !validIPv4(t) && !validHostname(t) {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "探测目标得像 223.5.5.5 或 baidu.com"})
				return
			}
			c.Target = t
		}
		if body.Interval != nil {
			if *body.Interval < 15 || *body.Interval > 3600 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "间隔 15~3600 秒"})
				return
			}
			c.Interval = *body.Interval
		}
		if body.Fails != nil {
			if *body.Fails < 1 || *body.Fails > 20 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "连续失败次数 1~20"})
				return
			}
			c.Fails = *body.Fails
		}
		if body.Speak != nil {
			c.Speak = *body.Speak
		}
		if body.Notify != nil {
			c.Notify = *body.Notify
		}
		a.cfg.mu.Lock()
		a.cfg.Upstream = c
		a.cfg.mu.Unlock()
		if err := a.cfg.Save(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存失败：" + err.Error()})
			return
		}
		msg := "上游守护已保存"
		if body.Probe {
			a.svc.upstream.lastRun = time.Time{} // 清掉节流，立刻探一次
			a.svc.checkUpstream(time.Now())
			st := a.svc.UpstreamStatus()
			if st["down"] == true {
				msg = "上游守护已保存；刚探了一次：不通"
			} else {
				msg = "上游守护已保存；刚探了一次：通"
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

func validIPv4(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		if p == "" || len(p) > 3 {
			return false
		}
		n := 0
		for _, c := range p {
			if c < '0' || c > '9' {
				return false
			}
			n = n*10 + int(c-'0')
		}
		if n > 255 {
			return false
		}
	}
	return true
}

func validHostname(s string) bool {
	if len(s) < 3 || len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for _, c := range s {
		ok := c == '.' || c == '-' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !ok {
			return false
		}
	}
	return true
}

// handleAPIToken 管脚本用的 Bearer Token。
func (a *API) handleAPIToken(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		tok := a.cfg.APIToken()
		masked := ""
		if tok != "" {
			masked = tok[:4] + strings.Repeat("*", 12) + tok[len(tok)-4:]
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": tok != "", "token_masked": masked})
	case http.MethodPost:
		var body struct {
			Action string `json:"action"` // set / clear / generate
			Token  string `json:"token"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		switch strings.ToLower(body.Action) {
		case "clear", "off":
			if err := a.cfg.SetAPIToken(""); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "API Token 已关闭"})
		case "generate", "gen":
			tok := randomString(40, "abcdefghijkmnopqrstuvwxyz23456789")
			if err := a.cfg.SetAPIToken(tok); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "已生成新 Token", "token": tok})
		case "set", "":
			t := strings.TrimSpace(body.Token)
			if len(t) < 16 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Token 至少 16 个字符"})
				return
			}
			if strings.ContainsAny(t, " \t\r\n\"'") {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Token 不能含空白与引号"})
				return
			}
			if err := a.cfg.SetAPIToken(t); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "Token 已设置"})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "action 只支持 set / generate / clear"})
		}
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

// handleBackupExport 整包备份下载。
func (a *API) handleBackupExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET"})
		return
	}
	var buf bytes.Buffer
	if err := a.svc.WriteBackup(&buf); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	name := fmt.Sprintf("hotspot-backup-%s.zip", time.Now().Format("20060102-1504"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Content-Length", fmt.Sprint(buf.Len()))
	_, _ = w.Write(buf.Bytes())
}

// handleBackupImport 整包备份还原（请求体就是 zip 本身）。
func (a *API) handleBackupImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取上传内容失败"})
		return
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "不是合法的 zip 文件"})
		return
	}
	done, skipped := a.svc.RestoreBackup(zr)
	if len(done) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "备份里没有认识的文件（" + strings.Join(skipped, "、") + "）"})
		return
	}
	msg := "已还原：" + strings.Join(done, "、") + "；重启进程后生效"
	if len(skipped) > 0 {
		msg += "；跳过：" + strings.Join(skipped, "、")
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": msg, "restored": done, "skipped": skipped})
}

// handleUpdate 面板自更新：GET 看现状，POST 下载 / 应用。
func (a *API) handleUpdate(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.svc.UpdateInfo())
	case http.MethodPost:
		var body struct {
			Action string `json:"action"` // download / apply / set
			URL    string `json:"url"`
			SHA    string `json:"sha256"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
			return
		}
		switch strings.ToLower(body.Action) {
		case "set":
			a.cfg.mu.Lock()
			a.cfg.Update = UpdateCfg{URL: strings.TrimSpace(body.URL), SHA: strings.TrimSpace(body.SHA)}
			a.cfg.mu.Unlock()
			if err := a.cfg.Save(); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "下载地址已保存"})
		case "download", "":
			a.cfg.mu.Lock()
			u, sha := a.cfg.Update.URL, a.cfg.Update.SHA
			a.cfg.mu.Unlock()
			if strings.TrimSpace(body.URL) != "" {
				u, sha = body.URL, body.SHA
			}
			n, sum, err := a.svc.DownloadUpdate(u, sha)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "size": n, "sha256": sum})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": fmt.Sprintf("已下载 %s，sha256 %s…；点「应用」替换", bytesCN(n), sum[:12]), "size": n, "sha256": sum})
		case "apply":
			bak, err := a.svc.ApplyUpdate()
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "已替换为热点。原文件备份在 " + filepath.Base(bak) + "，重启进程后生效"})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "action 只支持 set / download / apply"})
		}
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
	}
}

// ---------------------------------------------------------------- 投屏手势

// handleScreenGesture 长按 / 双击。两者都能用 input 拼出来：
// 长按 = 原地 swipe 停留 700ms，双击 = 80ms 内两次 tap。
func (a *API) handleScreenGesture(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	var body struct {
		Kind string `json:"kind"` // longpress / doubletap
		X    int    `json:"x"`
		Y    int    `json:"y"`
		Ms   int    `json:"ms"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体解析失败"})
		return
	}
	if a.svc.screen == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "投屏未就绪"})
		return
	}
	// 面板上点的是"画面坐标"，长按/双击按钮用的是画面中心；
	// 万一尺寸没同步（换过画质档），夹一下再发，别为了一个越界报错白点一次。
	if w, h := a.svc.screen.Pixels(); w > 0 && h > 0 {
		if body.X < 0 {
			body.X = 0
		} else if body.X > w {
			body.X = w
		}
		if body.Y < 0 {
			body.Y = 0
		} else if body.Y > h {
			body.Y = h
		}
	}
	switch strings.ToLower(body.Kind) {
	case "longpress", "long":
		ms := body.Ms
		if ms < 400 {
			ms = 700
		}
		if ms > 3000 {
			ms = 3000
		}
		out, err := a.svc.screen.Swipe(body.X, body.Y, body.X, body.Y, ms)
		replyResult(w, strings.Replace(out, "已滑动", "已长按", 1), err)
	case "doubletap", "double":
		if _, err := a.svc.screen.Tap(body.X, body.Y); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		time.Sleep(90 * time.Millisecond)
		out, err := a.svc.screen.Tap(body.X, body.Y)
		replyResult(w, strings.Replace(out, "已点击", "已双击", 1), err)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "kind 只支持 longpress / doubletap"})
	}
}

// handleScreenSave 把当前帧存成 jpg，方便出问题时留证据。
func (a *API) handleScreenSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 POST"})
		return
	}
	if a.svc.screen == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "投屏未就绪"})
		return
	}
	data, err := a.svc.screen.Frame()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "截图失败：" + err.Error()})
		return
	}
	dir := filepath.Join(a.cfg.PathDir(), "shots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	name := time.Now().Format("20060102-150405") + ".jpg"
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	pruneShots(dir, 30) // 只留最近 30 张，别把 /data 塞满
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": "已保存 " + name, "name": name})
}

// handleScreenShots 列出已保存的截图。
func (a *API) handleScreenShots(w http.ResponseWriter, r *http.Request) {
	dir := filepath.Join(a.cfg.PathDir(), "shots")
	entries, _ := os.ReadDir(dir)
	type item struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
		At   int64  `json:"at"`
	}
	out := []item{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jpg") {
			continue
		}
		if info, err := e.Info(); err == nil {
			out = append(out, item{Name: e.Name(), Size: info.Size(), At: info.ModTime().Unix()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At > out[j].At })
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "shots": out})
}

// handleScreenShot 取一张已保存的截图（浏览器带 cookie 就是登录态）。
func (a *API) handleScreenShot(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.URL.Query().Get("name"))
	if name == "" || !strings.HasSuffix(name, ".jpg") || strings.Contains(name, "..") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "文件名不对"})
		return
	}
	path := filepath.Join(a.cfg.PathDir(), "shots", name)
	data, err := os.ReadFile(path)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "没有这张截图"})
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "max-age=604800")
	_, _ = w.Write(data)
}

func pruneShots(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	names := []string{}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jpg") {
			names = append(names, e.Name())
		}
	}
	if len(names) <= keep {
		return
	}
	sort.Strings(names) // 文件名就是时间戳，字典序即时间序
	for _, n := range names[:len(names)-keep] {
		_ = os.Remove(filepath.Join(dir, n))
	}
}

// handleSelfTest 跑一遍功能自检。
//
// GET 或 POST 都行：面板用 POST（页面上的「开始自检」），
// 命令行 / Home Assistant 用 GET 更顺手；?format=txt 直接拿到纯文本，
// 方便 curl 下来贴给我看。
//
// 这个接口一定不能有副作用：只读探测，绝不启停热点、不发消息、不亮屏。
func (a *API) handleSelfTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只支持 GET / POST"})
		return
	}
	rep := a.svc.SelfTest()
	if strings.EqualFold(r.URL.Query().Get("format"), "txt") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", `attachment; filename="selftest-`+time.Now().Format("20060102-150405")+`.txt"`)
		_, _ = w.Write([]byte(str(rep["text"])))
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
