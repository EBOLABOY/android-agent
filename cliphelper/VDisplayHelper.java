import java.io.BufferedReader;
import java.io.ByteArrayOutputStream;
import java.io.InputStreamReader;
import java.lang.reflect.Constructor;
import java.lang.reflect.Field;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.lang.reflect.Modifier;
import java.nio.Buffer;
import java.nio.ByteBuffer;

/**
 * Persistent lightweight offscreen VirtualDisplay helper for android-scaffold.
 * Spawned on-demand via `app_process64 /system/bin VDisplayHelper` and controlled over JSONL stdin/stdout.
 *
 * The helper is compiled with plain `javac --release 8` (no android.jar on the build host), so every
 * Android framework API is reached through reflection. It stays a single self-contained class.
 *
 * Commands:
 *   {"cmd":"create","w":720,"h":1600,"dpi":300}
 *       -> {"ok":true,"display_id":N,"w":720,"h":1600,"dpi":300}
 *   {"cmd":"ping"}
 *       -> {"ok":true,"display_id":N,"w":W,"h":H,"dpi":D}
 *   {"cmd":"capture","quality":78}                (quality optional, default 78, clamped 1..100)
 *       -> {"ok":true,"display_id":N,"w":W,"h":H,"quality":Q,"bytes":LEN,"blank":false,"jpeg_b64":"..."}
 *       The latest ImageReader frame is converted to a Bitmap in memory, JPEG compressed and base64
 *       encoded; no raw RGBA frame is ever written to disk. The last frame is cached as a Bitmap so
 *       repeated captures of a static virtual display still succeed.
 *       `blank` is computed from a 32x32 RGBA grid before JPEG compression (same R+G+B <= 6
 *       criterion as the Go protected-screen detector), so Go can trust it without decoding.
 *   {"cmd":"input","action":"tap","x":X,"y":Y [,"duration_ms":H] [,"display_id":N]}
 *   {"cmd":"input","action":"swipe","x1":X1,"y1":Y1,"x2":X2,"y2":Y2 [,"duration_ms":D] [,"display_id":N]}
 *   {"cmd":"input","action":"key","keycode":"KEYCODE_BACK"|4 [,"display_id":N]}
 *       -> {"ok":true,"injected":true,"action":"tap|swipe|key","display_id":N,...}
 *       Events are constructed with MotionEvent/KeyEvent, tagged with the target display id and
 *       injected through InputManager.injectInputEvent (reflection, WAIT_FOR_FINISH) inside this
 *       persistent process, so there is no per-tap `cmd input` fork. display_id defaults to the
 *       active virtual display; an explicit display_id may be supplied. Failure returns
 *       {"ok":false,"error":"..."} with a clear message so the Go backend can fall back to
 *       `/system/bin/cmd input -d`.
 *   {"cmd":"destroy"}
 *       -> {"ok":true} then exits.
 */
public class VDisplayHelper {
    private static final int DEFAULT_JPEG_QUALITY = 78;
    private static final int BLACK_GRID_SIZE = 32;
    private static final int BLACK_MAX_RGB_SUM = 6;

    // InputManager.INJECT_INPUT_EVENT_MODE_WAIT_FOR_FINISH
    private static final int INJECT_MODE_WAIT_FOR_FINISH = 2;
    // InputDevice.SOURCE_TOUCHSCREEN / SOURCE_KEYBOARD
    private static final int SOURCE_TOUCHSCREEN = 0x00001002;
    private static final int SOURCE_KEYBOARD = 0x00000101;
    // MotionEvent actions
    private static final int ACTION_DOWN = 0;
    private static final int ACTION_UP = 1;
    private static final int ACTION_MOVE = 2;
    // KeyEvent actions
    private static final int KEY_ACTION_DOWN = 0;
    private static final int KEY_ACTION_UP = 1;

    private static Object sVirtualDisplay;
    private static Object sImageReader;
    private static int sDisplayId = -1;
    private static int sWidth = 0;
    private static int sHeight = 0;
    private static int sDpi = 0;

    // Last rendered frame, kept as an in-memory Bitmap so a static virtual display can be captured
    // repeatedly and re-encoded at a different quality without touching the filesystem.
    private static Object sLastBitmap;
    private static int sLastBitmapW = 0;
    private static int sLastBitmapH = 0;
    private static boolean sLastBlank = false;

    // Lazily resolved InputManager / injectInputEvent reflection handles, shared by all requests.
    private static Object sInputManager;
    private static Method sInjectMethod;
    private static String sInputInitError;

    // Lazily resolved SystemClock.uptimeMillis().
    private static Method sUptimeMethod;
    private static boolean sUptimeUnavailable;

    private static final char[] B64_ALPHABET =
            "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/".toCharArray();

