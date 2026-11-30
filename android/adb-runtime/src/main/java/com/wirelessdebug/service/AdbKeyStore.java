package com.wirelessdebug.service;

import android.content.Context;
import android.util.Log;

import com.wirelessdebug.PairState;

import java.io.File;

/**
 * Owns the app-private ADB client identity used for wireless-debugging
 * pairing and STLS shell sessions.
 */
public final class AdbKeyStore {
    private static final String TAG = "AdbKeyStore";

    /** Private files subdirectory for the generated per-install identity. */
    public static final String IDENTITY_DIR = "adb-identity";
    public static final String ADB_KEY = "adbkey";
    public static final String ADB_CERT = "adbcert.pem";

    private AdbKeyStore() {}

    /** Generate and persist an identity if this installation does not have one. */
    public static void ensureIdentity(Context ctx) {
        try {
            if (ctx == null) throw new IllegalArgumentException("context is null");
            removeLegacyPackagedIdentity(ctx);
            File dir = new File(ctx.getFilesDir(), IDENTITY_DIR);
            if (!dir.exists() && !dir.mkdirs()) return;
            AdbIdentityGenerator.ensure(new File(dir, ADB_KEY), new File(dir, ADB_CERT));
        } catch (Throwable t) {
            Log.e(TAG, "ensureIdentity failed", t);
        }
    }

    public static File keyFile(Context ctx) {
        return new File(new File(ctx.getFilesDir(), IDENTITY_DIR), ADB_KEY);
    }

    public static File certFile(Context ctx) {
        return new File(new File(ctx.getFilesDir(), IDENTITY_DIR), ADB_CERT);
    }

    private static void removeLegacyPackagedIdentity(Context ctx) {
        File legacy = new File(ctx.getFilesDir(), "shizuku");
        if (!legacy.exists()) return;
        deleteRecursively(legacy);
        PairState.clear(ctx);
        Log.i(TAG, "Removed legacy packaged ADB identity; pairing is required again");
    }

    private static void deleteRecursively(File file) {
        if (file.isDirectory()) {
            File[] children = file.listFiles();
            if (children != null) {
                for (File child : children) deleteRecursively(child);
            }
        }
        if (!file.delete() && file.exists()) {
            Log.w(TAG, "Unable to remove legacy identity file " + file);
        }
    }
}
