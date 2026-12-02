package com.wirelessdebug.service;

import android.content.Context;
import android.net.nsd.NsdManager;
import android.net.nsd.NsdServiceInfo;
import android.net.wifi.WifiManager;
import android.util.Log;

import com.wirelessdebug.WdbContext;
import com.wirelessdebug.PairState;

import java.io.File;
import java.io.FileInputStream;
import java.io.InputStream;
import java.net.DatagramPacket;
import java.net.DatagramSocket;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.security.PrivateKey;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.concurrent.ConcurrentLinkedQueue;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;

/**
 * 无 root 无线调试控制通道：app 用本地生成的已授权 ADB identity（私钥 + 官方格式证书）
 * 直连本机 Android 11+ 无线调试端口（STLS 升级 + TLS1.3），以 shell 身份执行
 * input/am/uiautomator 等命令控制手机。无需 Shizuku、无需安装任何东西。
 */
public class AdbShellController {
    private static final String TAG = "AdbShellController";
    private static final Object LOCK = new Object();

    private static volatile AdbClient adb;
    private static long lastUsedMs;
    private static long lastFailMs;
    /** 设备侧拒绝本地 identity（授权失效/被撤销），需重新配对。 */
    private static volatile boolean authRejected = false;

    public static class Result {
        public final boolean ok;
        public final String output;
        Result(boolean ok, String output) { this.ok = ok; this.output = output; }
    }

    public static boolean isConnected() {
        return adb != null;
    }

    /** 确保无线调试通道已连接；未连接时尝试建立（mDNS/扫描+握手，可能耗时数秒）。 */
    public static boolean ensureConnected() {
        synchronized (LOCK) {
            try {
                return getClient() != null;
            } catch (Throwable t) {
                Log.e(TAG, "ensureConnected failed", t);
                return false;
            }
        }
    }

    /** shell 命令输出判定：含异常/拒绝/未找到等失败特征时视为失败（部分 ROM 拒绝但仍返回 exit 0）。 */
    static boolean looksLikeError(String out) {
        if (out == null || out.isEmpty()) return false;
        String s = out.trim().toLowerCase(java.util.Locale.US);
        if (s.isEmpty()) return false;
        return s.contains("securityexception")
            || s.contains("permission denial")
            || s.contains("does not have")
            || s.contains("exception occurred")
            || s.contains("not found")
            || s.contains("unknown command")
            || s.contains("error:");
    }

    /** 空闲超时关闭连接（避免无线调试关闭后残留）。 */
    public static void maybeCloseIdle() {
        synchronized (LOCK) {
            if (adb != null && System.currentTimeMillis() - lastUsedMs > 60_000) close();
        }
    }

    /** 以 shell 身份执行命令；失败自动重连一次。 */
    public static Result exec(String cmd) {
        synchronized (LOCK) {
            try {
                AdbClient c = getClient();
                if (c == null) return new Result(false, "无线调试不可用：请开启开发者选项中的\"无线调试\"");
                String out = c.shell(cmd);
                lastUsedMs = System.currentTimeMillis();
                return new Result(!looksLikeError(out), out == null ? "" : out);
            } catch (Throwable t) {
                Log.e(TAG, "exec failed: " + cmd, t);
                writeDiag(WdbContext.get(), "EXEC_ERR[" + cmd + "] " + (t.getMessage() != null ? t.getMessage() : t.toString()));
                close();
                try {
                    AdbClient c = getClient();
                    if (c == null) return new Result(false, "无线调试连接失败：" + t.getMessage());
                    String out = c.shell(cmd);
                    lastUsedMs = System.currentTimeMillis();
                    return new Result(!looksLikeError(out), out == null ? "" : out);
                } catch (Throwable t2) {
                    close();
                    return new Result(false, t2.getMessage() != null ? t2.getMessage() : t2.toString());
                }
            }
        }
    }

    /**
     * 新连接执行单条命令（执行后立即断开）：绕开复用连接的 CLSE 未确认导致的输出错位，
     * 保证命令输出与本次命令严格对应（PiP 定位等依赖精确输出的场景必须用它）。
     */
    public static Result execFresh(String cmd) {
        synchronized (LOCK) {
            try {
                close();
                AdbClient c = getClient();
                if (c == null) return new Result(false, "无线调试不可用：请开启开发者选项中的\"无线调试\"");
                String out = c.shell(cmd);
                close();
                lastUsedMs = System.currentTimeMillis();
                return new Result(!looksLikeError(out), out == null ? "" : out);
            } catch (Throwable t) {
                close();
                return new Result(false, t.getMessage() != null ? t.getMessage() : t.toString());
            }
        }
    }

