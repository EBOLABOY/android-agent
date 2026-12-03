package com.agent.webviewdebug;

import android.app.Activity;
import android.app.Dialog;
import android.content.res.Resources;
import android.view.View;
import android.view.ViewGroup;
import android.view.Window;
import android.webkit.WebView;

import de.robv.android.xposed.IXposedHookLoadPackage;
import de.robv.android.xposed.XC_MethodHook;
import de.robv.android.xposed.XposedBridge;
import de.robv.android.xposed.XposedHelpers;
import de.robv.android.xposed.callbacks.XC_LoadPackage;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.nio.charset.StandardCharsets;
import java.text.SimpleDateFormat;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Date;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Set;

/**
 * Lightweight declarative LSPosed module for:
 *  1. WebView DevTools debugging (default enabled for backward compatibility)
 *  2. Personal UI tweaks (hide_views by resource entry name or View class, suppress_dialogs)
 *  3. Dev debugging & reverse-engineering study (trace_methods, override_return)
 *
 * Per-app rules live inside the target app's own SELinux-native sandbox:
 *   <dataDir>/files/.ag_tweak.json
 * Trace output is written to:
 *   <dataDir>/files/.ag_trace.log (auto-rotated at 512 KB)
 */
public class WebViewDebugHook implements IXposedHookLoadPackage {

    private static final String TWEAK_FILE_NAME = ".ag_tweak.json";
    private static final String TRACE_FILE_NAME = ".ag_trace.log";
    private static final long MAX_TRACE_BYTES = 512 * 1024;
    private static final int MAX_VAL_CHARS = 160;

    // Hard safety denylist: never inject into banking, payment, or anti-cheat game apps
    private static final Set<String> DENIED_PACKAGES = new HashSet<>(Arrays.asList(
            "com.android.bankabc",
            "com.tencent.tmgp.sgame",
            "com.eg.android.AlipayGphone",
            "com.unionpay",
            "com.chinamworld.main",
            "com.icbc",
            "com.cmbchina.ccd.pluto.cmbActivity"
    ));

    private static volatile boolean sWebViewEnabled = false;
    private static final Object LOG_LOCK = new Object();

    @Override
    public void handleLoadPackage(final XC_LoadPackage.LoadPackageParam lpparam) {
        if (lpparam == null || lpparam.packageName == null) {
            return;
        }
        final String pkg = lpparam.packageName;
        if (DENIED_PACKAGES.contains(pkg)) {
            return;
        }

        final File filesDir = resolveFilesDir(lpparam);
        final File tweakFile = new File(filesDir, TWEAK_FILE_NAME);
        final File traceFile = new File(filesDir, TRACE_FILE_NAME);

        JSONObject cfg = loadConfig(tweakFile);
        boolean webviewDebug = cfg == null || cfg.optBoolean("webview_debug", true);
        if (webviewDebug) {
            installWebViewDebugHooks();
        }

        if (cfg == null) {
            return;
        }

        appendTrace(traceFile, "INFO", "loaded tweaks for " + pkg + " (proc=" + lpparam.processName + ")");

        // 1. UI Tweak: hide_views
        List<String> hideIds = new ArrayList<>();
        List<String> hideClasses = new ArrayList<>();
        JSONArray hideArr = cfg.optJSONArray("hide_views");
        if (hideArr != null) {
            for (int i = 0; i < hideArr.length(); i++) {
                String entry = hideArr.optString(i, "").trim();
                if (entry.isEmpty()) continue;
                if (entry.startsWith("id/")) {
                    hideIds.add(entry.substring(3));
                } else {
                    hideClasses.add(entry);
                }
            }
        }
        if (!hideIds.isEmpty() || !hideClasses.isEmpty()) {
            installHideViewHooks(hideIds, hideClasses, traceFile);
        }

        // 2. UI Tweak: suppress_dialogs
        Set<String> suppressDialogs = new HashSet<>();
        JSONArray dlgArr = cfg.optJSONArray("suppress_dialogs");
        if (dlgArr != null) {
            for (int i = 0; i < dlgArr.length(); i++) {
                String cls = dlgArr.optString(i, "").trim();
                if (!cls.isEmpty()) {
                    suppressDialogs.add(cls);
                }
            }
        }
        if (!suppressDialogs.isEmpty()) {
            installSuppressDialogHook(suppressDialogs, traceFile);
        }

        // 3. Dev Debug: trace_methods
        JSONArray traceArr = cfg.optJSONArray("trace_methods");
        if (traceArr != null && traceArr.length() > 0) {
            installTraceHooks(lpparam.classLoader, traceArr, traceFile);
        }

        // 4. Dev Debug / Local UI Flag: override_return
        JSONArray overrideArr = cfg.optJSONArray("override_return");
        if (overrideArr != null && overrideArr.length() > 0) {
            installOverrideReturnHooks(lpparam.classLoader, overrideArr, traceFile);
        }
    }

