import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStreamReader;
import java.lang.reflect.Method;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;

/**
 * Persistent lightweight offscreen VirtualDisplay helper for android-scaffold.
 * Spawned on-demand via `app_process64 /system/bin VDisplayHelper` and controlled over JSONL stdin/stdout.
 * Uses ImageReader (RGBA_8888) for zero-fork ~10ms frame capture and OWN_DISPLAY_GROUP + ALWAYS_UNLOCKED +
 * DESTROY_CONTENT_ON_REMOVAL flags so hidden tasks work even when the physical screen is off/locked
 * and never leak apps onto Display #0 upon destruction.
 */
public class VDisplayHelper {
    private static Object sVirtualDisplay;
    private static Object sImageReader;
    private static int sDisplayId = -1;
    private static int sWidth = 0;
    private static int sHeight = 0;
    private static int sDpi = 0;
    private static byte[] sLastRGBA;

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
                    String outPath = extractJsonString(line, "path");
                    handleCapture(outPath);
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
            sLastRGBA = null;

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

    private static void handleCapture(String outPath) {
        if (sImageReader == null || sDisplayId <= 0) {
            emitError("virtual display not active");
            return;
        }
        if (outPath == null || outPath.isEmpty()) {
            emitError("capture path is required");
            return;
        }
        try {
            Class<?> irCls = Class.forName("android.media.ImageReader");
            Object img = irCls.getMethod("acquireLatestImage").invoke(sImageReader);
            if (img != null) {
                try {
                    int w = ((Integer) img.getClass().getMethod("getWidth").invoke(img)).intValue();
                    int h = ((Integer) img.getClass().getMethod("getHeight").invoke(img)).intValue();
                    Object[] planes = (Object[]) img.getClass().getMethod("getPlanes").invoke(img);
                    Object plane0 = planes[0];
                    int rowStride = ((Integer) plane0.getClass().getMethod("getRowStride").invoke(plane0)).intValue();
                    int pixelStride = ((Integer) plane0.getClass().getMethod("getPixelStride").invoke(plane0)).intValue();
                    ByteBuffer bb = (ByteBuffer) plane0.getClass().getMethod("getBuffer").invoke(plane0);

                    byte[] packed = new byte[w * h * 4];
                    if (pixelStride == 4 && rowStride == w * 4) {
                        bb.rewind();
                        bb.get(packed, 0, packed.length);
                    } else {
                        byte[] rowBuf = new byte[rowStride];
                        bb.rewind();
                        for (int y = 0; y < h; y++) {
                            int avail = Math.min(rowStride, bb.remaining());
                            bb.get(rowBuf, 0, avail);
                            int dstRow = y * w * 4;
                            if (pixelStride == 4) {
                                System.arraycopy(rowBuf, 0, packed, dstRow, Math.min(w * 4, avail));
                            } else {
                                for (int x = 0; x < w; x++) {
                                    int si = x * pixelStride;
                                    int di = dstRow + x * 4;
                                    if (si + 3 < avail) {
                                        packed[di] = rowBuf[si];
                                        packed[di + 1] = rowBuf[si + 1];
                                        packed[di + 2] = rowBuf[si + 2];
                                        packed[di + 3] = rowBuf[si + 3];
                                    }
                                }
                            }
                        }
                    }
                    sWidth = w;
                    sHeight = h;
                    sLastRGBA = packed;
                } finally {
                    img.getClass().getMethod("close").invoke(img);
                }
            }

            if (sLastRGBA == null) {
                emitError("no frame rendered yet on virtual display " + sDisplayId);
                return;
            }

            // Write standard 16-byte raw screencap header + RGBA pixels atomically
            File tmp = new File(outPath + ".tmp");
            File target = new File(outPath);
            ByteBuffer hdr = ByteBuffer.allocate(16).order(ByteOrder.LITTLE_ENDIAN);
            hdr.putInt(sWidth);
            hdr.putInt(sHeight);
            hdr.putInt(1); // PIXEL_FORMAT_RGBA_8888
            hdr.putInt(0); // colorspace
            try (FileOutputStream fos = new FileOutputStream(tmp)) {
                fos.write(hdr.array());
                fos.write(sLastRGBA);
            }
            if (!tmp.renameTo(target)) {
                emitError("failed to rename frame file");
                return;
            }
            emit("{\"ok\":true,\"display_id\":" + sDisplayId + ",\"w\":" + sWidth + ",\"h\":" + sHeight + ",\"bytes\":" + (16 + sLastRGBA.length) + "}");
        } catch (Throwable t) {
            emitError("capture failed: " + unwrap(t));
        }
    }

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
        sDisplayId = -1;
        sLastRGBA = null;
    }

    private static String unwrap(Throwable t) {
        if (t.getCause() != null) return String.valueOf(t.getCause());
        return String.valueOf(t);
    }

    private static void emit(String json) {
        System.out.println(json);
        System.out.flush();
    }

    private static void emitError(String msg) {
        String esc = msg.replace("\\", "\\\\").replace("\"", "\\\"").replace("\n", " ").replace("\r", " ");
        emit("{\"ok\":false,\"error\":\"" + esc + "\"}");
    }

    private static String extractJsonString(String json, String key) {
        String pat = "\"" + key + "\"";
        int idx = json.indexOf(pat);
        if (idx < 0) return "";
        int colon = json.indexOf(':', idx + pat.length());
        if (colon < 0) return "";
        int q1 = json.indexOf('"', colon + 1);
        if (q1 < 0) return "";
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