    /** 获取（或建立）连接。 */
    /** 设备侧是否拒绝过本地 identity（授权失效/被撤销）。 */
    public static boolean isAuthRejected() { return authRejected; }

    private static AdbClient getClient() throws Exception {
        if (adb != null) return adb;
        // 失败冷却：8 秒内不重复扫描/连接，快速回退
        if (lastFailMs > 0 && System.currentTimeMillis() - lastFailMs < 8_000) return null;
        Context ctx = WdbContext.get();
        if (ctx == null) return null;
        // 1) 加载本地 key + 客户端证书（PEM 直载，Android 原生解析）
        File dir = new File(ctx.getFilesDir(), AdbKeyStore.IDENTITY_DIR);
        AdbKeyStore.ensureIdentity(ctx);
        File keyFile = new File(dir, AdbKeyStore.ADB_KEY);
        File certFile = new File(dir, AdbKeyStore.ADB_CERT);
        if (!keyFile.exists() || !certFile.exists()) return null;
        PrivateKey key = AdbClient.loadKey(readText(keyFile));
        String certPem = readText(certFile);
        // 2) 快速候选：缓存端口 / 明文 5555 / mDNS / 可读的 /proc 监听端口
        List<Integer> quick = quickPorts(ctx);
        AdbClient connected = tryConnectAll(ctx, quick, key, certPem);
        if (connected != null) return connected;

        // 3) 兜底：回环临时端口段扫描。Android 16+ 第三方应用读不到 /proc/net/tcp，
        //    mDNS 也常被系统静默丢弃，此时只能靠「哪些端口真的开着」来定候选。
        List<Integer> scanned = new ArrayList<>(scanEphemeralRange(LOOP4));
        if (scanned.isEmpty() && LOOP6 != null) scanned.addAll(scanEphemeralRange(LOOP6));
        scanned.removeAll(quick);
        connected = tryConnectAll(ctx, scanned, key, certPem);
        if (connected != null) return connected;

        lastFailMs = System.currentTimeMillis();
        writeDiag(ctx, "no port connected. quick=" + quick + " scanned=" + scanned);
        return null;
    }

    /** 逐个候选端口做真实 ADB 握手（CNXN→STLS→TLS→CNXN），首个成功者即无线调试连接端口。 */
    private static AdbClient tryConnectAll(
            Context ctx, List<Integer> ports, PrivateKey key, String certPem) {
        for (int port : ports) {
            if (port <= 0) continue;
            AdbClient c = tryConnectPort(port, key, certPem);
            if (c != null) {
                adb = c;
                lastUsedMs = System.currentTimeMillis();
                cachePort(ctx, port);
                PairState.markPaired(ctx);
                Log.i(TAG, "connected via wireless adb port " + port);
                writeDiag(ctx, "connected port=" + port + " host=" + hostProbe(port));
                return c;
            }
        }
        return null;
    }

    /** 双栈连接尝试：先 IPv4 后 IPv6，连接+认证成功才返回客户端。 */
    private static AdbClient tryConnectPort(int port, PrivateKey key, String certPem) {
        for (String host : new String[]{"127.0.0.1", "::1"}) {
            AdbClient c = new AdbClient();
            c.tls = false;
            c.setClientCert(key, certPem);
            // 探测阶段必须快速失败：候选里大多是无关服务，2s 内不握手成功就换下一个
            c.connectTimeoutMs = 1200;
            c.handshakeTimeoutMs = 1500;
            try {
                if (c.connect(host, port, key)) { authRejected = false; return c; }
            } catch (Throwable t) {
                String msg = t.getMessage();
                if (msg != null && (msg.contains("not accepted") || msg.contains("not authorized")
                        || msg.contains("CERTIFICATE_UNKNOWN") || msg.contains("certificate unknown")
                        || msg.contains("auth failed") || msg.contains("SSLV3_ALERT"))) {
                    authRejected = true;
                }
                Log.d(TAG, "connect fail host=" + host + " port=" + port + ": " + msg);
            }
            try { c.close(); } catch (Throwable ignored) {}
        }
        return null;
    }

    /** 探测端口是否为无线调试 TLS 端口（明文 CNXN 回 STLS 即确认，IPv4/IPv6 双栈）。 */
    private static String hostProbe(int port) {
        for (String host : new String[]{"127.0.0.1", "::1"}) {
            try (Socket s = new Socket()) {
                s.connect(new InetSocketAddress(loopback(host), port), 500);
                s.setSoTimeout(800);
                s.getOutputStream().write(buildPacket("CNXN", 0x01000000, 256 * 1024, "device::".getBytes(StandardCharsets.UTF_8)));
                s.getOutputStream().flush();
                byte[] hdr = new byte[24];
                int off = 0;
                while (off < 24) {
                    int r = s.getInputStream().read(hdr, off, 24 - off);
                    if (r < 0) break;
                    off += r;
                }
                if (off >= 4) return new String(hdr, 0, 4, StandardCharsets.US_ASCII);
            } catch (Throwable ignored) {}
        }
        return "none";
    }

