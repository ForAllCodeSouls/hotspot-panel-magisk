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
	"strings"
	"sync"
	"syscall"
	"time"

	_ "time/tzdata" // 内嵌时区库：安卓 root 进程一般没有 /usr/share/zoneinfo
)

const Version = "1.19.48"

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
	fixLocalTimezone()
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
		// 预热：第一次打开面板要等 dumpsys + content query 跑完（真机 6~7 秒），
		// 前面几屏全是空的。进程刚起来本来就有几秒空窗，先自己把这份数据填上，
		// 用户点进来时快照已经热了。
		if svc.phone != nil {
			_ = svc.phone.RefreshBattery()
			svc.phone.Snapshot(cfg)
			svc.phone.ListAPN()
		}
	}()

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
	// 退出前一定还原背光：留在黑屏状态会让人以为手机坏了。
	if svc.screen != nil {
		svc.screen.RestoreOnExit()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	log.Printf("已退出")
}

// rotator 是"写到 2MB 就换一份"的日志文件。
//
// 原来只在进程启动时判一次大小：常驻几个月日志能涨到几十 MB，
// 而 /api/log 每次都要整份读进来再切，手机上就是几百毫秒的卡顿。
// 写到 2MB 当场轮转，旧文件固定只有一份（.1），磁盘占用封顶 4MB。
type rotator struct {
	mu   sync.Mutex
	path string
	max  int64
	file *os.File
	size int64
}

func (r *rotator) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		if err := r.openLocked(); err != nil {
			return 0, err
		}
	}
	if r.size > 0 && r.size+int64(len(p)) > r.max {
		_ = r.file.Close()
		_ = os.Rename(r.path, r.path+".1")
		if err := r.openLocked(); err != nil {
			return 0, err
		}
	}
	n, err := r.file.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *rotator) openLocked() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, _ := f.Stat()
	r.size = 0
	if info != nil {
		r.size = info.Size()
	}
	r.file = f
	return nil
}

func setupLog(dir string) {
	logPath := filepath.Join(dir, "hotspotd.log")
	if info, err := os.Stat(logPath); err == nil && info.Size() > 2<<20 {
		_ = os.Rename(logPath, logPath+".1")
	}
	w := &rotator{path: logPath, max: 2 << 20}
	if _, err := w.Write(nil); err != nil {
		log.SetOutput(os.Stdout)
		return
	}
	// 只写文件：service.sh 会把 stdout 也重定向到同目录，避免重复写
	log.SetOutput(w)
	log.SetFlags(log.LstdFlags)
}

// fixLocalTimezone 把 Go 的 time.Local 对齐到手机系统时区。
// 安卓 root 进程的时区来源是 persist.sys.timezone，不是 /etc/localtime，
// 不校正的话 time.Now() 会退化成 UTC：日志、「上次报时」「下次报时」
// 全部比手机状态栏慢 8 小时（真机上实测 08:35 对应 16:35）。
func fixLocalTimezone() {
	tz := strings.TrimSpace(runText("getprop persist.sys.timezone", 3*time.Second))
	if tz == "" {
		return
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		log.Printf("时区 %s 无法解析，继续用 %s：%v", tz, time.Local, err)
		return
	}
	time.Local = loc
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