    public static void main(String[] args) {
        try {
            Class<?> looperCls = Class.forName("android.os.Looper");
            looperCls.getMethod("prepareMainLooper").invoke(null);
        } catch (Throwable ignored) {
        }

        try (BufferedReader br = new BufferedReader(new InputStreamReader(System.in, "UTF-8"))) {
            String line;
            while ((line = br.readLine()) != null) {
                line = line.trim();
                if (line.isEmpty()) continue;
                String cmd = extractJsonString(line, "cmd");
                if ("create".equals(cmd)) {
                    int w = extractJsonInt(line, "w", 720);
                    int h = extractJsonInt(line, "h", 1600);
                    int dpi = extractJsonInt(line, "dpi", 320);
                    handleCreate(w, h, dpi);
                } else if ("capture".equals(cmd)) {
                    handleCapture(line);
                } else if ("input".equals(cmd)) {
                    handleInput(line);
                } else if ("destroy".equals(cmd)) {
                    cleanup();
                    emit("{\"ok\":true}");
                    break;
                } else if ("ping".equals(cmd)) {
                    emit("{\"ok\":true,\"display_id\":" + sDisplayId + ",\"w\":" + sWidth + ",\"h\":" + sHeight + ",\"dpi\":" + sDpi + "}");
                } else {
                    emitError("unknown cmd: " + cmd);
                }
            }
        } catch (Throwable t) {
            emitError("helper loop error: " + t);
        } finally {
            cleanup();
        }
    }

    private static void handleCreate(int w, int h, int dpi) {
        cleanup();
        if (w < 320) w = 320;
        if (w > 2160) w = 2160;
        if (h < 480) h = 480;
        if (h > 3840) h = 3840;
        if (dpi < 120) dpi = 120;
        if (dpi > 640) dpi = 640;

        try {
            Class<?> irCls = Class.forName("android.media.ImageReader");
            Object ir = irCls.getMethod("newInstance", int.class, int.class, int.class, int.class)
                    .invoke(null, w, h, 1 /* RGBA_8888 */, 2);
            Object surface = irCls.getMethod("getSurface").invoke(ir);

            // PUBLIC(1) | OWN_CONTENT_ONLY(8) | SUPPORTS_TOUCH(64) | DESTROY_CONTENT_ON_REMOVAL(256)
            // | TRUSTED(1024) | OWN_DISPLAY_GROUP(2048) | ALWAYS_UNLOCKED(4096) | TOUCH_FEEDBACK_DISABLED(8192)
            int fullFlags = (1 << 0) | (1 << 3) | (1 << 6) | (1 << 8) | (1 << 10) | (1 << 11) | (1 << 12) | (1 << 13);
            // Fallback without OWN_DISPLAY_GROUP if OEM rejects it
            int fallbackFlags = (1 << 0) | (1 << 3) | (1 << 6) | (1 << 8) | (1 << 10) | (1 << 12) | (1 << 13);

            Object vd = null;
            Throwable lastErr = null;
            for (int flags : new int[]{fullFlags, fallbackFlags}) {
                try {
                    vd = createVirtualDisplayWithFlags(w, h, dpi, surface, flags);
                    if (vd != null) break;
                } catch (Throwable t) {
                    lastErr = t;
                }
            }
            if (vd == null) {
                try {
                    irCls.getMethod("close").invoke(ir);
                } catch (Throwable ignored) {
                }
                emitError("createVirtualDisplay failed: " + (lastErr != null ? unwrap(lastErr) : "null"));
                return;
            }

            Object disp = vd.getClass().getMethod("getDisplay").invoke(vd);
            int dispId = ((Integer) disp.getClass().getMethod("getDisplayId").invoke(disp)).intValue();

            sVirtualDisplay = vd;
            sImageReader = ir;
            sDisplayId = dispId;
            sWidth = w;
            sHeight = h;
            sDpi = dpi;

            emit("{\"ok\":true,\"display_id\":" + dispId + ",\"w\":" + w + ",\"h\":" + h + ",\"dpi\":" + dpi + "}");
        } catch (Throwable t) {
            cleanup();
            emitError("create failed: " + unwrap(t));
        }
    }

    private static Object createVirtualDisplayWithFlags(int w, int h, int dpi, Object surface, int flags) throws Exception {
        Class<?> vdcBuilderCls = Class.forName("android.hardware.display.VirtualDisplayConfig$Builder");
        Object builder = vdcBuilderCls.getConstructor(String.class, int.class, int.class, int.class)
                .newInstance("ag_vdisplay", w, h, dpi);
        vdcBuilderCls.getMethod("setSurface", Class.forName("android.view.Surface")).invoke(builder, surface);
        vdcBuilderCls.getMethod("setFlags", int.class).invoke(builder, flags);
        Object vdc = vdcBuilderCls.getMethod("build").invoke(builder);

        Class<?> dmgCls = Class.forName("android.hardware.display.DisplayManagerGlobal");
        Object dmg = dmgCls.getMethod("getInstance").invoke(null);

        Class<?> atCls = Class.forName("android.app.ActivityThread");
        Object at = atCls.getMethod("currentActivityThread").invoke(null);
        if (at == null) {
            at = atCls.getMethod("systemMain").invoke(null);
        }
        Object sysCtx = atCls.getMethod("getSystemContext").invoke(at);

        Class<?> ctxCls = Class.forName("android.content.Context");
        Class<?> vdcCls = Class.forName("android.hardware.display.VirtualDisplayConfig");
        Method createM = null;
        for (Method m : dmgCls.getDeclaredMethods()) {
            if ("createVirtualDisplay".equals(m.getName())) {
                Class<?>[] pts = m.getParameterTypes();
                if ((pts.length == 5 || pts.length == 6) && pts[0] == ctxCls && pts[2] == vdcCls) {
                    createM = m;
                    break;
                }
            }
        }
        if (createM == null) {
            throw new RuntimeException("DisplayManagerGlobal.createVirtualDisplay overload not found");
        }
        createM.setAccessible(true);
        if (createM.getParameterTypes().length == 5) {
            return createM.invoke(dmg, sysCtx, null, vdc, null, null);
        }
        return createM.invoke(dmg, sysCtx, null, vdc, null, null, null);
    }

