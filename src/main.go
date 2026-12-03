package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const Version = "1.6.0"

// DataDir 由 -data 参数决定，模块 API 需要读取日志与配置路径。
var DataDir = "/data/adb/hotspot-panel"

func main() {
	dataDir := flag.String("data", "/data/adb/hotspot-panel", "配置与日志目录")
	listen := flag.String("listen", "", "覆盖监听地址，如 0.0.0.0:8080")
	mock := flag.Bool("mock", false, "mock 模式：不执行任何真实命令")
	noAuto := flag.Bool("no-auto", false, "不在启动后自动开启热点")
	flag.Parse()

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		log.Printf("创建数据目录失败：%v", err)
	}
	DataDir = *dataDir
	setupLog(*dataDir)
	fmt.Printf("hotspotd %s starting, data dir %s\n", Version, *dataDir)

	cfg := LoadConfig(filepath.Join(*dataDir, "config.json"))
	if *listen != "" {
		cfg.Listen = *listen
	}
	svc := NewService(cfg, *mock)

	if svc.col != nil {
		log.Printf("hotspotd %s 启动：uid=%d level=%s %s %s iface=%s ip=%s",
			Version, svc.col.caps.UID, svc.col.caps.Level,
			svc.col.caps.Brand, svc.col.caps.Model,
			svc.col.caps.Iface, svc.col.caps.IfaceIP)
	} else {
		log.Printf("hotspotd %s 启动：mock 模式", Version)
	}

	go func() {
		time.Sleep(2 * time.Second)
		svc.Reapply()
		if !*noAuto && cfg.AutoStart && cfg.Hotspot.SSID != "" {
			autoStartHotspot(svc)
		}
	}()

	api := NewAPI(svc, cfg)
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           api.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	go func() {
		log.Printf("面板监听 %s", cfg.Listen)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("HTTP 服务退出：%v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Printf("收到退出信号，正在关闭")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	log.Printf("已退出")
}

func setupLog(dir string) {
	logPath := filepath.Join(dir, "hotspotd.log")
	if info, err := os.Stat(logPath); err == nil && info.Size() > 2<<20 {
		_ = os.Rename(logPath, logPath+".1")
	}
	file, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.SetOutput(os.Stdout)
		return
	}
	// 只写文件：service.sh 会把 stdout 也重定向到同目录，避免重复写
	log.SetOutput(file)
	log.SetFlags(log.LstdFlags)
}

func autoStartHotspot(svc *Service) {
	snap := svc.Snapshot()
	hot, _ := snap["hotspot"].(Hotspot)
	if hot.Active != nil && *hot.Active {
		return
	}
	if _, err := svc.StartHotspot(svc.cfg.Hotspot); err != nil {
		log.Printf("自动开启热点失败：%v", err)
		return
	}
	log.Printf("已按配置自动开启热点 %s", svc.cfg.Hotspot.SSID)
}