    private static byte[] buildPacket(String cmd, int arg0, int arg1, byte[] payload) {
        try {
            byte[] cbytes = cmd.getBytes(StandardCharsets.US_ASCII);
            int cmdInt = (cbytes[0] & 0xff) | ((cbytes[1] & 0xff) << 8) | ((cbytes[2] & 0xff) << 16) | ((cbytes[3] & 0xff) << 24);
            java.io.ByteArrayOutputStream b = new java.io.ByteArrayOutputStream();
            b.write(cbytes);
            putLeInt(b, arg0); putLeInt(b, arg1); putLeInt(b, payload != null ? payload.length : 0);
            putLeInt(b, 0); putLeInt(b, cmdInt ^ 0xffffffff);
            if (payload != null) b.write(payload);
            return b.toByteArray();
        } catch (Exception e) { return new byte[0]; }
    }

    private static void putLeInt(java.io.ByteArrayOutputStream b, int v) {
        b.write(v & 0xff); b.write((v >> 8) & 0xff); b.write((v >> 16) & 0xff); b.write((v >> 24) & 0xff);
    }

    private static void writeDiag(Context ctx, String content) {
        try {
            java.io.File f = new java.io.File(ctx.getFilesDir(), "adb_shell_diag.txt");
            java.io.FileOutputStream out = new java.io.FileOutputStream(f, false);
            out.write(content.getBytes(StandardCharsets.UTF_8));
            out.close();
        } catch (Throwable ignored) {}
    }

    /**
     * 快速候选端口：缓存端口 -> 明文 5555 -> mDNS -> /proc 监听端口。
     * 这几项都不做全段扫描，命中即秒连；全不命中才由调用方走 NIO 回环扫描。
     */
    private static List<Integer> quickPorts(Context ctx) {
        LinkedHashSet<Integer> set = new LinkedHashSet<>();
        // 明文 AUTH 端口（adb tcpip 5555）：部分 ROM 无线调试 TLS 端口不可用时的备用通道
        set.add(5555);
        int cached = getCachedPort(ctx);
        if (cached > 0) set.add(cached);
        // 配对扫描时顺带发现的「开着的端口」：配对成功后通常就是连接端口，可省掉一次 3 秒扫描
        for (int p : getHintPorts(ctx)) set.add(p);
        int mdns = discoverMdns(ctx);
        if (mdns > 0) set.add(mdns);
        // /proc 可读时直接拿到监听端口（含 IPv6 监听），无需扫描
        for (int p : procListenPorts()) set.add(p);
        return new ArrayList<>(set);
    }

    private static final String PREF = "adb_shell";
    private static final String PREF_PORT = "wireless_port";

    private static int getCachedPort(Context ctx) {
        try {
            return ctx.getSharedPreferences(PREF, Context.MODE_PRIVATE).getInt(PREF_PORT, 0);
        } catch (Throwable t) { return 0; }
    }

    private static final String PREF_HINTS = "wireless_port_hints";

    /** 记录一组「刚刚确认处于监听状态」的回环端口，供下一次连接优先尝试。 */
    public static void rememberPorts(int... ports) {
        Context ctx = WdbContext.get();
        if (ctx == null) return;
        StringBuilder sb = new StringBuilder();
        for (int p : ports) {
            if (p > 0) {
                if (sb.length() > 0) sb.append(',');
                sb.append(p);
            }
        }
        try {
            ctx.getSharedPreferences(PREF, Context.MODE_PRIVATE).edit()
                    .putString(PREF_HINTS, sb.toString()).apply();
        } catch (Throwable ignored) {}
    }

    private static List<Integer> getHintPorts(Context ctx) {
        List<Integer> out = new ArrayList<>();
        try {
            String raw = ctx.getSharedPreferences(PREF, Context.MODE_PRIVATE)
                    .getString(PREF_HINTS, "");
            if (raw != null) {
                for (String part : raw.split(",")) {
                    try {
                        int p = Integer.parseInt(part.trim());
                        if (p > 0) out.add(p);
                    } catch (Throwable ignored) {}
                }
            }
        } catch (Throwable ignored) {}
        return out;
    }

    private static void cachePort(Context ctx, int port) {
        try {
            ctx.getSharedPreferences(PREF, Context.MODE_PRIVATE).edit().putInt(PREF_PORT, port).apply();
        } catch (Throwable ignored) {}
    }