    // ---------------------------------------------------------------------------------------------
    // capture: ImageReader RGBA frame -> in-memory Bitmap -> JPEG -> base64 JSON (no raw file I/O)
    // ---------------------------------------------------------------------------------------------

    private static void handleCapture(String line) {
        if (sImageReader == null || sDisplayId <= 0) {
            emitError("virtual display not active");
            return;
        }
        int quality = extractJsonInt(line, "quality", DEFAULT_JPEG_QUALITY);
        if (quality < 1) quality = 1;
        if (quality > 100) quality = 100;

        try {
            Object img = null;
            try {
                img = Class.forName("android.media.ImageReader").getMethod("acquireLatestImage").invoke(sImageReader);
            } catch (InvocationTargetException ite) {
                throw new RuntimeException(unwrap(ite));
            }
            if (img != null) {
                try {
                    // Use the public android.media.Image / Image.Plane base classes for
                    // reflection: the concrete ImageReader implementation classes are private
                    // and calling their public overrides directly can fail access checks.
                    Class<?> imageCls = Class.forName("android.media.Image");
                    Class<?> planeCls = Class.forName("android.media.Image$Plane");
                    int w = ((Integer) imageCls.getMethod("getWidth").invoke(img)).intValue();
                    int h = ((Integer) imageCls.getMethod("getHeight").invoke(img)).intValue();
                    if (w <= 0 || h <= 0) {
                        throw new RuntimeException("invalid frame size " + w + "x" + h);
                    }
                    Object[] planes = (Object[]) imageCls.getMethod("getPlanes").invoke(img);
                    if (planes == null || planes.length == 0 || planes[0] == null) {
                        throw new RuntimeException("Image has no planes");
                    }
                    Object plane0 = planes[0];
                    int rowStride = ((Integer) planeCls.getMethod("getRowStride").invoke(plane0)).intValue();
                    int pixelStride = ((Integer) planeCls.getMethod("getPixelStride").invoke(plane0)).intValue();
                    ByteBuffer bb = (ByteBuffer) planeCls.getMethod("getBuffer").invoke(plane0);

                    ByteBuffer packed = readPackedRgba(bb, w, h, rowStride, pixelStride);
                    boolean blank = isBlankRgba(packed, w, h);
                    Object bmp = createBitmap(w, h);
                    try {
                        copyPixelsToBitmap(bmp, packed);
                    } catch (Throwable t) {
                        recycleBitmapObject(bmp);
                        throw t;
                    }
                    // Only replace the cached frame once the new bitmap is fully populated.
                    if (sLastBitmap != null) {
                        recycleBitmapObject(sLastBitmap);
                    }
                    sLastBitmap = bmp;
                    sLastBitmapW = w;
                    sLastBitmapH = h;
                    sLastBlank = blank;
                    sWidth = w;
                    sHeight = h;
                } finally {
                    try {
                        Class.forName("android.media.Image").getMethod("close").invoke(img);
                    } catch (Throwable ignored) {
                    }
                }
            }

            if (sLastBitmap == null) {
                emitError("no frame rendered yet on virtual display " + sDisplayId);
                return;
            }

            byte[] jpeg = encodeJpeg(sLastBitmap, quality);
            if (jpeg == null || jpeg.length == 0) {
                emitError("jpeg encode produced no data");
                return;
            }
            String b64 = base64Encode(jpeg);
            StringBuilder sb = new StringBuilder(b64.length() + 160);
            sb.append("{\"ok\":true,\"display_id\":").append(sDisplayId)
                    .append(",\"w\":").append(sLastBitmapW)
                    .append(",\"h\":").append(sLastBitmapH)
                    .append(",\"quality\":").append(quality)
                    .append(",\"bytes\":").append(jpeg.length)
                    .append(",\"blank\":").append(sLastBlank)
                    .append(",\"jpeg_b64\":\"").append(b64).append("\"}");
            emit(sb.toString());
        } catch (Throwable t) {
            emitError("capture failed: " + unwrap(t));
        }
    }

    /**
     * Copies the RGBA_8888 Image plane into a tightly packed direct ByteBuffer (w*h*4 bytes) that
     * Bitmap.copyPixelsFromBuffer can consume without any intermediate heap byte[] of frame size.
     */
    private static ByteBuffer readPackedRgba(ByteBuffer src, int w, int h, int rowStride, int pixelStride) {
        ByteBuffer dst = ByteBuffer.allocateDirect(w * h * 4);
        if (pixelStride == 4 && rowStride == w * 4) {
            src.rewind();
            int need = w * h * 4;
            if (src.remaining() >= need) {
                byte[] chunk = new byte[Math.min(need, 64 * 1024)];
                int left = need;
                while (left > 0) {
                    int n = Math.min(chunk.length, left);
                    src.get(chunk, 0, n);
                    dst.put(chunk, 0, n);
                    left -= n;
                }
                dst.rewind();
                return dst;
            }
        }
        // Slow path: row padding and/or interleaved pixel stride.
        byte[] rowBuf = new byte[rowStride];
        src.rewind();
        for (int y = 0; y < h; y++) {
            int avail = Math.min(rowStride, src.remaining());
            if (avail > 0) {
                src.get(rowBuf, 0, avail);
            }
            if (pixelStride == 4) {
                dst.put(rowBuf, 0, Math.min(w * 4, avail));
            } else {
                for (int x = 0; x < w; x++) {
                    int si = x * pixelStride;
                    if (si + 3 < avail) {
                        dst.put(rowBuf, si, 4);
                    } else {
                        dst.putInt(0);
                    }
                }
            }
        }
        dst.rewind();
        return dst;
    }

