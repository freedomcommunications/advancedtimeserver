package net.advntp.client;

import android.app.Activity;
import android.content.Intent;
import android.net.Uri;
import android.webkit.JavascriptInterface;
import android.webkit.WebView;

import org.json.JSONObject;

import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * What the app's screens (the same HTML/JS as the desktop client) can call:
 * window.AndroidBridge, wrapped into window.ntp by android-bridge.js.
 */
final class Bridge {
    private final Activity activity;
    private final WebView web;
    private final Agent agent;
    private final ExecutorService pool = Executors.newCachedThreadPool();

    Bridge(Activity activity, WebView web) {
        this.activity = activity;
        this.web = web;
        this.agent = Agent.get(activity);
    }

    /** Async engine call; the answer comes back through window.__ntpDone(id, result). */
    @JavascriptInterface
    public void agent(final String id, final String method, final String path, final String body) {
        pool.submit(() -> {
            final String res = agent.call(method, path, body);
            activity.runOnUiThread(() ->
                    web.evaluateJavascript("window.__ntpDone(" + JSONObject.quote(id) + "," + res + ")", null));
        });
    }

    @JavascriptInterface
    public String info() {
        try {
            return new JSONObject()
                    .put("platform", "android")
                    .put("mode", "app")
                    .put("hostname", agent.deviceName())
                    .put("canInstallService", false)
                    .put("version", BuildInfo.version(activity))
                    .toString();
        } catch (Exception e) {
            return "{\"platform\":\"android\"}";
        }
    }

    /** Opens the server's admin pages in the app, pinned to the server's certificate. */
    @JavascriptInterface
    public void openAdmin(final String server, final String fingerprint) {
        activity.runOnUiThread(() -> {
            Intent i = new Intent(activity, AdminActivity.class);
            i.putExtra(AdminActivity.EXTRA_SERVER, server);
            i.putExtra(AdminActivity.EXTRA_FINGERPRINT, fingerprint);
            activity.startActivity(i);
        });
    }

    @JavascriptInterface
    public void openExternal(final String url) {
        if (url == null || !(url.startsWith("https://") || url.startsWith("http://"))) return;
        activity.runOnUiThread(() -> activity.startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(url))));
    }
}