    private static int discoverMdns(Context ctx) {
        try {
            final AtomicInteger port = new AtomicInteger(-1);
            final CountDownLatch latch = new CountDownLatch(1);
            final NsdManager nsd = (NsdManager) ctx.getSystemService(Context.NSD_SERVICE);
            final NsdManager.DiscoveryListener l = new NsdManager.DiscoveryListener() {
                @Override public void onServiceFound(NsdServiceInfo info) {
                    int p = info.getPort();
                    Log.d(TAG, "nsd found " + info.getServiceName() + " port=" + p);
                    if (p > 0) { port.set(p); latch.countDown(); }
                    try { nsd.stopServiceDiscovery(this); } catch (Throwable ignored) {}
                }
                @Override public void onDiscoveryStarted(String t) {}
                @Override public void onServiceLost(NsdServiceInfo info) {}
                @Override public void onStartDiscoveryFailed(String t, int e) { latch.countDown(); }
                @Override public void onStopDiscoveryFailed(String t, int e) {}
                @Override public void onDiscoveryStopped(String t) {}
            };
            nsd.discoverServices("_adb-tls-connect", NsdManager.PROTOCOL_DNS_SD, l);
            latch.await(1200, TimeUnit.MILLISECONDS);
            try { nsd.stopServiceDiscovery(l); } catch (Throwable ignored) {}
            if (port.get() > 0) return port.get();
        } catch (Throwable t) {
            Log.d(TAG, "nsd failed: " + t.getMessage());
        }
        return socketMdns(ctx);
    }

    /** 自动发现本机无线调试配对端口（用户打开「使用配对码配对设备」页面后由 mDNS 通告）。 */
    public static int findPairPort(Context ctx) {
        // 端口扫描优先：Android 16+ 对应用的多播/本地网络访问有额外拦截，mDNS 记录常被静默丢弃
        //（实测「pair socket mdns failed: Poll timed out」），而配对端口只在弹窗打开期间监听。
        int scanned = scanPairPort();
        if (scanned > 0) {
            Log.d(TAG, "pair port from loopback scan: " + scanned);
            return scanned;
        }
        try {
            final AtomicInteger port = new AtomicInteger(-1);
            final CountDownLatch latch = new CountDownLatch(1);
            final NsdManager nsd = (NsdManager) ctx.getSystemService(Context.NSD_SERVICE);
            final NsdManager.DiscoveryListener l = new NsdManager.DiscoveryListener() {
                @Override public void onServiceFound(NsdServiceInfo info) {
                    int p = info.getPort();
                    if (p > 0) { port.set(p); latch.countDown(); }
                    try { nsd.stopServiceDiscovery(this); } catch (Throwable ignored) {}
                }
                @Override public void onDiscoveryStarted(String t) {}
                @Override public void onServiceLost(NsdServiceInfo info) {}
                @Override public void onStartDiscoveryFailed(String t, int e) { latch.countDown(); }
                @Override public void onStopDiscoveryFailed(String t, int e) {}
                @Override public void onDiscoveryStopped(String t) {}
            };
            nsd.discoverServices("_adb-tls-pairing", NsdManager.PROTOCOL_DNS_SD, l);
            latch.await(1500, TimeUnit.MILLISECONDS);
            try { nsd.stopServiceDiscovery(l); } catch (Throwable ignored) {}
            if (port.get() > 0) return port.get();
        } catch (Throwable t) {
            Log.d(TAG, "pair nsd failed: " + t.getMessage());
        }
        return socketMdnsPair(ctx);
    }

    /** 轻量检测无线调试是否已开启（缓存端口可连 + mDNS）。mDNS 常被系统拦掉，此时交给 ensureConnected 真握手判定。 */
    public static boolean wirelessDebugReady(Context ctx) {
        if (isConnected()) return true;
        try {
            int cached = getCachedPort(ctx);
            if (cached > 0 && canConnectLoopback(cached)) return true;
            int mdns = discoverMdns(ctx);
            if (mdns > 0) {
                cachePort(ctx, mdns);
                return true;
            }
            return false;
        } catch (Throwable t) {
            return false;
        }
    }
    /** 读取 /proc/net/tcp + /proc/net/tcp6 中所有 LISTEN(0A) 本地端口（IPv4/IPv6 全兼容，鸿蒙配对服务常仅监听 IPv6）。 */
    private static java.util.Set<Integer> procListenPorts() {
        java.util.Set<Integer> ports = new java.util.LinkedHashSet<>();
        for (String path : new String[]{"/proc/net/tcp", "/proc/net/tcp6"}) {
            try (java.io.BufferedReader br = new java.io.BufferedReader(new java.io.FileReader(path))) {
                String line;
                boolean first = true;
                while ((line = br.readLine()) != null) {
                    if (first) { first = false; continue; }
                    String[] parts = line.trim().split("\\s+");
                    if (parts.length < 4 || !"0A".equals(parts[3])) continue; // 0A = LISTEN
                    String local = parts[1];
                    int ci = local.indexOf(':');
                    if (ci < 0) continue;
                    try { ports.add(Integer.parseInt(local.substring(ci + 1), 16)); } catch (Exception ignored) {}
                }
            } catch (Throwable ignored) {}
        }
        return ports;
    }