    /**
     * 32x32 inclusive grid over the tightly packed RGBA frame. A frame is blank only when
     * every sampled pixel has R+G+B <= 6. This mirrors imgutil.DetectProtectedScreenImage
     * and runs before JPEG encoding so Go can skip decoding/processing without losing the
     * FLAG_SECURE/all-black signal.
     */
    private static boolean isBlankRgba(ByteBuffer packed, int w, int h) {
        if (packed == null || w <= 0 || h <= 0) return false;
        int limit = packed.limit();
        for (int row = 0; row < BLACK_GRID_SIZE; row++) {
            int y = h > 1 ? row * (h - 1) / (BLACK_GRID_SIZE - 1) : 0;
            for (int col = 0; col < BLACK_GRID_SIZE; col++) {
                int x = w > 1 ? col * (w - 1) / (BLACK_GRID_SIZE - 1) : 0;
                int idx = (y * w + x) * 4;
                if (idx < 0 || idx + 2 >= limit) return false;
                int sum = (packed.get(idx) & 0xFF) + (packed.get(idx + 1) & 0xFF) + (packed.get(idx + 2) & 0xFF);
                if (sum > BLACK_MAX_RGB_SUM) return false;
            }
        }
        return true;
    }

    private static Object createBitmap(int w, int h) throws Exception {
        Class<?> bmpCls = Class.forName("android.graphics.Bitmap");
        Class<?> cfgCls = Class.forName("android.graphics.Bitmap$Config");
        Object cfg = cfgCls.getField("ARGB_8888").get(null);
        return bmpCls.getMethod("createBitmap", int.class, int.class, cfgCls)
                .invoke(null, Integer.valueOf(w), Integer.valueOf(h), cfg);
    }

    private static void copyPixelsToBitmap(Object bmp, ByteBuffer packed) throws Exception {
        Class<?> bmpCls = Class.forName("android.graphics.Bitmap");
        Method copy = bmpCls.getMethod("copyPixelsFromBuffer", Buffer.class);
        copy.invoke(bmp, packed);
    }

    private static byte[] encodeJpeg(Object bmp, int quality) throws Exception {
        Class<?> bmpCls = Class.forName("android.graphics.Bitmap");
        Class<?> fmtCls = Class.forName("android.graphics.Bitmap$CompressFormat");
        Object jpegFmt = fmtCls.getField("JPEG").get(null);
        ByteArrayOutputStream out = new ByteArrayOutputStream(64 * 1024);
        Method compress = bmpCls.getMethod("compress", fmtCls, int.class, java.io.OutputStream.class);
        Object ok = compress.invoke(bmp, jpegFmt, Integer.valueOf(quality), out);
        if (!(ok instanceof Boolean) || !((Boolean) ok).booleanValue()) {
            throw new RuntimeException("Bitmap.compress(JPEG) returned false");
        }
        return out.toByteArray();
    }

    private static void recycleBitmapObject(Object bmp) {
        if (bmp == null) return;
        try {
            bmp.getClass().getMethod("recycle").invoke(bmp);
        } catch (Throwable ignored) {
        }
    }

    /** Standard RFC 4648 base64 with padding (equivalent to android.util.Base64.NO_WRAP). */
    private static String base64Encode(byte[] data) {
        int len = data.length;
        char[] out = new char[((len + 2) / 3) * 4];
        int i = 0;
        int j = 0;
        while (i + 2 < len) {
            int n = ((data[i] & 0xFF) << 16) | ((data[i + 1] & 0xFF) << 8) | (data[i + 2] & 0xFF);
            out[j++] = B64_ALPHABET[(n >>> 18) & 0x3F];
            out[j++] = B64_ALPHABET[(n >>> 12) & 0x3F];
            out[j++] = B64_ALPHABET[(n >>> 6) & 0x3F];
            out[j++] = B64_ALPHABET[n & 0x3F];
            i += 3;
        }
        int rem = len - i;
        if (rem == 1) {
            int n = (data[i] & 0xFF) << 16;
            out[j++] = B64_ALPHABET[(n >>> 18) & 0x3F];
            out[j++] = B64_ALPHABET[(n >>> 12) & 0x3F];
            out[j++] = '=';
            out[j++] = '=';
        } else if (rem == 2) {
            int n = ((data[i] & 0xFF) << 16) | ((data[i + 1] & 0xFF) << 8);
            out[j++] = B64_ALPHABET[(n >>> 18) & 0x3F];
            out[j++] = B64_ALPHABET[(n >>> 12) & 0x3F];
            out[j++] = B64_ALPHABET[(n >>> 6) & 0x3F];
            out[j++] = '=';
        }
        return new String(out);
    }