    private static File resolveFilesDir(XC_LoadPackage.LoadPackageParam lpparam) {
        if (lpparam.appInfo != null && lpparam.appInfo.dataDir != null && !lpparam.appInfo.dataDir.isEmpty()) {
            return new File(lpparam.appInfo.dataDir, "files");
        }
        return new File("/data/user/0/" + lpparam.packageName + "/files");
    }

    private static JSONObject loadConfig(File f) {
        if (f == null || !f.isFile() || !f.canRead()) {
            return null;
        }
        try (FileInputStream fis = new FileInputStream(f)) {
            ByteArrayOutputStream bos = new ByteArrayOutputStream();
            byte[] buf = new byte[4096];
            int n;
            int total = 0;
            while ((n = fis.read(buf)) > 0) {
                bos.write(buf, 0, n);
                total += n;
                if (total > 256 * 1024) {
                    break;
                }
            }
            String text = new String(bos.toByteArray(), StandardCharsets.UTF_8).trim();
            if (text.isEmpty()) {
                return null;
            }
            return new JSONObject(text);
        } catch (Throwable t) {
            XposedBridge.log("[AgentTweak] failed to load " + f.getAbsolutePath() + ": " + t);
            return null;
        }
    }

    private static void installWebViewDebugHooks() {
        try {
            XposedHelpers.findAndHookMethod(
                    WebView.class,
                    "setWebContentsDebuggingEnabled",
                    boolean.class,
                    new XC_MethodHook() {
                        @Override
                        protected void beforeHookedMethod(MethodHookParam param) {
                            if (param.args != null && param.args.length > 0) {
                                param.args[0] = Boolean.TRUE;
                            }
                        }
                    }
            );
            XposedBridge.hookAllConstructors(WebView.class, new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    if (!sWebViewEnabled) {
                        sWebViewEnabled = true;
                        try {
                            WebView.setWebContentsDebuggingEnabled(true);
                        } catch (Throwable ignored) {
                        }
                    }
                }
            });
            XposedBridge.log("[AgentTweak] WebView debug hooks installed");
        } catch (Throwable t) {
            XposedBridge.log(t);
        }
    }

    private static boolean shouldHideView(View v, List<String> hideIds, List<String> hideClasses) {
        if (v == null) return false;
        if (!hideClasses.isEmpty()) {
            String cls = v.getClass().getName();
            for (int i = 0; i < hideClasses.size(); i++) {
                if (cls.contains(hideClasses.get(i))) {
                    return true;
                }
            }
        }
        if (!hideIds.isEmpty()) {
            int id = v.getId();
            if (id != View.NO_ID && id != 0) {
                try {
                    Resources res = v.getResources();
                    if (res != null) {
                        String entry = res.getResourceEntryName(id);
                        if (entry != null) {
                            for (int i = 0; i < hideIds.size(); i++) {
                                if (entry.equals(hideIds.get(i))) {
                                    return true;
                                }
                            }
                        }
                    }
                } catch (Throwable ignored) {
                }
            }
        }
        return false;
    }

    private static void hideMatchingTree(View root, List<String> hideIds, List<String> hideClasses) {
        if (root == null) return;
        try {
            if (shouldHideView(root, hideIds, hideClasses)) {
                root.setVisibility(View.GONE);
                return;
            }
            if (root instanceof ViewGroup) {
                ViewGroup vg = (ViewGroup) root;
                int count = vg.getChildCount();
                for (int i = 0; i < count; i++) {
                    hideMatchingTree(vg.getChildAt(i), hideIds, hideClasses);
                }
            }
        } catch (Throwable ignored) {
        }
    }

    private static void installHideViewHooks(final List<String> hideIds, final List<String> hideClasses, final File traceFile) {
        try {
            XposedHelpers.findAndHookMethod(View.class, "setVisibility", int.class, new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    try {
                        if (param.thisObject instanceof View && param.args != null && param.args.length > 0) {
                            int vis = ((Integer) param.args[0]).intValue();
                            if (vis != View.GONE && shouldHideView((View) param.thisObject, hideIds, hideClasses)) {
                                param.args[0] = Integer.valueOf(View.GONE);
                            }
                        }
                    } catch (Throwable ignored) {
                    }
                }
            });

            XposedHelpers.findAndHookMethod(Activity.class, "onResume", new XC_MethodHook() {
                @Override
                protected void afterHookedMethod(MethodHookParam param) {
                    try {
                        if (param.thisObject instanceof Activity) {
                            Window win = ((Activity) param.thisObject).getWindow();
                            if (win != null) {
                                hideMatchingTree(win.getDecorView(), hideIds, hideClasses);
                            }
                        }
                    } catch (Throwable ignored) {
                    }
                }
            });
            appendTrace(traceFile, "INFO", "installed hide_views (ids=" + hideIds.size() + ", classes=" + hideClasses.size() + ")");
        } catch (Throwable t) {
            appendTrace(traceFile, "ERR", "hide_views hook failed: " + t);
        }
    }

    private static void installSuppressDialogHook(final Set<String> suppressDialogs, final File traceFile) {
        try {
            XposedHelpers.findAndHookMethod(Dialog.class, "show", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    try {
                        if (param.thisObject != null) {
                            String cls = param.thisObject.getClass().getName();
                            if (suppressDialogs.contains(cls)) {
                                param.setResult(null);
                                appendTrace(traceFile, "TWEAK", "suppressed dialog: " + cls);
                            }
                        }
                    } catch (Throwable ignored) {
                    }
                }
            });
            appendTrace(traceFile, "INFO", "installed suppress_dialogs (" + suppressDialogs.size() + " classes)");
        } catch (Throwable t) {
            appendTrace(traceFile, "ERR", "suppress_dialogs hook failed: " + t);
        }
    }

    private static void installTraceHooks(ClassLoader cl, JSONArray arr, final File traceFile) {
        for (int i = 0; i < arr.length(); i++) {
            String className = "";
            String methodName = "";
            boolean withStack = false;
            JSONObject obj = arr.optJSONObject(i);
            if (obj != null) {
                className = obj.optString("class", "").trim();
                methodName = obj.optString("method", "").trim();
                withStack = obj.optBoolean("stack", false);
            } else {
                String spec = arr.optString(i, "").trim();
                int hash = spec.indexOf('#');
                if (hash > 0 && hash < spec.length() - 1) {
                    className = spec.substring(0, hash).trim();
                    methodName = spec.substring(hash + 1).trim();
                }
            }
            if (className.isEmpty() || methodName.isEmpty()) continue;
            try {
                Class<?> clazz = XposedHelpers.findClassIfExists(className, cl);
                if (clazz == null) {
                    appendTrace(traceFile, "WARN", "trace class not found: " + className);
                    continue;
                }
                final String label = className + "#" + methodName;
                final boolean captureStack = withStack;
                XposedBridge.hookAllMethods(clazz, methodName, new XC_MethodHook() {
                    @Override
                    protected void beforeHookedMethod(MethodHookParam param) {
                        param.setObjectExtra("ag_t0", Long.valueOf(System.nanoTime()));
                    }

                    @Override
                    protected void afterHookedMethod(MethodHookParam param) {
                        try {
                            long durMs = 0;
                            Object t0 = param.getObjectExtra("ag_t0");
                            if (t0 instanceof Long) {
                                durMs = (System.nanoTime() - ((Long) t0).longValue()) / 1000000L;
                            }
                            StringBuilder sb = new StringBuilder();
                            sb.append(label).append("(");
                            if (param.args != null) {
                                for (int a = 0; a < param.args.length; a++) {
                                    if (a > 0) sb.append(", ");
                                    sb.append(formatVal(param.args[a]));
                                }
                            }
                            sb.append(") -> ");
                            if (param.hasThrowable()) {
                                sb.append("THROW ").append(formatVal(param.getThrowable()));
                            } else {
                                sb.append(formatVal(param.getResult()));
                            }
                            sb.append(" [").append(durMs).append("ms]");
                            if (captureStack) {
                                StackTraceElement[] st = Thread.currentThread().getStackTrace();
                                sb.append(" | stack=");
                                int emitted = 0;
                                for (int s = 0; s < st.length && emitted < 5; s++) {
                                    String cn = st[s].getClassName();
                                    if (cn.startsWith("java.lang.Thread") || cn.startsWith("de.robv.") || cn.startsWith("com.agent.webviewdebug")) {
                                        continue;
                                    }
                                    if (emitted > 0) sb.append(" <- ");
                                    sb.append(cn).append(".").append(st[s].getMethodName()).append(":").append(st[s].getLineNumber());
                                    emitted++;
                                }
                            }
                            appendTrace(traceFile, "TRACE", sb.toString());
                        } catch (Throwable ignored) {
                        }
                    }
                });
                appendTrace(traceFile, "INFO", "installed trace: " + label);
            } catch (Throwable t) {
                appendTrace(traceFile, "ERR", "trace failed for " + className + "#" + methodName + ": " + t);
            }
        }
    }

    private static void installOverrideReturnHooks(ClassLoader cl, JSONArray arr, final File traceFile) {
        for (int i = 0; i < arr.length(); i++) {
            JSONObject obj = arr.optJSONObject(i);
            if (obj == null) continue;
            String className = obj.optString("class", "").trim();
            String methodName = obj.optString("method", "").trim();
            String type = obj.optString("type", "boolean").trim().toLowerCase(Locale.US);
            if (className.isEmpty() || methodName.isEmpty()) continue;

            final Object replacement;
            if ("null".equals(type) || obj.isNull("value")) {
                replacement = null;
            } else if ("boolean".equals(type)) {
                replacement = Boolean.valueOf(obj.optBoolean("value", false));
            } else if ("int".equals(type)) {
                replacement = Integer.valueOf(obj.optInt("value", 0));
            } else if ("long".equals(type)) {
                replacement = Long.valueOf(obj.optLong("value", 0L));
            } else if ("double".equals(type)) {
                replacement = Double.valueOf(obj.optDouble("value", 0.0));
            } else if ("float".equals(type)) {
                replacement = Float.valueOf((float) obj.optDouble("value", 0.0));
            } else {
                replacement = obj.optString("value", "");
            }

            try {
                Class<?> clazz = XposedHelpers.findClassIfExists(className, cl);
                if (clazz == null) {
                    appendTrace(traceFile, "WARN", "override class not found: " + className);
                    continue;
                }
                final String label = className + "#" + methodName;
                XposedBridge.hookAllMethods(clazz, methodName, new XC_MethodHook() {
                    @Override
                    protected void afterHookedMethod(MethodHookParam param) {
                        param.setResult(replacement);
                    }
                });
                appendTrace(traceFile, "INFO", "installed override_return: " + label + " -> " + formatVal(replacement));
            } catch (Throwable t) {
                appendTrace(traceFile, "ERR", "override_return failed for " + className + "#" + methodName + ": " + t);
            }
        }
    }

    private static String formatVal(Object v) {
        if (v == null) return "null";
        String s;
        try {
            s = String.valueOf(v);
        } catch (Throwable t) {
            s = v.getClass().getName();
        }
        s = s.replace('\n', ' ').replace('\r', ' ');
        if (s.length() > MAX_VAL_CHARS) {
            return s.substring(0, MAX_VAL_CHARS) + "...";
        }
        return s;
    }

    private static void appendTrace(File traceFile, String level, String msg) {
        if (traceFile == null) return;
        synchronized (LOG_LOCK) {
            try {
                File parent = traceFile.getParentFile();
                if (parent != null && !parent.exists()) {
                    parent.mkdirs();
                }
                if (traceFile.exists() && traceFile.length() > MAX_TRACE_BYTES) {
                    File rotated = new File(traceFile.getAbsolutePath() + ".1");
                    if (rotated.exists()) {
                        rotated.delete();
                    }
                    traceFile.renameTo(rotated);
                }
                String ts = new SimpleDateFormat("yyyy-MM-dd HH:mm:ss.SSS", Locale.US).format(new Date());
                String line = ts + " [" + level + "] " + msg + "\n";
                try (FileOutputStream fos = new FileOutputStream(traceFile, true)) {
                    fos.write(line.getBytes(StandardCharsets.UTF_8));
                }
            } catch (Throwable ignored) {
            }
        }
    }
}