    /** 候选端口：/proc 监听列表 + 临时端口段全量补扫（配对端口随机分配，不能提前收敛）。 */
    private static java.util.List<Integer> pairPortCandidates() {
        java.util.LinkedHashSet<Integer> candidates = new java.util.LinkedHashSet<>(procListenPorts());
        candidates.addAll(scanEphemeralRange(LOOP4));
        return new java.util.ArrayList<>(candidates);
    }

    /**
     * 回环临时端口段（配对端口由系统随机分配，落在 Linux ephemeral range 32768-60999）。
     * 用单线程 NIO 批量非阻塞 connect：28000 个探测不再需要 256 个线程，也不会因线程池调度
     * 拖到 8-10 秒（那样必然撑爆广播 10 秒上限变成 ANR）。
     */
    private static java.util.List<Integer> scanEphemeralRange(InetAddress host) {
        final int from = 32768, to = 60999, batch = 512;
        if (host == null) return new java.util.ArrayList<>();
        final java.util.List<Integer> open = new java.util.ArrayList<>();
        final long t0 = System.currentTimeMillis();
        java.nio.channels.Selector sel = null;
        try {
            sel = java.nio.channels.Selector.open();
            java.util.List<java.nio.channels.SocketChannel> pending = new java.util.ArrayList<>(batch);
            for (int port = from; port <= to; port++) {
                // Hard budget: the whole pairing flow runs inside a broadcast (10s ANR limit).
                if (System.currentTimeMillis() - t0 > 3000) {
                    Log.d(TAG, "scan ephemeral budget hit at port " + port);
                    break;
                }
                java.nio.channels.SocketChannel ch = null;
                try {
                    ch = java.nio.channels.SocketChannel.open();
                    ch.configureBlocking(false);
                    ch.connect(new java.net.InetSocketAddress(host, port));
                    pending.add(ch);
                } catch (Throwable t) {
                    closeQuietly(ch);
                    continue;
                }
                if (pending.size() >= batch) {
                    drainConnects(sel, pending, open);
                }
            }
            drainConnects(sel, pending, open);
        } catch (Throwable t) {
            Log.d(TAG, "scan ephemeral range failed: " + t.getMessage());
        } finally {
            try { if (sel != null) sel.close(); } catch (Throwable ignored) {}
        }
        java.util.Collections.sort(open);
        Log.d(TAG, "scan ephemeral " + from + "-" + to + " open=" + open.size()
                + " in " + (System.currentTimeMillis() - t0) + "ms");
        return new java.util.ArrayList<>(open);
    }

    /** 等待一批非阻塞 connect 完成，成功的端口写入 [open]，随后关闭全部通道。 */
    private static void drainConnects(
            java.nio.channels.Selector sel,
            java.util.List<java.nio.channels.SocketChannel> pending,
            java.util.List<Integer> open) {
        if (pending.isEmpty()) return;
        for (java.nio.channels.SocketChannel ch : pending) {
            try {
                ch.register(sel, java.nio.channels.SelectionKey.OP_CONNECT, ch);
            } catch (Throwable ignored) {}
        }
        int remaining = pending.size();
        // Loopback connects always finish (success or RST) — never abandon a batch early, otherwise
        // the real pairing port gets dropped with its batch. Guard only against pathological stalls.
        long deadline = System.currentTimeMillis() + 2000;
        while (remaining > 0 && System.currentTimeMillis() < deadline) {
            int n;
            try {
                n = sel.select(5);
            } catch (Throwable t) {
                break;
            }
            if (n == 0) continue;
            java.util.Iterator<java.nio.channels.SelectionKey> it = sel.selectedKeys().iterator();
            while (it.hasNext()) {
                java.nio.channels.SelectionKey key = it.next();
                it.remove();
                java.nio.channels.SocketChannel ch = (java.nio.channels.SocketChannel) key.channel();
                remaining--;
                try {
                    if (ch.finishConnect()) open.add(ch.socket().getPort());
                } catch (Throwable ignored) {}
                try { key.cancel(); } catch (Throwable ignored) {}
                closeQuietly(ch);
            }
        }
        for (java.nio.channels.SocketChannel ch : pending) {
            closeQuietly(ch);
        }
        pending.clear();
    }