    // ---------------------------------------------------------------------------------------------
    // input: persistent in-process injection (tap / swipe / key) via InputManager reflection
    // ---------------------------------------------------------------------------------------------

    private static void handleInput(String line) {
        String action = extractJsonString(line, "action");
        if (action == null || action.isEmpty()) {
            emitError("input action is required (tap|swipe|key)");
            return;
        }
        int displayId;
        if (hasJsonKey(line, "display_id")) {
            displayId = extractJsonInt(line, "display_id", -1);
            if (displayId < 0) {
                emitError("input display_id must be >= 0");
                return;
            }
        } else {
            displayId = sDisplayId;
            if (displayId <= 0) {
                emitError("virtual display not active; create it first or pass display_id");
                return;
            }
        }
        try {
            if ("tap".equals(action)) {
                handleInputTap(line, displayId);
            } else if ("swipe".equals(action)) {
                handleInputSwipe(line, displayId);
            } else if ("key".equals(action)) {
                handleInputKey(line, displayId);
            } else {
                emitError("unsupported input action: " + action);
            }
        } catch (Throwable t) {
            emitError("input " + action + " failed: " + unwrap(t));
        }
    }

    private static void handleInputTap(String line, int displayId) throws Exception {
        int x = requireJsonInt(line, "x");
        int y = requireJsonInt(line, "y");
        int holdMs = 0;
        if (hasJsonKey(line, "duration_ms")) {
            holdMs = extractJsonInt(line, "duration_ms", 0);
        }
        if (holdMs < 0) holdMs = 0;
        if (holdMs > 60000) holdMs = 60000;

        long downTime = uptimeMillis();
        injectMotionSafe(displayId, ACTION_DOWN, downTime, downTime, x, y);
        if (holdMs > 0) {
            sleepQuietly(holdMs);
        }
        long upTime = uptimeMillis();
        if (upTime < downTime) upTime = downTime;
        injectMotionSafe(displayId, ACTION_UP, downTime, upTime, x, y);

        emit("{\"ok\":true,\"injected\":true,\"action\":\"tap\",\"display_id\":" + displayId
                + ",\"x\":" + x + ",\"y\":" + y + ",\"duration_ms\":" + holdMs + "}");
    }

    private static void handleInputSwipe(String line, int displayId) throws Exception {
        int x1 = requireJsonInt(line, "x1");
        int y1 = requireJsonInt(line, "y1");
        int x2 = requireJsonInt(line, "x2");
        int y2 = requireJsonInt(line, "y2");
        int durationMs = 300;
        if (hasJsonKey(line, "duration_ms")) {
            durationMs = extractJsonInt(line, "duration_ms", 300);
        } else if (hasJsonKey(line, "duration")) {
            durationMs = extractJsonInt(line, "duration", 300);
        }
        if (durationMs <= 0) durationMs = 300;
        if (durationMs > 60000) durationMs = 60000;

        long downTime = uptimeMillis();
        injectMotionSafe(displayId, ACTION_DOWN, downTime, downTime, x1, y1);
        if (x1 == x2 && y1 == y2) {
            // Same start/end point: long press (down, hold, up) rather than a zero-length swipe.
            sleepQuietly(durationMs);
            long upTime = uptimeMillis();
            if (upTime < downTime) upTime = downTime;
            injectMotionSafe(displayId, ACTION_UP, downTime, upTime, x2, y2);
        } else {
            int steps = durationMs / 16;
            if (steps < 2) steps = 2;
            if (steps > 120) steps = 120;
            for (int i = 1; i <= steps; i++) {
                long targetTime = downTime + ((long) durationMs * i) / steps;
                long now = uptimeMillis();
                if (targetTime > now) {
                    sleepQuietly((int) (targetTime - now));
                }
                float fx = x1 + ((float) (x2 - x1) * i) / steps;
                float fy = y1 + ((float) (y2 - y1) * i) / steps;
                long eventTime = uptimeMillis();
                if (eventTime < downTime) eventTime = downTime;
                int action = (i == steps) ? ACTION_UP : ACTION_MOVE;
                injectMotionSafe(displayId, action, downTime, eventTime, fx, fy);
            }
        }
        emit("{\"ok\":true,\"injected\":true,\"action\":\"swipe\",\"display_id\":" + displayId
                + ",\"x1\":" + x1 + ",\"y1\":" + y1 + ",\"x2\":" + x2 + ",\"y2\":" + y2
                + ",\"duration_ms\":" + durationMs + "}");
    }

    private static void handleInputKey(String line, int displayId) throws Exception {
        if (!hasJsonKey(line, "keycode")) {
            throw new IllegalArgumentException("missing field: keycode");
        }
        String rawName = extractJsonString(line, "keycode");
        int keyCode;
        if (rawName != null && rawName.length() > 0) {
            keyCode = resolveKeyCode(rawName);
        } else {
            keyCode = extractJsonInt(line, "keycode", Integer.MIN_VALUE);
            if (keyCode == Integer.MIN_VALUE) {
                throw new IllegalArgumentException("invalid keycode (expected KEYCODE_* name or number)");
            }
        }

        long downTime = uptimeMillis();
        Object down = createKeyEvent(downTime, downTime, KEY_ACTION_DOWN, keyCode);
        Object up = createKeyEvent(downTime, Math.max(downTime, uptimeMillis()), KEY_ACTION_UP, keyCode);
        try {
            prepareEvent(down, SOURCE_KEYBOARD, displayId);
            prepareEvent(up, SOURCE_KEYBOARD, displayId);
            injectEvent(down);
            injectEvent(up);
        } finally {
            recycleEvent(down);
            recycleEvent(up);
        }
        emit("{\"ok\":true,\"injected\":true,\"action\":\"key\",\"display_id\":" + displayId
                + ",\"key_code\":" + keyCode + "}");
    }

