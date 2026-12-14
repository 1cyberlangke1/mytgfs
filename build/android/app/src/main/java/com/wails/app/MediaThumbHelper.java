package com.wails.app;

import android.graphics.Bitmap;
import android.graphics.BitmapFactory;

import androidx.annotation.Nullable;

import java.io.ByteArrayOutputStream;
import java.io.File;

/**
 * Safe downsampling and thumbnail generation helpers for large images (e.g. 8K / 2 GB).
 * Uses two-pass BitmapFactory decoding with power-of-2 inSampleSize to prevent OOM.
 */
public final class MediaThumbHelper {
    private static final int DEFAULT_JPEG_QUALITY = 82;

    private MediaThumbHelper() {
    }

    /**
     * Compute the largest power-of-2 inSampleSize that keeps the decoded longest side
     * at or above maxSide (e.g. 7680x4320 with maxSide=320 returns 16, decoding to 480x270
     * before final scaling). Returns 1 for small images or invalid dimensions.
     */
    public static int computeInSampleSize(int rawWidth, int rawHeight, int maxSide) {
        if (rawWidth <= 0 || rawHeight <= 0 || maxSide <= 0) {
            return 1;
        }
        int longSide = Math.max(rawWidth, rawHeight);
        if (longSide <= maxSide) {
            return 1;
        }
        int inSampleSize = 1;
        int halfLong = longSide / 2;
        while (inSampleSize <= (Integer.MAX_VALUE / 2) && (halfLong / inSampleSize) >= maxSide) {
            inSampleSize *= 2;
        }
        return inSampleSize;
    }

    /**
     * Compute scaled dimensions preserving aspect ratio with the longest side capped at maxSide.
     * Small images (both dimensions <= maxSide) are not upscaled.
     * Returns {0, 0} when width, height, or maxSide is non-positive.
     */
    public static int[] computeScaledDimensions(int width, int height, int maxSide) {
        if (width <= 0 || height <= 0 || maxSide <= 0) {
            return new int[]{0, 0};
        }
        if (width <= maxSide && height <= maxSide) {
            return new int[]{width, height};
        }
        if (width >= height) {
            int outW = maxSide;
            int outH = Math.max(1, (int) Math.round((double) height * maxSide / width));
            return new int[]{outW, outH};
        } else {
            int outH = maxSide;
            int outW = Math.max(1, (int) Math.round((double) width * maxSide / height));
            return new int[]{outW, outH};
        }
    }

    /**
     * Generate a JPEG thumbnail (quality 82) from a local image file using two-pass
     * BitmapFactory decoding so full-resolution bitmaps are never allocated in heap memory.
     */
    @Nullable
    public static byte[] generateImageThumb(@Nullable File source, int maxSide) {
        if (source == null || !source.exists() || !source.isFile() || maxSide <= 0) {
            return null;
        }
        String path = source.getAbsolutePath();
        BitmapFactory.Options bounds = new BitmapFactory.Options();
        bounds.inJustDecodeBounds = true;
        BitmapFactory.decodeFile(path, bounds);
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0) {
            return null;
        }

        BitmapFactory.Options decodeOpts = new BitmapFactory.Options();
        decodeOpts.inSampleSize = computeInSampleSize(bounds.outWidth, bounds.outHeight, maxSide);
        Bitmap decoded = BitmapFactory.decodeFile(path, decodeOpts);
        if (decoded == null) {
            return null;
        }

        Bitmap scaled = null;
        try {
            int decodedW = decoded.getWidth();
            int decodedH = decoded.getHeight();
            int[] target = computeScaledDimensions(decodedW, decodedH, maxSide);
            if (target[0] <= 0 || target[1] <= 0) {
                return null;
            }
            Bitmap output = decoded;
            if (target[0] != decodedW || target[1] != decodedH) {
                scaled = Bitmap.createScaledBitmap(decoded, target[0], target[1], true);
                output = scaled;
            }
            ByteArrayOutputStream baos = new ByteArrayOutputStream();
            if (!output.compress(Bitmap.CompressFormat.JPEG, DEFAULT_JPEG_QUALITY, baos)) {
                return null;
            }
            return baos.toByteArray();
        } finally {
            if (scaled != null && scaled != decoded && !scaled.isRecycled()) {
                scaled.recycle();
            }
            if (!decoded.isRecycled()) {
                decoded.recycle();
            }
        }
    }
}