    private static void closeQuietly(java.nio.channels.SocketChannel ch) {
        if (ch == null) return;
        try { ch.close(); } catch (Throwable ignored) {}
    }

    /**
     * Cached loopback addresses. Calling InetAddress.getByName("127.0.0.1") per probe serializes all
     * worker threads on the resolver lock — 28k ports x 2 hosts turned a ~1s scan into 10s+, which
     * tripped the 10s broadcast ANR limit and aborted pairing.
     */
    private static final InetAddress LOOP4 = loopback4();
    private static final InetAddress LOOP6 = loopback6();

    private static InetAddress loopback4() {
        try { return InetAddress.getByAddress(new byte[]{127, 0, 0, 1}); } catch (Throwable t) { return null; }
    }

    private static InetAddress loopback6() {
        try {
            return InetAddress.getByAddress(new byte[]{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1});
        } catch (Throwable t) { return null; }
    }

    private static InetAddress loopback(String host) {
        return "::1".equals(host) ? LOOP6 : LOOP4;
    }

    /** 回环连通性探测（IPv4 + IPv6 双栈）。未监听端口会立即 RST，但高并发下需留足 120ms。 */
    private static boolean canConnectLoopback(int port) {
        for (String host : new String[]{"127.0.0.1", "::1"}) {
            try (Socket s = new Socket()) {
                s.connect(new InetSocketAddress(loopback(host), port), 120);
                return true;
            } catch (Throwable ignored) {}
        }
        return false;
    }

    /**
     * 配对候选端口：回环上「真的开着」的端口（配对端口只在配对弹窗打开期间监听，
     * 由系统随机分配，落在 32768-60999）。这里不再用 TLS 探测做区分——Android 14+
     * 的 adbd 只接受 TLS1.3/PSK，普通 ClientHello 会被直接拒绝，探测结果不可用。
     */
    public static java.util.List<Integer> scanPairPorts() {
        java.util.List<Integer> list = pairPortCandidates();
        java.util.Collections.sort(list);
        Log.d(TAG, "scanPairPorts -> " + list);
        return list;
    }

    /** 兼容旧调用：返回第一个候选配对端口，无则 -1。 */
    public static int scanPairPort() {
        java.util.List<Integer> list = scanPairPorts();
        return list.isEmpty() ? -1 : list.get(0);
    }

    /**
     * 配对候选端口：排除已缓存的无线调试连接端口（那个端口做配对必然失败）。
     * 展开到 4 个即可——同一时刻回环上的监听端口通常只有 2-3 个。
     */
    public static int[] pairPorts(Context ctx) {
        java.util.List<Integer> all = scanPairPorts();
        int connect = getCachedPort(ctx);
        java.util.List<Integer> out = new java.util.ArrayList<>();
        for (int p : all) {
            if (p <= 0 || p == connect || p == 5555) continue;
            out.add(p);
            if (out.size() >= 4) break;
        }
        int[] arr = new int[out.size()];
        for (int i = 0; i < arr.length; i++) arr[i] = out.get(i);
        Log.d(TAG, "pairPorts -> " + out + " (connect=" + connect + ")");
        return arr;
    }

    private static int socketMdnsPair(Context ctx) {
        WifiManager wifi = (WifiManager) ctx.getApplicationContext().getSystemService(Context.WIFI_SERVICE);
        WifiManager.MulticastLock lock = null;
        try {
            if (wifi != null) {
                lock = wifi.createMulticastLock("adb-pair-mdns");
                lock.setReferenceCounted(false);
                lock.acquire();
            }
        } catch (Throwable ignored) {}
        try (DatagramSocket sock = new DatagramSocket()) {
            sock.setSoTimeout(2500);
            byte[] q = buildPairMdnsQuery();
            sock.send(new DatagramPacket(q, q.length, InetAddress.getByName("224.0.0.251"), 5353));
            long deadline = System.currentTimeMillis() + 3000;
            while (System.currentTimeMillis() < deadline) {
                byte[] buf = new byte[4096];
                DatagramPacket pkt = new DatagramPacket(buf, buf.length);
                sock.receive(pkt);
                for (String inst : parsePtr(buf, pkt.getLength())) {
                    int p = querySrvPair(sock, inst);
                    if (p > 0) return p;
                }
            }
        } catch (Throwable t) {
            Log.d(TAG, "pair socket mdns failed: " + t.getMessage());
        } finally {
            try { if (lock != null) lock.release(); } catch (Throwable ignored) {}
        }
        return -1;
    }

