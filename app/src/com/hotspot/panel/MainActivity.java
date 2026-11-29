package com.hotspot.panel;

import android.app.Activity;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.util.TypedValue;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * 唯一的原生界面：root 状态、服务状态、口令，以及"打开面板网页"。
 * 热点的一切管理都在内嵌的网页里，避免两套逻辑不同步。
 */
public class MainActivity extends Activity {

    private static final String BG = "#0f1319";
    private static final String CARD = "#161c26";
    private static final String LINE = "#242e3e";
    private static final String TEXT = "#e8eeff";
    private static final String MUTED = "#8b97ad";
    private static final String GREEN = "#2fe0a0";
    private static final String RED = "#ff5570";
    private static final String AMBER = "#ffc75a";

    private TextView tvRoot, tvSvc, tvAddr, tvPass, tvLog;
    private Button bStart, bStop, bRestart, bOpen;
    private final Handler ui = new Handler(Looper.getMainLooper());
    private final ExecutorService bg = Executors.newSingleThreadExecutor();
    private String cachedPass = "";

    private int dp(float v) {
        return (int) TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, v, getResources().getDisplayMetrics());
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        setContentView(buildUi());
        bg.execute(new Runnable() {
            @Override
            public void run() {
                refreshAll();
            }
        });
    }

    @Override
    protected void onResume() {
        super.onResume();
        bg.execute(new Runnable() {
            @Override
            public void run() {
                refreshSvcOnly();
            }
        });
    }

    private View buildUi() {
        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setBackgroundColor(Color.parseColor(BG));
        root.setPadding(dp(20), dp(26), dp(20), dp(26));

        TextView title = new TextView(this);
        title.setText("热点管理面板");
        title.setTextColor(Color.parseColor(TEXT));
        title.setTextSize(23);
        title.setTypeface(Typeface.DEFAULT_BOLD);
        root.addView(title, wrap());

        TextView sub = new TextView(this);
        sub.setText("root 授权即可用 · 面板网页内置在 App 里");
        sub.setTextColor(Color.parseColor(MUTED));
        sub.setTextSize(13);
        sub.setPadding(0, dp(6), 0, dp(18));
        root.addView(sub, wrap());

        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(dp(16), dp(14), dp(16), dp(14));
        GradientDrawable bgCard = new GradientDrawable();
        bgCard.setColor(Color.parseColor(CARD));
        bgCard.setCornerRadius(dp(14));
        bgCard.setStroke(dp(1), Color.parseColor(LINE));
        card.setBackground(bgCard);

        tvRoot = addRow(card, "root 权限", "检测中…");
        tvSvc = addRow(card, "面板服务", "检测中…");
        tvAddr = addRow(card, "局域网地址", "—");
        tvPass = addRow(card, "面板口令", "—");
        root.addView(card, bottom(dp(16)));

        bOpen = makeButton("打开面板网页", true);
        bOpen.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                openPanel();
            }
        });
        root.addView(bOpen, bottom(dp(10)));

        LinearLayout row1 = new LinearLayout(this);
        row1.setOrientation(LinearLayout.HORIZONTAL);
        bStart = makeButton("启动服务", false);
        bStop = makeButton("停止服务", false);
        bStart.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                action("正在以 root 启动面板…", "启动服务", new Runnable() {
                    @Override
                    public void run() {
                        String r = Svc.install(MainActivity.this);
                        if (r.startsWith("安装") || r.startsWith("解包") || r.contains("失败")) {
                            toast(r);
                        }
                        String s = Svc.start(12000);
                        toast(brief(s));
                        refreshAll();
                    }
                });
            }
        });
        bStop.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                action("正在停止面板…", "停止服务", new Runnable() {
                    @Override
                    public void run() {
                        toast(brief(Svc.stop()));
                        refreshAll();
                    }
                });
            }
        });
        row1.addView(bStart, weight());
        row1.addView(bStop, weight());
        root.addView(row1, bottom(dp(10)));

        LinearLayout row2 = new LinearLayout(this);
        row2.setOrientation(LinearLayout.HORIZONTAL);
        bRestart = makeButton("重启服务", false);
        Button bCopy = makeButton("复制口令", false);
        bRestart.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                action("正在重启面板…", "重启服务", new Runnable() {
                    @Override
                    public void run() {
                        toast(brief(Svc.restart()));
                        refreshAll();
                    }
                });
            }
        });
        bCopy.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                bg.execute(new Runnable() {
                    @Override
                    public void run() {
                        final String pass = cachedPass.isEmpty() ? Svc.password() : cachedPass;
                        ui.post(new Runnable() {
                            @Override
                            public void run() {
                                if (pass.isEmpty()) {
                                    Toast.makeText(MainActivity.this, "还没读到口令，先启动服务", Toast.LENGTH_SHORT).show();
                                    return;
                                }
                                ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
                                if (cm != null) cm.setPrimaryClip(ClipData.newPlainText("panel", pass));
                                Toast.makeText(MainActivity.this, "口令已复制", Toast.LENGTH_SHORT).show();
                            }
                        });
                    }
                });
            }
        });
        row2.addView(bRestart, weight());
        row2.addView(bCopy, weight());
        root.addView(row2, bottom(dp(10)));

        Button bLog = makeButton("查看后台日志", false);
        bLog.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                bg.execute(new Runnable() {
                    @Override
                    public void run() {
                        final String text = Svc.logTail(120);
                        ui.post(new Runnable() {
                            @Override
                            public void run() {
                                tvLog.setText(text);
                                tvLog.setVisibility(View.VISIBLE);
                            }
                        });
                    }
                });
            }
        });
        root.addView(bLog, bottom(dp(10)));

        tvLog = new TextView(this);
        tvLog.setTextColor(Color.parseColor(MUTED));
        tvLog.setTextSize(11);
        tvLog.setTypeface(Typeface.MONOSPACE);
        tvLog.setVisibility(View.GONE);
        tvLog.setPadding(dp(12), dp(12), dp(12), dp(12));
        GradientDrawable logBg = new GradientDrawable();
        logBg.setColor(Color.parseColor("#0b0f14"));
        logBg.setCornerRadius(dp(10));
        logBg.setStroke(dp(1), Color.parseColor(LINE));
        tvLog.setBackground(logBg);
        tvLog.setMaxLines(400);
        root.addView(tvLog, wrap());

        ScrollView scroll = new ScrollView(this);
        scroll.addView(root);
        return scroll;
    }

    private LinearLayout.LayoutParams wrap() {
        return new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
    }

    private LinearLayout.LayoutParams bottom(int margin) {
        LinearLayout.LayoutParams lp = wrap();
        lp.bottomMargin = margin;
        return lp;
    }

    private LinearLayout.LayoutParams weight() {
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        return lp;
    }

    private TextView addRow(LinearLayout parent, String label, String value) {
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setPadding(0, dp(5), 0, dp(5));

        TextView k = new TextView(this);
        k.setText(label);
        k.setTextColor(Color.parseColor(MUTED));
        k.setTextSize(13);
        row.addView(k, weight());

        TextView v = new TextView(this);
        v.setText(value);
        v.setTextColor(Color.parseColor(TEXT));
        v.setTextSize(13);
        v.setTypeface(Typeface.MONOSPACE);
        v.setMaxLines(2);
        row.addView(v, weight());

        parent.addView(row, wrap());
        return v;
    }

    private Button makeButton(String text, boolean primary) {
        Button b = new Button(this);
        b.setText(text);
        b.setAllCaps(false);
        b.setTextSize(15);
        if (primary) {
            b.setTextColor(Color.WHITE);
            GradientDrawable g = new GradientDrawable();
            g.setColor(Color.parseColor("#2f6bff"));
            g.setCornerRadius(dp(12));
            b.setBackground(g);
            b.setPadding(dp(8), dp(14), dp(8), dp(14));
        } else {
            b.setTextColor(Color.parseColor(TEXT));
            GradientDrawable g = new GradientDrawable();
            g.setColor(Color.parseColor(CARD));
            g.setCornerRadius(dp(12));
            g.setStroke(dp(1), Color.parseColor(LINE));
            b.setBackground(g);
            b.setPadding(dp(8), dp(13), dp(8), dp(13));
        }
        return b;
    }

    private void action(String hint, final String title, final Runnable work) {
        Toast.makeText(this, hint, Toast.LENGTH_SHORT).show();
        bg.execute(new Runnable() {
            @Override
            public void run() {
                try {
                    work.run();
                } catch (Exception e) {
                    toast(title + "失败：" + e.getMessage());
                }
            }
        });
    }

    private void openPanel() {
        bg.execute(new Runnable() {
            @Override
            public void run() {
                final String pass = cachedPass.isEmpty() ? Svc.password() : cachedPass;
                final boolean up = Svc.health();
                ui.post(new Runnable() {
                    @Override
                    public void run() {
                        if (!up) {
                            Toast.makeText(MainActivity.this, "面板还没运行，先点「启动服务」", Toast.LENGTH_SHORT).show();
                            return;
                        }
                        Intent it = new Intent(MainActivity.this, PanelWebActivity.class);
                        it.putExtra("pass", pass);
                        startActivity(it);
                    }
                });
            }
        });
    }

    private void refreshSvcOnly() {
        final boolean up = Svc.health();
        ui.post(new Runnable() {
            @Override
            public void run() {
                tvSvc.setText(up ? "运行中" : "未运行");
                tvSvc.setTextColor(Color.parseColor(up ? GREEN : MUTED));
                setEnabled(up);
            }
        });
    }

    private void refreshAll() {
        final boolean root = RootShell.available();
        final boolean up = Svc.health();
        final String pass = up ? Svc.password() : "";
        final String lan = Svc.lanUrl();
        cachedPass = pass;

        ui.post(new Runnable() {
            @Override
            public void run() {
                tvRoot.setText(root ? "已授权（uid=0）" : "未授权");
                tvRoot.setTextColor(Color.parseColor(root ? GREEN : RED));
                tvSvc.setText(up ? "运行中" : "未运行");
                tvSvc.setTextColor(Color.parseColor(up ? GREEN : MUTED));
                tvAddr.setText(lan.isEmpty() ? "先连上 WiFi / 热点" : lan);
                tvAddr.setTextColor(Color.parseColor(lan.isEmpty() ? MUTED : AMBER));
                tvPass.setText(pass.isEmpty() ? "启动服务后生成" : pass);
                tvPass.setTextColor(Color.parseColor(pass.isEmpty() ? MUTED : TEXT));
                setEnabled(up);
                if (!root) {
                    Toast.makeText(MainActivity.this, RootShell.denied(), Toast.LENGTH_LONG).show();
                }
            }
        });
    }

    private void setEnabled(boolean up) {
        if (bStop != null) bStop.setEnabled(up);
        if (bRestart != null) bRestart.setEnabled(up);
        if (bOpen != null) bOpen.setAlpha(up ? 1f : 0.5f);
    }

    private void toast(final String msg) {
        ui.post(new Runnable() {
            @Override
            public void run() {
                Toast.makeText(MainActivity.this, msg, Toast.LENGTH_LONG).show();
            }
        });
    }

    private static String brief(String s) {
        if (s == null) return "";
        return s.length() > 120 ? s.substring(0, 120) + "…" : s;
    }
}
