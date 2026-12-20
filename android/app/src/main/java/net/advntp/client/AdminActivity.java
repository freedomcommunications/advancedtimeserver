package net.advntp.client;

import android.annotation.SuppressLint;
import android.app.Activity;
import android.content.Intent;
import android.graphics.Color;
import android.net.Uri;
import android.net.http.SslCertificate;
import android.net.http.SslError;
import android.os.Bundle;
import android.webkit.SslErrorHandler;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;

import java.security.MessageDigest;
import java.security.cert.X509Certificate;
import java.util.Locale;

/**
 * Admin section: the server's own admin pages (Dashboard, Clients — approve,
 * block, new keys, master keys —, Settings), after the normal admin login.
 *
 * The server uses a self-signed certificate. This view accepts it only when
 * its SHA-256 fingerprint matches the one this app trusted (pinned at
 * registration, or confirmed in "Admin only"); any other certificate is refused.
 */
public class AdminActivity extends Activity {
    static final String EXTRA_SERVER = "server";
    static final String EXTRA_FINGERPRINT = "fingerprint";

    private static final int PICK_FILE = 1;
    private WebView web;
    private ValueCallback<Uri[]> fileCallback;
    private String host;
    private String pinned;

    @SuppressLint("SetJavaScriptEnabled")
    @Override
    protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        getWindow().setStatusBarColor(Color.parseColor("#0d1117"));
        getWindow().setNavigationBarColor(Color.parseColor("#0d1117"));
        String server = getIntent().getStringExtra(EXTRA_SERVER);
        pinned = norm(getIntent().getStringExtra(EXTRA_FINGERPRINT));
        if (server == null || server.isEmpty() || pinned.isEmpty()) {
            finish();
            return;
        }
        Uri u = Uri.parse(server);
        host = u.getHost();

        web = new WebView(this);
        web.setBackgroundColor(Color.parseColor("#0d1117"));
        WebSettings s = web.getSettings();
        s.setJavaScriptEnabled(true);
        s.setDomStorageEnabled(true);
        s.setAllowFileAccess(false);
        s.setAllowContentAccess(false);
        web.setWebViewClient(new WebViewClient() {
            @Override
            public void onReceivedSslError(WebView v, SslErrorHandler h, SslError e) {
                if (matches(e)) {
                    h.proceed();     // it's our server's pinned certificate
                } else {
                    h.cancel();
                    v.loadData("<body style='background:#0d1117;color:#e6edf3;font-family:sans-serif;padding:24px'>"
                            + "<h3>Refused: wrong server certificate</h3><p>This isn't the time server this app trusts "
                            + "(its certificate fingerprint doesn't match). If the server was reinstalled, register this phone again.</p></body>",
                            "text/html", "utf-8");
                }
            }

            @Override
            public boolean shouldOverrideUrlLoading(WebView v, WebResourceRequest r) {
                Uri t = r.getUrl();
                if (host.equalsIgnoreCase(t.getHost())) return false; // stay on the server
                try {
                    startActivity(new Intent(Intent.ACTION_VIEW, t));
                } catch (Exception ignored) { }
                return true;
            }
        });
        // confirm()/alert() dialogs and the "Choose update file" picker
        web.setWebChromeClient(new WebChromeClient() {
            @Override
            public boolean onShowFileChooser(WebView v, ValueCallback<Uri[]> cb, FileChooserParams params) {
                if (fileCallback != null) fileCallback.onReceiveValue(null);
                fileCallback = cb;
                Intent i = new Intent(Intent.ACTION_GET_CONTENT);
                i.addCategory(Intent.CATEGORY_OPENABLE);
                i.setType("*/*"); // .advntp files have no standard type
                try {
                    startActivityForResult(Intent.createChooser(i, "Choose update file"), PICK_FILE);
                } catch (Exception e) {
                    fileCallback = null;
                    return false;
                }
                return true;
            }
        });
        setContentView(web);
        web.loadUrl(server.replaceAll("/+$", "") + "/admin");
    }

    private boolean matches(SslError e) {
        try {
            if (!host.equalsIgnoreCase(Uri.parse(e.getUrl()).getHost())) return false;
            SslCertificate c = e.getCertificate();
            X509Certificate x = c == null ? null : c.getX509Certificate();
            if (x == null) return false;
            byte[] d = MessageDigest.getInstance("SHA-256").digest(x.getEncoded());
            StringBuilder sb = new StringBuilder();
            for (byte b : d) sb.append(String.format("%02x", b));
            return MessageDigest.isEqual(sb.toString().getBytes(), pinned.getBytes());
        } catch (Exception ex) {
            return false;
        }
    }

    private static String norm(String fp) {
        return fp == null ? "" : fp.replace(":", "").replace(" ", "").toLowerCase(Locale.ROOT);
    }

    @Override
    protected void onActivityResult(int req, int result, Intent data) {
        super.onActivityResult(req, result, data);
        if (req == PICK_FILE && fileCallback != null) {
            Uri[] picked = null;
            if (result == RESULT_OK && data != null && data.getData() != null) picked = new Uri[]{data.getData()};
            fileCallback.onReceiveValue(picked);
            fileCallback = null;
        }
    }

    @Override
    public void onBackPressed() {
        if (web != null && web.canGoBack()) web.goBack();
        else super.onBackPressed();
    }

    @Override
    protected void onDestroy() {
        if (web != null) web.destroy();
        super.onDestroy();
    }
}
