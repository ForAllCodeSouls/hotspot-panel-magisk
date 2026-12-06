package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// backupFiles 是整包备份的范围：只收「重装之后会心疼」的东西。
// 日志和二进制本身不收——日志几十 MB，二进制随时能从 CI 下。
var backupFiles = []string{
	"config.json",
	"traffic.json",
	"events.json",
	"phone_hist.json",
	"screen_quality.json",
}

// WriteBackup 把数据目录里的关键文件打成一个 zip 写出去。
func (s *Service) WriteBackup(w io.Writer) error {
	dir := s.cfg.PathDir()
	zw := zip.NewWriter(w)
	defer zw.Close()
	added := 0
	for _, name := range backupFiles {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			continue // 没这个文件不算错（比如从没开过流量统计）
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			continue
		}
		hdr.Name = name
		hdr.Method = zip.Deflate
		f, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			return err
		}
		added++
	}
	// 顺手写一份元信息，还原时能看出备份来自哪个版本
	meta, _ := zw.Create("BACKUP.txt")
	fmt.Fprintf(meta, "hotspotd %s\n备份时间 %s\n", Version, time.Now().Format("2006-01-02 15:04:05"))
	if added == 0 {
		return fmt.Errorf("数据目录里没有可备份的文件")
	}
	return nil
}

// RestoreBackup 解包还原。只认白名单里的文件名，且拒绝任何带路径分隔符的
// 条目——zip 里的 ../../ 是经典的越权写入手法，不值得为省两行代码冒这个险。
func (s *Service) RestoreBackup(zr *zip.Reader) ([]string, []string) {
	dir := s.cfg.PathDir()
	allowed := map[string]bool{}
	for _, n := range backupFiles {
		allowed[n] = true
	}
	var done, skipped []string
	for _, f := range zr.File {
		name := filepath.Base(f.Name)
		if !allowed[name] || name != f.Name {
			skipped = append(skipped, f.Name)
			continue
		}
		rc, err := f.Open()
		if err != nil {
			skipped = append(skipped, name+"（打不开）")
			continue
		}
		data, err := io.ReadAll(io.LimitReader(rc, 32<<20))
		rc.Close()
		if err != nil {
			skipped = append(skipped, name+"（读失败）")
			continue
		}
		target := filepath.Join(dir, name)
		if name == "config.json" {
			// 配置先校验能解析再落盘，别把面板写成一个起不来的状态
			var probe map[string]any
			if json.Unmarshal(data, &probe) != nil {
				skipped = append(skipped, "config.json（内容不是合法配置）")
				continue
			}
		}
		tmp := target + ".restore"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			skipped = append(skipped, name+"（写不进去）")
			continue
		}
		if err := os.Rename(tmp, target); err != nil {
			_ = os.Remove(tmp)
			skipped = append(skipped, name+"（替换失败）")
			continue
		}
		done = append(done, name)
	}
	return done, skipped
}
