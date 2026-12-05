package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

const androidShell = "/system/bin/sh"

var deniedMarkers = []string{
	"permission denial",
	"permission denied",
	"operation not permitted",
	"securityexception",
	"java.lang.security",
	"not allowed to",
	"cmd: can't find service",
	"unknown command",
	"no permission",
	"inaccessible or not found",
}

type cmdResult struct {
	Out      string
	Err      string
	Code     int
	TimedOut bool
}

func (r cmdResult) Text() string {
	joined := r.Out
	if r.Err != "" {
		joined += "\n" + r.Err
	}
	return strings.TrimSpace(joined)
}

func (r cmdResult) OK() bool {
	return r.Code == 0 && !r.TimedOut && r.Text() != ""
}

// Fail 给出对用户有意义的失败描述。
//
// 直接用 firstLine(res.Text()) 有两个坑：命令把 stderr 丢进 /dev/null 时
// 文本是空的，firstLine 会返回"无输出"——等于什么都没说；超时也只表现为
// 空文本。这里用退出码兜底，至少能对上号。
func (r cmdResult) Fail() string {
	if text := r.Text(); text != "" {
		return firstLine(text)
	}
	if r.TimedOut {
		return "命令超时"
	}
	return fmt.Sprintf("命令执行失败（退出码 %d）", r.Code)
}

func (r cmdResult) Denied() bool {
	low := strings.ToLower(r.Out + "\n" + r.Err)
	for _, marker := range deniedMarkers {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// runCmd 以 root 身份执行一条 shell 命令（进程本身就是 root）。
func runCmd(cmd string, timeout time.Duration) cmdResult {
	if _, err := os.Stat(androidShell); err != nil {
		// 非 Android 环境（本地调试 amd64 版）退回 /bin/sh
		return runVia("/bin/sh", cmd, timeout)
	}
	return runVia(androidShell, cmd, timeout)
}

func runVia(shell, cmd string, timeout time.Duration) cmdResult {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	c := exec.CommandContext(ctx, shell, "-c", cmd)
	var out, errOut strings.Builder
	c.Stdout = &out
	c.Stderr = &errOut
	// 超时真的能被超时。
	//
	// 只用 CommandContext 是不够的：它到点会 Kill 掉直接子进程，但 os/exec
	// 还得等内部那对 os.Pipe 的读 goroutine 收尾。安卓上 `sh -c` 拉起的孙进程
	// 继承了写端、自己还没退时，读端永远等不到 EOF，Run() 就卡在 Wait 上——
	// 于是"4 秒超时"变成永久阻塞，后台轮询线程整个停摆。上一版就是这样：
	// 停充后每轮都要读节点核对，某一轮卡住，充电保护在真机上停了 12 分钟没动作。
	// WaitDelay 让 Wait 到期后不再为 I/O 干等，最多再等这么久就强制收场。
	c.WaitDelay = time.Second

	err := c.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return cmdResult{Out: strings.TrimSpace(out.String()), Err: "timeout", Code: 124, TimedOut: true}
	}
	code := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			code = 127
			if errOut.Len() == 0 {
				errOut.WriteString(err.Error())
			}
		}
	}
	return cmdResult{
		Out:  strings.TrimSpace(out.String()),
		Err:  strings.TrimSpace(errOut.String()),
		Code: code,
	}
}

func runText(cmd string, timeout time.Duration) string {
	return runCmd(cmd, timeout).Out
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// shellQuote 给要拼进 sh -c 的参数加单引号。
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// decodeBody 解 JSON 请求体，空体按 {} 处理。
//
// 原来每个 POST 都是 decodeBody(r, &v)，curl 一发空 POST
// 就 EOF，接口回 400"请求体解析失败"。可 /api/hotspot/start 这类接口本来
// 一个参数都没有，空 POST 才是最自然的用法，第一下就撞墙实在没道理。
func decodeBody(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	err := json.NewDecoder(r.Body).Decode(v)
	if err == io.EOF {
		return nil
	}
	return err
}
