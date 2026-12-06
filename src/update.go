package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// UpdateCfg 是面板自更新。
//
// 走「给我一个 URL + 可选 sha256」，不绑死 GitHub：CI 的 artifact 要鉴权，
// 真正好用的是自己传到对象存储 / 内网 HTTP 上的那个地址。下载完先落到
// 同级目录的 hotspotd.new，校验通过才覆盖，覆盖前留 hotspotd.<旧版本>.bak，
// 这样刷坏了还能手工 cp 回来。
type UpdateCfg struct {
	URL string `json:"url"`
	SHA string `json:"sha256,omitempty"`
}

// UpdateInfo 给面板显示「当前版本 / 有没有更新」。
func (s *Service) UpdateInfo() map[string]any {
	s.cfg.mu.Lock()
	u := s.cfg.Update
	s.cfg.mu.Unlock()
	return map[string]any{
		"ok":        true,
		"version":   Version,
		"url":       u.URL,
		"sha256":    u.SHA,
		"self_path": s.selfPath(),
	}
}

func (s *Service) selfPath() string {
	if p, err := os.Executable(); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
		return p
	}
	return ""
}

// Download 拉新二进制到 <dir>/hotspotd.new，校验完返回大小与 sha。
func (s *Service) DownloadUpdate(url, wantSHA string) (int64, string, error) {
	url = strings.TrimSpace(url)
	if url == "" {
		return 0, "", fmt.Errorf("请先填下载地址")
	}
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return 0, "", fmt.Errorf("只支持 http / https 地址")
	}
	dst := s.selfPath()
	if dst == "" {
		return 0, "", fmt.Errorf("拿不到自己的路径")
	}
	tmp := dst + ".new"

	client := &http.Client{Timeout: 90 * time.Second}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("下载失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, "", fmt.Errorf("下载返回 %d", resp.StatusCode)
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return 0, "", fmt.Errorf("写临时文件失败：%v", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 200<<20))
	cerr := f.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return 0, "", fmt.Errorf("下载中断：%v", err)
	}
	if cerr != nil {
		_ = os.Remove(tmp)
		return 0, "", fmt.Errorf("落盘失败：%v", cerr)
	}
	if n < 1<<20 {
		_ = os.Remove(tmp)
		return n, "", fmt.Errorf("文件只有 %d 字节，不像是个二进制", n)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	want := strings.ToLower(strings.TrimSpace(wantSHA))
	if want != "" && want != sum {
		_ = os.Remove(tmp)
		return n, sum, fmt.Errorf("sha256 不匹配：期望 %s，实际 %s", want, sum)
	}
	return n, sum, nil
}

// ApplyUpdate 把 hotspotd.new 换成正式文件。当前进程就在这个文件上跑，
// 直接 rename 到原位在 Linux 上是允许的（inode 不变，跑着的还能继续跑），
// 所以不用先停自己；新二进制下次启动才生效。
func (s *Service) ApplyUpdate() (string, error) {
	dst := s.selfPath()
	if dst == "" {
		return "", fmt.Errorf("拿不到自己的路径")
	}
	tmp := dst + ".new"
	if st, err := os.Stat(tmp); err != nil || st.Size() < 1<<20 {
		return "", fmt.Errorf("还没下载好新版本（先点下载）")
	}
	bak := fmt.Sprintf("%s.%s.bak", dst, strings.ReplaceAll(Version, ".", ""))
	if _, err := os.Stat(dst); err == nil {
		_ = copyFile(dst, bak)
	}
	if err := os.Rename(tmp, dst); err != nil {
		// 有的文件系统不允许 rename 覆盖正在执行的文件，退化成「写内容」
		if err2 := copyFile(tmp, dst); err2 != nil {
			return "", fmt.Errorf("替换失败：%v / %v", err, err2)
		}
		_ = os.Remove(tmp)
	}
	_ = os.Chmod(dst, 0o755)
	return bak, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(dst+".tmp", dst)
}