    private static void injectMotionSafe(int displayId, int action, long downTime, long eventTime, float x, float y) throws Exception {
        Object ev = obtainMotionEvent(downTime, eventTime, action, x, y);
        try {
            prepareEvent(ev, SOURCE_TOUCHSCREEN, displayId);
            injectEvent(ev);
        } finally {
            recycleEvent(ev);
        }
    }

    private static Object obtainMotionEvent(long downTime, long eventTime, int action, float x, float y) throws Exception {
        Class<?> meCls = Class.forName("android.view.MotionEvent");
        Object ev = null;
        try {
            Method obtain = meCls.getMethod("obtain", long.class, long.class, int.class, float.class, float.class, int.class);
            ev = obtain.invoke(null, Long.valueOf(downTime), Long.valueOf(eventTime), Integer.valueOf(action),
                    Float.valueOf(x), Float.valueOf(y), Integer.valueOf(0));
        } catch (NoSuchMethodException e) {
            // Older/odd builds: fall back to the 12-argument public overload.
            Method obtain = meCls.getMethod("obtain", long.class, long.class, int.class, float.class, float.class,
                    float.class, float.class, int.class, float.class, float.class, int.class, int.class);
            ev = obtain.invoke(null, Long.valueOf(downTime), Long.valueOf(eventTime), Integer.valueOf(action),
                    Float.valueOf(x), Float.valueOf(y), Float.valueOf(1.0f), Float.valueOf(1.0f),
                    Integer.valueOf(0), Float.valueOf(1.0f), Float.valueOf(1.0f), Integer.valueOf(0), Integer.valueOf(0));
        }
        if (ev == null) {
            throw new RuntimeException("MotionEvent.obtain returned null");
        }
        return ev;
    }

    private static Object createKeyEvent(long downTime, long eventTime, int action, int keyCode) throws Exception {
        Class<?> keCls = Class.forName("android.view.KeyEvent");
        try {
            Constructor<?> ctor = keCls.getConstructor(long.class, long.class, int.class, int.class, int.class);
            return ctor.newInstance(Long.valueOf(downTime), Long.valueOf(eventTime), Integer.valueOf(action),
                    Integer.valueOf(keyCode), Integer.valueOf(0));
        } catch (NoSuchMethodException e) {
            Constructor<?> ctor = keCls.getConstructor(int.class, int.class);
            return ctor.newInstance(Integer.valueOf(action), Integer.valueOf(keyCode));
        }
    }

    private static int resolveKeyCode(String raw) throws Exception {
        String s = raw == null ? "" : raw.trim();
        if (s.isEmpty()) {
            throw new IllegalArgumentException("empty keycode");
        }
        try {
            return Integer.parseInt(s);
        } catch (NumberFormatException ignored) {
        }
        String upper = s.toUpperCase(java.util.Locale.ROOT);
        String symbol = upper.startsWith("KEYCODE_") ? upper : "KEYCODE_" + upper;
        Class<?> keCls = null;
        try {
            keCls = Class.forName("android.view.KeyEvent");
        } catch (Throwable ignored) {
        }
        if (keCls != null) {
            try {
                Object code = keCls.getMethod("keyCodeFromString", String.class).invoke(null, symbol);
                if (code instanceof Integer && ((Integer) code).intValue() > 0) {
                    return ((Integer) code).intValue();
                }
            } catch (Throwable ignored) {
            }
            try {
                Object code = keCls.getField(symbol).get(null);
                if (code instanceof Integer && ((Integer) code).intValue() > 0) {
                    return ((Integer) code).intValue();
                }
            } catch (Throwable ignored) {
            }
        }
        // Tiny fallback table in case the framework field is hidden from reflection.
        if ("KEYCODE_BACK".equals(symbol)) return 4;
        if ("KEYCODE_HOME".equals(symbol)) return 3;
        if ("KEYCODE_MENU".equals(symbol)) return 82;
        if ("KEYCODE_ENTER".equals(symbol)) return 66;
        if ("KEYCODE_DEL".equals(symbol)) return 67;
        if ("KEYCODE_APP_SWITCH".equals(symbol)) return 187;
        if ("KEYCODE_POWER".equals(symbol)) return 26;
        if ("KEYCODE_VOLUME_UP".equals(symbol)) return 24;
        if ("KEYCODE_VOLUME_DOWN".equals(symbol)) return 25;
        throw new IllegalArgumentException("unknown keycode: " + raw);
    }