    private static byte[] buildPairMdnsQuery() {
        java.io.ByteArrayOutputStream b = new java.io.ByteArrayOutputStream();
        writeU16(b, 0); writeU16(b, 0);
        writeU16(b, 1); writeU16(b, 0); writeU16(b, 0); writeU16(b, 0);
        writeName(b, "_adb-tls-pairing._tcp.local");
        writeU16(b, 12); writeU16(b, 1);
        return b.toByteArray();
    }

    private static int querySrvPair(DatagramSocket sock, String instance) throws Exception {
        java.io.ByteArrayOutputStream b = new java.io.ByteArrayOutputStream();
        writeU16(b, 0); writeU16(b, 0);
        writeU16(b, 1); writeU16(b, 0); writeU16(b, 0); writeU16(b, 0);
        writeName(b, instance + "._adb-tls-pairing._tcp.local");
        writeU16(b, 33); writeU16(b, 1);
        sock.send(new DatagramPacket(b.toByteArray(), b.size(), InetAddress.getByName("224.0.0.251"), 5353));
        long deadline = System.currentTimeMillis() + 2500;
        while (System.currentTimeMillis() < deadline) {
            byte[] buf = new byte[4096];
            DatagramPacket pkt = new DatagramPacket(buf, buf.length);
            sock.receive(pkt);
            int off = 12;
            int qe = skipName(buf, off, pkt.getLength());
            if (qe < 0) continue;
            off = qe + 4;
            while (off + 10 <= pkt.getLength()) {
                int ne = skipName(buf, off, pkt.getLength());
                if (ne < 0) break;
                int type = u16(buf, ne), clazz = u16(buf, ne + 2);
                int rdlen = u16(buf, ne + 6);
                int rd = ne + 8;
                if (type == 33 && clazz == 1 && rd + rdlen <= pkt.getLength()) {
                    int port = u16(buf, rd + 2);
                    if (port > 0) return port;
                }
                off = rd + rdlen;
            }
        }
        return -1;
    }
    /** 原始 socket mDNS 查询 _adb-tls-connect PTR + SRV。 */
    private static int socketMdns(Context ctx) {
        WifiManager wifi = (WifiManager) ctx.getApplicationContext().getSystemService(Context.WIFI_SERVICE);
        WifiManager.MulticastLock lock = null;
        try {
            if (wifi != null) {
                lock = wifi.createMulticastLock("adb-mdns");
                lock.setReferenceCounted(false);
                lock.acquire();
            }
        } catch (Throwable ignored) {}
        try (DatagramSocket sock = new DatagramSocket()) {
            sock.setSoTimeout(2500);
            byte[] q = buildMdnsQuery();
            sock.send(new DatagramPacket(q, q.length, InetAddress.getByName("224.0.0.251"), 5353));
            long deadline = System.currentTimeMillis() + 3000;
            while (System.currentTimeMillis() < deadline) {
                byte[] buf = new byte[4096];
                DatagramPacket pkt = new DatagramPacket(buf, buf.length);
                sock.receive(pkt);
                for (String inst : parsePtr(buf, pkt.getLength())) {
                    int p = querySrv(sock, inst);
                    if (p > 0) return p;
                }
            }
        } catch (Throwable t) {
            Log.d(TAG, "socket mdns failed: " + t.getMessage());
        } finally {
            try { if (lock != null) lock.release(); } catch (Throwable ignored) {}
        }
        return -1;
    }

    private static byte[] buildMdnsQuery() {
        java.io.ByteArrayOutputStream b = new java.io.ByteArrayOutputStream();
        writeU16(b, 0); writeU16(b, 0);
        writeU16(b, 1); writeU16(b, 0); writeU16(b, 0); writeU16(b, 0);
        writeName(b, "_adb-tls-connect._tcp.local");
        writeU16(b, 12); writeU16(b, 1);
        return b.toByteArray();
    }

