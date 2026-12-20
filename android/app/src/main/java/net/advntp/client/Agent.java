package net.advntp.client;

import android.content.Context;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.Network;
import android.os.Build;
import android.provider.Settings;
import android.util.Log;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.InetAddress;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;

/**
 * Runs the time engine — the same advntp-client program the Windows, Mac and
 * Linux clients use, built for Android — and talks to its control API on
 * 127.0.0.1 (protected by a random token), exactly like the desktop app does.
 *
 * The engine does registration (admin login, sealed key), the signed NTP time
 * queries (AES-256-CMAC), the check-ins the server's Dashboard shows, and key
 * rotation. Android doesn't let apps set the clock, so it only shows time.
 */
final class Agent {
    private static final String TAG = "advntp";
    private static Agent instance;

    private final Context ctx;
    private final String token;
    private Process proc;
    private String base;      // http://127.0.0.1:port
    private String dnsUsed = "";

    static synchronized Agent get(Context c) {
        if (instance == null) instance = new Agent(c.getApplicationContext());
        return instance;
    }

    private Agent(Context ctx) {
        this.ctx = ctx;
        byte[] b = new byte[24];
        new SecureRandom().nextBytes(b);
        StringBuilder sb = new StringBuilder();
        for (byte x : b) sb.append(String.format("%02x", x));
        token = sb.toString();
    }

    /** Name shown to the admin: the phone's name from Settings, else its model. */
    String deviceName() {
        String n = null;
        try {
            n = Settings.Global.getString(ctx.getContentResolver(), Settings.Global.DEVICE_NAME);
        } catch (Exception ignored) { }
        if (n == null || n.trim().isEmpty()) n = Build.MANUFACTURER + " " + Build.MODEL;
        return n.trim();
    }

    /** DNS servers of the current network (incl. a VPN), for server names. */
    private String currentDns() {
        List<String> out = new ArrayList<>();
        try {
            ConnectivityManager cm = ctx.getSystemService(ConnectivityManager.class);
            Network n = cm.getActiveNetwork();
            LinkProperties lp = n == null ? null : cm.getLinkProperties(n);
            if (lp != null) {
                for (InetAddress a : lp.getDnsServers()) {
                    String s = a.getHostAddress();
                    int pct = s.indexOf('%');
                    if (pct > 0) s = s.substring(0, pct);
                    out.add(s);
                }
            }
        } catch (Exception ignored) { }
        return String.join(",", out);
    }

    private boolean alive() {
        return proc != null && proc.isAlive() && base != null;
    }

    /** Starts the engine if needed (or again if the network's DNS changed, e.g. VPN on/off). */
    synchronized String base() throws IOException {
        String dns = currentDns();
        if (alive() && dns.equals(dnsUsed)) return base;
        stop();
        start(dns);
        return base;
    }

    private void start(String dns) throws IOException {
        File bin = new File(ctx.getApplicationInfo().nativeLibraryDir, "libadvntp.so");
        if (!bin.exists()) throw new IOException("time engine missing for this phone's processor (" + Build.SUPPORTED_ABIS[0] + ")");
        File cfg = new File(ctx.getFilesDir(), "client.json");
        ProcessBuilder pb = new ProcessBuilder(bin.getAbsolutePath(), "agent", "-config", cfg.getAbsolutePath());
        Map<String, String> env = pb.environment();
        env.put("ADVNTP_AGENT_TOKEN", token);
        env.put("HOME", ctx.getFilesDir().getAbsolutePath());
        env.put("TMPDIR", ctx.getCacheDir().getAbsolutePath());
        env.put("ADVNTP_OS", "android");
        env.put("ADVNTP_HOSTNAME", deviceName());
        if (!dns.isEmpty()) env.put("ADVNTP_DNS", dns);
        pb.redirectErrorStream(true);
        final Process p = pb.start();
        final String[] listen = new String[1];
        final CountDownLatch ready = new CountDownLatch(1);
        Thread reader = new Thread(() -> {
            try (BufferedReader r = new BufferedReader(new InputStreamReader(p.getInputStream(), StandardCharsets.UTF_8))) {
                String line;
                while ((line = r.readLine()) != null) {
                    if (line.startsWith("ADVNTP_AGENT_LISTEN ")) {
                        listen[0] = line.substring("ADVNTP_AGENT_LISTEN ".length()).trim();
                        ready.countDown();
                    } else {
                        Log.i(TAG, line);
                    }
                }
            } catch (IOException ignored) {
            } finally {
                ready.countDown();
            }
        }, "advntp-agent-log");
        reader.setDaemon(true);
        reader.start();
        try {
            ready.await(15, TimeUnit.SECONDS);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
        if (listen[0] == null) {
            p.destroy();
            throw new IOException("the time engine didn't start");
        }
        // The engine exits when its stdin closes: keep the pipe open while we run.
        proc = p;
        base = "http://" + listen[0];
        dnsUsed = dns;
    }

    synchronized void stop() {
        if (proc != null) {
            try {
                proc.getOutputStream().close();
            } catch (IOException ignored) { }
            proc.destroy();
        }
        proc = null;
        base = null;
    }

    /**
     * Calls the engine's control API. Returns the same shape the desktop app
     * gets: {"ok":true,"data":…} or {"ok":false,"error":"…"} (as JSON text).
     */
    String call(String method, String path, String body) {
        for (int attempt = 0; attempt < 2; attempt++) {
            try {
                return request(base(), method, path, body);
            } catch (IOException e) {
                if (attempt == 0) {
                    synchronized (this) { stop(); } // engine went away: start it again once
                    continue;
                }
                return err(e.getMessage() == null ? e.toString() : e.getMessage());
            }
        }
        return err("time engine not reachable");
    }

    private String request(String base, String method, String path, String body) throws IOException {
        HttpURLConnection c = (HttpURLConnection) new URL(base + path).openConnection();
        c.setConnectTimeout(3000);
        c.setReadTimeout(60000); // registration waits on the server
        c.setRequestMethod(method);
        c.setRequestProperty("X-Agent-Token", token);
        if (body != null && !body.isEmpty()) {
            c.setDoOutput(true);
            c.setRequestProperty("Content-Type", "application/json");
            try (OutputStream o = c.getOutputStream()) {
                o.write(body.getBytes(StandardCharsets.UTF_8));
            }
        }
        int code = c.getResponseCode();
        InputStream in = code < 400 ? c.getInputStream() : c.getErrorStream();
        String text = in == null ? "" : readAll(in);
        c.disconnect();
        if (code >= 200 && code < 300) {
            return "{\"ok\":true,\"data\":" + (text.trim().isEmpty() ? "null" : text) + "}";
        }
        String msg = "HTTP " + code;
        try {
            msg = new JSONObject(text).optString("error", msg);
        } catch (Exception ignored) { }
        return err(msg);
    }

    private static String readAll(InputStream in) throws IOException {
        ByteArrayOutputStream b = new ByteArrayOutputStream();
        byte[] buf = new byte[8192];
        int n;
        while ((n = in.read(buf)) > 0) b.write(buf, 0, n);
        return b.toString("UTF-8");
    }

    static String err(String msg) {
        try {
            return new JSONObject().put("ok", false).put("error", msg).toString();
        } catch (Exception e) {
            return "{\"ok\":false,\"error\":\"error\"}";
        }
    }
}