    /**
     * Sets the event source (best effort) and the target display id (required). Both are hidden for
     * ordinary apps, so they are resolved reflectively from MotionEvent/KeyEvent or InputEvent.
     */
    private static void prepareEvent(Object event, int source, int displayId) throws Exception {
        Method setSource = findMethodInHierarchy(event.getClass(), "setSource", int.class);
        if (setSource != null) {
            try {
                setSource.invoke(event, Integer.valueOf(source));
            } catch (Throwable ignored) {
            }
        }
        boolean displaySet = false;
        Method setDisplayId = findMethodInHierarchy(event.getClass(), "setDisplayId", int.class);
        if (setDisplayId != null) {
            try {
                setDisplayId.invoke(event, Integer.valueOf(displayId));
                displaySet = true;
            } catch (Throwable ignored) {
            }
        }
        if (!displaySet) {
            // Last resort: write the backing mDisplayId field directly.
            Field f = findFieldInHierarchy(event.getClass(), "mDisplayId");
            if (f != null) {
                try {
                    f.setAccessible(true);
                    f.setInt(event, displayId);
                    displaySet = true;
                } catch (Throwable ignored) {
                }
            }
        }
        if (!displaySet) {
            throw new RuntimeException("unable to set target display_id=" + displayId
                    + " on " + event.getClass().getName());
        }
    }

    private static void injectEvent(Object event) throws Exception {
        if (sInputManager == null) {
            if (sInputInitError != null) {
                throw new RuntimeException(sInputInitError);
            }
            try {
                sInputManager = resolveInputManager();
            } catch (Throwable t) {
                sInputInitError = unwrap(t);
                throw new RuntimeException(sInputInitError);
            }
        }
        Method inject = sInjectMethod;
        if (inject == null) {
            throw new RuntimeException("InputManager.injectInputEvent unavailable");
        }
        Object result;
        try {
            result = inject.invoke(sInputManager, event, Integer.valueOf(INJECT_MODE_WAIT_FOR_FINISH));
        } catch (InvocationTargetException ite) {
            Throwable cause = ite.getCause() != null ? ite.getCause() : ite;
            throw new RuntimeException("injectInputEvent failed: " + cause);
        }
        if (result instanceof Boolean && !((Boolean) result).booleanValue()) {
            throw new RuntimeException("injectInputEvent returned false (injection rejected or permission denied)");
        }
    }

    /**
     * Finds an InputManager-like singleton. Tries, in order:
     *   android.hardware.input.InputManager.getInstance()          (classic / Android <= 13 style)
     *   android.hardware.input.InputManager.getInstance(Context)
     *   android.hardware.input.InputManagerGlobal.getInstance()   (Android 12+ global wrapper)
     *   IInputManager.Stub.asInterface(ServiceManager.getService("input"))  (binder proxy)
     * The first candidate whose instance exposes injectInputEvent(InputEvent, int) wins.
     */
    private static Object resolveInputManager() throws Exception {
        Throwable last = null;
        String[] classNames = {"android.hardware.input.InputManager", "android.hardware.input.InputManagerGlobal"};
        for (int i = 0; i < classNames.length; i++) {
            Class<?> cls;
            try {
                cls = Class.forName(classNames[i]);
            } catch (Throwable t) {
                last = t;
                continue;
            }
            try {
                Method get = cls.getMethod("getInstance");
                if (Modifier.isStatic(get.getModifiers())) {
                    Object mgr = get.invoke(null);
                    Method inject = findInjectMethod(mgr);
                    if (inject != null) {
                        sInjectMethod = inject;
                        return mgr;
                    }
                }
            } catch (Throwable t) {
                last = t;
            }
            try {
                Class<?> ctxCls = Class.forName("android.content.Context");
                Method get = cls.getMethod("getInstance", ctxCls);
                if (Modifier.isStatic(get.getModifiers())) {
                    Object ctx = getSystemContext();
                    if (ctx != null) {
                        Object mgr = get.invoke(null, ctx);
                        Method inject = findInjectMethod(mgr);
                        if (inject != null) {
                            sInjectMethod = inject;
                            return mgr;
                        }
                    }
                }
            } catch (Throwable t) {
                last = t;
            }
        }
        try {
            Class<?> smCls = Class.forName("android.os.ServiceManager");
            Object binder = smCls.getMethod("getService", String.class).invoke(null, "input");
            if (binder != null) {
                Class<?> stubCls = Class.forName("android.hardware.input.IInputManager$Stub");
                Object proxy = stubCls.getMethod("asInterface", Class.forName("android.os.IBinder")).invoke(null, binder);
                Method inject = findInjectMethod(proxy);
                if (inject != null) {
                    sInjectMethod = inject;
                    return proxy;
                }
            }
        } catch (Throwable t) {
            last = t;
        }
        throw new RuntimeException("InputManager.injectInputEvent unavailable: "
                + (last != null ? unwrap(last) : "no candidate"));
    }

    private static Method findInjectMethod(Object mgr) throws Exception {
        if (mgr == null) return null;
        Class<?> eventCls = Class.forName("android.view.InputEvent");
        Method[] methods = mgr.getClass().getMethods();
        for (int i = 0; i < methods.length; i++) {
            Method m = methods[i];
            if (!"injectInputEvent".equals(m.getName())) continue;
            Class<?>[] pts = m.getParameterTypes();
            if (pts.length == 2 && pts[0].isAssignableFrom(eventCls) && pts[1] == int.class) {
                return m;
            }
        }
        return null;
    }

