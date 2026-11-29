package com.hotspot.panel;

import android.content.Context;
import android.os.Build;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.Inet4Address;
import java.net.InetAddress;
import java.net.NetworkInterface;
import java.net.URL;
import java.util.Collections;
import java.util.List;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * 面板服务的安装、启停与查询。真正的热点操作全在 hotspotd 里，
 * App 只负责把二进制放到位、以 root 拉起、把网页包进来。
 */
final class Svc {

    static final String DATA = "/data/adb/hotspot-panel";
    static final String BIN = DATA + "/hotspotd";
    static final int PORT = 8080;
    static final String BASE = "http://127.0.0.1:" + PORT;

    private Svc() {
    }

    static String assetForAbi() {
        String[] abis = Build.SUPPORTED_ABIS;
        for (String abi : abis) {
            if ("arm64-v8a".equals(abi)) return "hotspotd-arm64";
            if (abi.startsWith("armeabi")) return "hotspotd-armv7";
            if ("x86_64".equals(abi)) return "hotspotd-x86_64";
        }
        return null;
    }

    /** 把 assets 里的二进制复制到 cache，再用 root 放到 /data/adb，大小一致就跳过。 */
    static String install(Context ctx) {
        String asset = assetForAbi();
        if (asset == null) {
            return "这台设备的架构不在支持范围（需要 arm64-v8a / armeabi-v7a / x86_64）";
        }
        File cache = new File(ctx.getCacheDir(), asset);
        try {
            try (InputStream in = ctx.getAssets().open(asset);
                 FileOutputStream out = new FileOutputStream(cache)) {
                byte[] buf = new byte[65536];
                int n;
                while ((n = in.read(buf)) > 0) {
                    out.write(buf, 0, n);
                }
            }
        } catch (Exception e) {
            return "解包 assets 失败：" + e.getMessage();
        }

        long size = cache.length();
        RootShell.Result stat = RootShell.run("stat -c %s " + BIN + " 2>/dev/null", 8);
        if (stat.ok() && stat.out.trim().equals(String.valueOf(size))) {
            return "hotspotd 已就位（" + (size / 1048576) + "MB）";
        }

        RootShell.Result cp = RootShell.run(
                "mkdir -p " + DATA + " && cp '" + cache.getAbsolutePath() + "' " + BIN +
                        " && chmod 755 " + BIN + " && echo ok", 40);
        if (!cp.ok() || !cp.out.contains("ok")) {
            return "安装二进制失败：" + cp.out;
        }
        return "已安装 hotspotd（" + (size / 1048576) + "MB）";
    }

    static boolean health() {
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(BASE + "/api/health").openConnection();
            conn.setConnectTimeout(1200);
            conn.setReadTimeout(1500);
            return conn.getResponseCode() == 200;
        } catch (Exception e) {
            return false;
        } finally {
            if (conn != null) conn.disconnect();
        }
    }

    static String httpGet(String path) {
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(BASE + path).openConnection();
            conn.setConnectTimeout(2000);
            conn.setReadTimeout(4000);
            if (conn.getResponseCode() != 200) return "";
            ByteArrayOutputStream out = new ByteArrayOutputStream();
            try (InputStream in = conn.getInputStream()) {
                byte[] buf = new byte[4096];
                int n;
                while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
            }
            return out.toString("UTF-8");
        } catch (Exception e) {
            return "";
        } finally {
            if (conn != null) conn.disconnect();
        }
    }

    static String start(int waitMs) {
        if (health()) return "面板已经在运行";
        RootShell.Result r = RootShell.run(
                "cd " + DATA + " && setsid ./hotspotd -data " + DATA + " -listen 0.0.0.0:" + PORT +
                        " >>stdout.log 2>&1 </dev/null & echo started", 25);
        long deadline = System.currentTimeMillis() + waitMs;
        while (System.currentTimeMillis() < deadline) {
            if (health()) return "面板已启动，监听 0.0.0.0:" + PORT;
            sleep(400);
        }
        return "启动后没连上面板：" + (r.out.isEmpty() ? "检查 logcat / stdout.log" : r.out);
    }

    static String stop() {
        RootShell.run("pkill -f 'hotspotd -data' ; exit 0", 20);
        long deadline = System.currentTimeMillis() + 6000;
        while (System.currentTimeMillis() < deadline) {
            if (!health()) return "面板已停止";
            sleep(300);
        }
        return "发送停止信号后进程仍在";
    }

    static String restart() {
        RootShell.run("pkill -f 'hotspotd -data' ; exit 0", 20);
        sleep(1200);
        return start(15000);
    }

    static String password() {
        String cfg = RootShell.run("cat " + DATA + "/config.json 2>/dev/null", 10).out;
        Matcher m = Pattern.compile("\"panel_password\"\\s*:\\s*\"([^\"]+)\"").matcher(cfg);
        return m.find() ? m.group(1) : "";
    }

    static String logTail(int lines) {
        String out = RootShell.run("tail -n " + lines + " " + DATA + "/hotspotd.log 2>/dev/null", 12).out;
        return out.isEmpty() ? "（还没有日志，先把服务启动起来）" : out;
    }

    /** 局域网地址，方便用电脑浏览器打开同一个面板。 */
    static String lanUrl() {
        try {
            List<NetworkInterface> all = Collections.list(NetworkInterface.getNetworkInterfaces());
            for (NetworkInterface nif : all) {
                if (!nif.isUp() || nif.isLoopback()) continue;
                String name = nif.getName();
                if (name.startsWith("rmnet") || name.startsWith("tun") || name.startsWith("ppp")) continue;
                for (InetAddress addr : Collections.list(nif.getInetAddresses())) {
                    if (addr instanceof Inet4Address && addr.isSiteLocalAddress()) {
                        return "http://" + addr.getHostAddress() + ":" + PORT;
                    }
                }
            }
        } catch (Exception ignored) {
        }
        return "";
    }

    static void sleep(long ms) {
        try {
            Thread.sleep(ms);
        } catch (InterruptedException ignored) {
        }
    }
}