    private static int querySrv(DatagramSocket sock, String instance) throws Exception {
        java.io.ByteArrayOutputStream b = new java.io.ByteArrayOutputStream();
        writeU16(b, 0); writeU16(b, 0);
        writeU16(b, 1); writeU16(b, 0); writeU16(b, 0); writeU16(b, 0);
        writeName(b, instance + "._adb-tls-connect._tcp.local");
        writeU16(b, 33); writeU16(b, 1);
        sock.send(new DatagramPacket(b.toByteArray(), b.size(), InetAddress.getByName("224.0.0.251"), 5353));
        long deadline = System.currentTimeMillis() + 2500;
        while (System.currentTimeMillis() < deadline) {
            byte[] buf = new byte[4096];
            DatagramPacket pkt = new DatagramPacket(buf, buf.length);
            sock.receive(pkt);
            int off = 12;
            int qe = skipName(buf, off, pkt.getLength());
            if (qe < 0) continue;
            off = qe + 4;
            while (off + 10 <= pkt.getLength()) {
                int ne = skipName(buf, off, pkt.getLength());
                if (ne < 0) break;
                int type = u16(buf, ne), clazz = u16(buf, ne + 2);
                int rdlen = u16(buf, ne + 6);
                int rd = ne + 8;
                if (type == 33 && clazz == 1 && rd + rdlen <= pkt.getLength()) {
                    int port = u16(buf, rd + 2);
                    if (port > 0) return port;
                }
                off = rd + rdlen;
            }
        }
        return -1;
    }

    private static List<String> parsePtr(byte[] buf, int len) {
        List<String> out = new ArrayList<>();
        try {
            int off = 12;
            int qe = skipName(buf, off, len);
            if (qe < 0) return out;
            off = qe + 4;
            while (off + 10 <= len) {
                int ne = skipName(buf, off, len);
                if (ne < 0) return out;
                int type = u16(buf, ne), clazz = u16(buf, ne + 2);
                int rdlen = u16(buf, ne + 6);
                int rd = ne + 8;
                if (type == 12 && clazz == 1 && rd + rdlen <= len) {
                    int p = rd;
                    String inst = null;
                    if ((buf[p] & 0xc0) == 0xc0) {
                        int nameOff = ((buf[p] & 0x3f) << 8) | (buf[p + 1] & 0xff);
                        inst = readName(buf, nameOff, len);
                    } else {
                        inst = readName(buf, p, len);
                    }
                    if (inst != null) out.add(inst);
                }
                off = rd + rdlen;
            }
        } catch (Throwable ignored) {}
        return out;
    }

    private static void writeName(java.io.ByteArrayOutputStream b, String name) {
        for (String label : name.split("\\.")) {
            byte[] lb = label.getBytes(StandardCharsets.US_ASCII);
            b.write(lb.length);
            b.write(lb, 0, lb.length);
        }
        b.write(0);
    }

    private static void writeU16(java.io.ByteArrayOutputStream b, int v) {
        b.write((v >> 8) & 0xff); b.write(v & 0xff);
    }

    private static int u16(byte[] buf, int off) {
        return ((buf[off] & 0xff) << 8) | (buf[off + 1] & 0xff);
    }

    private static int skipName(byte[] buf, int off, int len) {
        int p = off;
        while (p < len) {
            int l = buf[p] & 0xff;
            if (l == 0) return p + 1;
            if ((l & 0xc0) == 0xc0) return p + 2;
            p += l + 1;
        }
        return -1;
    }

    private static String readName(byte[] buf, int off, int len) {
        StringBuilder sb = new StringBuilder();
        int p = off;
        int jumps = 0;
        while (p < len && jumps++ < 20) {
            int l = buf[p] & 0xff;
            if (l == 0) break;
            if ((l & 0xc0) == 0xc0) {
                p = ((buf[p] & 0x3f) << 8) | (buf[p + 1] & 0xff);
                continue;
            }
            if (sb.length() > 0) sb.append('.');
            sb.append(new String(buf, p + 1, l, StandardCharsets.US_ASCII));
            p += l + 1;
        }
        return sb.length() > 0 ? sb.toString() : null;
    }

    private static String readText(File f) throws Exception {
        return new String(readBytes(f), StandardCharsets.UTF_8);
    }

    private static byte[] readBytes(File f) throws Exception {
        InputStream in = new FileInputStream(f);
        byte[] buf = new byte[(int) f.length()];
        int off = 0;
        while (off < buf.length) {
            int r = in.read(buf, off, buf.length - off);
            if (r < 0) break;
            off += r;
        }
        in.close();
        return buf;
    }

    private static void close() {
        try { if (adb != null) adb.close(); } catch (Throwable ignored) {}
        adb = null;
    }
    /** 配对成功后调用：断开旧连接、清空端口缓存与失败冷却，使下一次连接重新发现新数据端口。 */
    public static void markPaired() {
        synchronized (LOCK) {
            close();
            lastFailMs = 0;
            Context ctx = WdbContext.get();
            if (ctx != null) {
                try {
                    ctx.getSharedPreferences(PREF, Context.MODE_PRIVATE).edit().remove(PREF_PORT).apply();
                } catch (Throwable ignored) {}
                PairState.markPaired(ctx);
            }
        }
    }
}