    private static Object getSystemContext() {
        try {
            Class<?> atCls = Class.forName("android.app.ActivityThread");
            Object at = atCls.getMethod("currentActivityThread").invoke(null);
            if (at == null) {
                at = atCls.getMethod("systemMain").invoke(null);
            }
            return atCls.getMethod("getSystemContext").invoke(at);
        } catch (Throwable t) {
            return null;
        }
    }

    private static Method findMethodInHierarchy(Class<?> cls, String name, Class<?>... params) {
        try {
            return cls.getMethod(name, params);
        } catch (Throwable ignored) {
        }
        Class<?> c = cls;
        while (c != null) {
            try {
                Method m = c.getDeclaredMethod(name, params);
                try {
                    m.setAccessible(true);
                } catch (Throwable ignored) {
                }
                return m;
            } catch (Throwable ignored) {
            }
            c = c.getSuperclass();
        }
        return null;
    }

    private static Field findFieldInHierarchy(Class<?> cls, String name) {
        Class<?> c = cls;
        while (c != null) {
            try {
                return c.getDeclaredField(name);
            } catch (Throwable ignored) {
            }
            c = c.getSuperclass();
        }
        return null;
    }

    private static long uptimeMillis() {
        if (!sUptimeUnavailable) {
            if (sUptimeMethod == null) {
                try {
                    sUptimeMethod = Class.forName("android.os.SystemClock").getMethod("uptimeMillis");
                } catch (Throwable t) {
                    sUptimeUnavailable = true;
                }
            }
            if (sUptimeMethod != null) {
                try {
                    Object v = sUptimeMethod.invoke(null);
                    if (v instanceof Long) {
                        return ((Long) v).longValue();
                    }
                } catch (Throwable ignored) {
                }
            }
        }
        return System.nanoTime() / 1000000L;
    }

    private static void sleepQuietly(int ms) {
        if (ms <= 0) return;
        try {
            Thread.sleep(ms);
        } catch (InterruptedException ie) {
            Thread.currentThread().interrupt();
        }
    }

    private static void recycleEvent(Object event) {
        if (event == null) return;
        try {
            event.getClass().getMethod("recycle").invoke(event);
        } catch (Throwable ignored) {
        }
    }

    // ---------------------------------------------------------------------------------------------
    // lifecycle / JSON helpers
    // ---------------------------------------------------------------------------------------------

    private static void cleanup() {
        if (sVirtualDisplay != null) {
            try {
                sVirtualDisplay.getClass().getMethod("release").invoke(sVirtualDisplay);
            } catch (Throwable ignored) {
            }
            sVirtualDisplay = null;
        }
        if (sImageReader != null) {
            try {
                sImageReader.getClass().getMethod("close").invoke(sImageReader);
            } catch (Throwable ignored) {
            }
            sImageReader = null;
        }
        if (sLastBitmap != null) {
            recycleBitmapObject(sLastBitmap);
            sLastBitmap = null;
        }
        sLastBitmapW = 0;
        sLastBitmapH = 0;
        sLastBlank = false;
        sDisplayId = -1;
    }

    private static String unwrap(Throwable t) {
        Throwable cur = t;
        int depth = 0;
        while (cur != null && cur.getCause() != null && cur.getCause() != cur && depth < 8) {
            cur = cur.getCause();
            depth++;
        }
        return String.valueOf(cur);
    }

    private static void emit(String json) {
        System.out.println(json);
        System.out.flush();
    }

    private static void emitError(String msg) {
        String esc = msg.replace("\\", "\\\\").replace("\"", "\\\"").replace("\n", " ").replace("\r", " ");
        emit("{\"ok\":false,\"error\":\"" + esc + "\"}");
    }

    private static boolean hasJsonKey(String json, String key) {
        return json.indexOf("\"" + key + "\"") >= 0;
    }

    private static int requireJsonInt(String json, String key) {
        if (!hasJsonKey(json, key)) {
            throw new IllegalArgumentException("missing field: " + key);
        }
        return extractJsonInt(json, key, 0);
    }

    private static String extractJsonString(String json, String key) {
        String pat = "\"" + key + "\"";
        int idx = json.indexOf(pat);
        if (idx < 0) return "";
        int colon = json.indexOf(':', idx + pat.length());
        if (colon < 0) return "";
        int q1 = colon + 1;
        while (q1 < json.length() && (json.charAt(q1) == ' ' || json.charAt(q1) == '\t')) q1++;
        if (q1 >= json.length() || json.charAt(q1) != '"') return "";
        int q2 = json.indexOf('"', q1 + 1);
        if (q2 < 0) return "";
        return json.substring(q1 + 1, q2);
    }

    private static int extractJsonInt(String json, String key, int defVal) {
        String pat = "\"" + key + "\"";
        int idx = json.indexOf(pat);
        if (idx < 0) return defVal;
        int colon = json.indexOf(':', idx + pat.length());
        if (colon < 0) return defVal;
        int i = colon + 1;
        while (i < json.length() && (json.charAt(i) == ' ' || json.charAt(i) == '\t')) i++;
        int start = i;
        while (i < json.length() && (Character.isDigit(json.charAt(i)) || (i == start && json.charAt(i) == '-'))) i++;
        if (i == start) return defVal;
        try {
            return Integer.parseInt(json.substring(start, i));
        } catch (Throwable t) {
            return defVal;
        }
    }
}
