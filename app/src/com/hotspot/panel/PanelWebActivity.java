package com.hotspot.panel;

import android.app.Activity;
import android.os.Bundle;
import android.view.ViewGroup;
import android.webkit.CookieManager;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;

import org.json.JSONObject;

/**
 * 全屏承载 hotspotd 自带的面板网页；首次进入用口令自动登录，
 * 之后靠 cookie 保持，行为和用浏览器打开一模一样。
 */
public class PanelWebActivity extends Activity {

    private WebView web;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        final String pass = getIntent().getStringExtra("pass");

        web = new WebView(this);
        WebSettings s = web.getSettings();
        s.setJavaScriptEnabled(true);
        s.setDomStorageEnabled(true);
        s.setLoadWithOverviewMode(true);
        s.setUseWideViewPort(true);
        s.setMixedContentMode(WebSettings.MIXED_CONTENT_COMPATIBILITY_MODE);
        s.setCacheMode(WebSettings.LOAD_DEFAULT);
        CookieManager.getInstance().setAcceptCookie(true);

        web.setWebViewClient(new WebViewClient() {
            @Override
            public void onPageFinished(WebView view, String url) {
                if (pass == null || pass.isEmpty()) return;
                if (!url.startsWith(Svc.BASE)) return;
                String js = "(function(){"
                        + "var i=document.getElementById('login-input');"
                        + "if(!i) return 'skip';"
                        + "i.value=" + JSONObject.quote(pass) + ";"
                        + "i.dispatchEvent(new Event('input',{bubbles:true}));"
                        + "var b=document.getElementById('login-btn');"
                        + "if(b){b.click();return 'ok';}"
                        + "return 'nobtn';})()";
                view.evaluateJavascript(js, null);
            }
        });

        setContentView(web, new ViewGroup.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        web.loadUrl(Svc.BASE + "/");
    }

    @Override
    public void onBackPressed() {
        if (web != null && web.canGoBack()) {
            web.goBack();
            return;
        }
        super.onBackPressed();
    }

    @Override
    protected void onDestroy() {
        if (web != null) {
            web.loadUrl("about:blank");
            web.destroy();
            web = null;
        }
        super.onDestroy();
    }
}
