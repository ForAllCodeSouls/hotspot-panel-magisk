package com.hotspot.panel;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.util.concurrent.TimeUnit;

/**
 * 以 root 执行命令：所有动作都走 su，App 本身不申请任何危险权限。
 */
final class RootShell {

    static final class Result {
        final int code;
        final String out;

        Result(int code, String out) {
            this.code = code;
            this.out = out;
        }

        boolean ok() {
            return code == 0;
        }
    }

    private RootShell() {
    }

    static Result run(String cmd, long timeoutSec) {
        Process proc;
        try {
            proc = new ProcessBuilder("su", "-c", cmd).redirectErrorStream(true).start();
        } catch (Exception e) {
            return new Result(-1, "无法执行 su：" + e.getMessage());
        }

        final StringBuffer buf = new StringBuffer();
        Thread reader = new Thread(new Runnable() {
            @Override
            public void run() {
                try (BufferedReader br = new BufferedReader(new InputStreamReader(proc.getInputStream(), "UTF-8"))) {
                    String line;
                    while ((line = br.readLine()) != null) {
                        buf.append(line).append('\n');
                    }
                } catch (Exception ignored) {
                }
            }
        });
        reader.setDaemon(true);
        reader.start();

        int code;
        try {
            if (proc.waitFor(timeoutSec, TimeUnit.SECONDS)) {
                code = proc.exitValue();
            } else {
                proc.destroyForcibly();
                code = -1;
            }
        } catch (InterruptedException e) {
            proc.destroyForcibly();
            code = -1;
        }
        try {
            reader.join(2000);
        } catch (InterruptedException ignored) {
        }
        return new Result(code, buf.toString().trim());
    }

    /** 检查 root 是否可用；首次会触发 Magisk 的授权弹窗。 */
    static boolean available() {
        Result r = run("id", 60);
        return r.ok() && r.out.contains("uid=0");
    }

    static String denied() {
        return "su 被拒绝或超时：请在 Magisk / KernelSU 里给「热点管理面板」授权";
    }
}
