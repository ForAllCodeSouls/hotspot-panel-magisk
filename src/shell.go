package main

import (
	"context"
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
