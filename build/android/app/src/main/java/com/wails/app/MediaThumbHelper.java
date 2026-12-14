package com.wails.app;

import android.content.ContentResolver;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Matrix;
import android.media.ExifInterface;
import android.net.Uri;

import androidx.annotation.Nullable;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;

/**
 * Safe downsampling and thumbnail generation helpers for large images (e.g. 8K / 2 GB).
 * Uses two-pass BitmapFactory decoding with power-of-2 inSampleSize to prevent OOM,
 * applies EXIF orientation correction, and caps JPEG output at 64 KiB.
 */
public final class MediaThumbHelper {
    public static final int DEFAULT_MAX_SIDE = 320;
    public static final int MAX_THUMB_BYTES = 64 * 1024;

    private static final int DEFAULT_JPEG_QUALITY = 82;
    private static final int MIN_JPEG_QUALITY = 20;
    private static final int QUALITY_STEP = 12;
    private static final int MIN_DOWNSCALE_SIDE = 32;

    // Standard EXIF orientation tag values (TIFF/EXIF 0x0112) kept as plain ints
    // so pure-JVM unit tests never trigger android.media.ExifInterface class loading.
    private static final int EXIF_NORMAL = 1;
    private static final int EXIF_FLIP_HORIZONTAL = 2;
    private static final int EXIF_ROTATE_180 = 3;
    private static final int EXIF_FLIP_VERTICAL = 4;
    private static final int EXIF_TRANSPOSE = 5;
    private static final int EXIF_ROTATE_90 = 6;
    private static final int EXIF_TRANSVERSE = 7;
    private static final int EXIF_ROTATE_270 = 8;

    @FunctionalInterface
    public interface StreamOpener {
        @Nullable
        InputStream open() throws IOException;
    }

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
     * Return the clockwise rotation angle in degrees (0, 90, 180, or 270) for an EXIF
     * orientation tag value (1..8). Unknown or normal values return 0.
     */
    public static int exifRotationDegrees(int exifOrientation) {
        switch (exifOrientation) {
            case EXIF_ROTATE_90:
            case EXIF_TRANSPOSE:
                return 90;
            case EXIF_ROTATE_180:
                return 180;
            case EXIF_ROTATE_270:
            case EXIF_TRANSVERSE:
                return 270;
            default:
                return 0;
        }
    }

    /**
     * Return true when the EXIF orientation requires a horizontal mirror after rotation.
     */
    public static boolean exifIsFlippedHorizontal(int exifOrientation) {
        return exifOrientation == EXIF_FLIP_HORIZONTAL
                || exifOrientation == EXIF_TRANSPOSE
                || exifOrientation == EXIF_TRANSVERSE;
    }

    /**
     * Return true when the EXIF orientation requires a vertical mirror after rotation.
     */
    public static boolean exifIsFlippedVertical(int exifOrientation) {
        return exifOrientation == EXIF_FLIP_VERTICAL;
    }

    /**
     * Generate a JPEG thumbnail (capped at 64 KiB, EXIF-rotated upright) from a local image file
     * using two-pass BitmapFactory decoding so full-resolution bitmaps are never allocated in heap.
     */
    @Nullable
    public static byte[] generateImageThumb(@Nullable File source, int maxSide) {
        return generateImageThumb(source, maxSide, MAX_THUMB_BYTES);
    }

    /**
     * Generate a JPEG thumbnail (capped at maxBytes, EXIF-rotated upright) from a local image file.
     */
    @Nullable
    public static byte[] generateImageThumb(@Nullable File source, int maxSide, int maxBytes) {
        if (source == null || !source.exists() || !source.isFile() || maxSide <= 0 || maxBytes <= 0) {
            return null;
        }
        String path = source.getAbsolutePath();
        BitmapFactory.Options bounds = new BitmapFactory.Options();
        bounds.inJustDecodeBounds = true;
        BitmapFactory.decodeFile(path, bounds);
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0) {
            return null;
        }

        int orientation = readExifOrientation(path);

        BitmapFactory.Options decodeOpts = new BitmapFactory.Options();
        decodeOpts.inSampleSize = computeInSampleSize(bounds.outWidth, bounds.outHeight, maxSide);
        Bitmap decoded = BitmapFactory.decodeFile(path, decodeOpts);
        if (decoded == null) {
            return null;
        }
        return finalizeThumbnail(decoded, orientation, maxSide, maxBytes);
    }

    /**
     * Generate a JPEG thumbnail (capped at 64 KiB, EXIF-rotated upright) from a ContentResolver
     * and SAF content Uri using two-pass streaming BitmapFactory.decodeStream.
     */
    @Nullable
    public static byte[] generateImageThumb(
            @Nullable ContentResolver resolver,
            @Nullable Uri uri,
            int maxSide) {
        return generateImageThumb(resolver, uri, maxSide, MAX_THUMB_BYTES);
    }

    /**
     * Generate a JPEG thumbnail (capped at maxBytes, EXIF-rotated upright) from a ContentResolver
     * and SAF content Uri using two-pass streaming BitmapFactory.decodeStream.
     */
    @Nullable
    public static byte[] generateImageThumb(
            @Nullable ContentResolver resolver,
            @Nullable Uri uri,
            int maxSide,
            int maxBytes) {
        if (resolver == null || uri == null || maxSide <= 0 || maxBytes <= 0) {
            return null;
        }
        return generateImageThumb(() -> resolver.openInputStream(uri), maxSide, maxBytes);
    }

    /**
     * Generate a JPEG thumbnail (capped at maxBytes, EXIF-rotated upright) from a reopenable
     * InputStream provider using two-pass BitmapFactory.decodeStream.
     */
    @Nullable
    public static byte[] generateImageThumb(
            @Nullable StreamOpener opener,
            int maxSide,
            int maxBytes) {
        if (opener == null || maxSide <= 0 || maxBytes <= 0) {
            return null;
        }

        // Pass 1: read image dimensions without allocating pixel memory.
        BitmapFactory.Options bounds = new BitmapFactory.Options();
        bounds.inJustDecodeBounds = true;
        InputStream boundsIn = null;
        try {
            boundsIn = opener.open();
            if (boundsIn == null) {
                return null;
            }
            BitmapFactory.decodeStream(boundsIn, null, bounds);
        } catch (Throwable ignored) {
            return null;
        } finally {
            closeQuietly(boundsIn);
        }
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0) {
            return null;
        }

        // Pass 2: read EXIF orientation (API 24+ InputStream constructor).
        int orientation = readExifOrientation(opener);

        // Pass 3: decode downsampled bitmap with power-of-2 inSampleSize.
        BitmapFactory.Options decodeOpts = new BitmapFactory.Options();
        decodeOpts.inSampleSize = computeInSampleSize(bounds.outWidth, bounds.outHeight, maxSide);
        Bitmap decoded = null;
        InputStream decodeIn = null;
        try {
            decodeIn = opener.open();
            if (decodeIn == null) {
                return null;
            }
            decoded = BitmapFactory.decodeStream(decodeIn, null, decodeOpts);
        } catch (Throwable ignored) {
            return null;
        } finally {
            closeQuietly(decodeIn);
        }
        if (decoded == null) {
            return null;
        }
        return finalizeThumbnail(decoded, orientation, maxSide, maxBytes);
    }

    private static int readExifOrientation(String path) {
        try {
            ExifInterface exif = new ExifInterface(path);
            return exif.getAttributeInt(ExifInterface.TAG_ORIENTATION, EXIF_NORMAL);
        } catch (Throwable ignored) {
            return EXIF_NORMAL;
        }
    }

    private static int readExifOrientation(StreamOpener opener) {
        InputStream exifIn = null;
        try {
            exifIn = opener.open();
            if (exifIn == null) {
                return EXIF_NORMAL;
            }
            ExifInterface exif = new ExifInterface(exifIn);
            return exif.getAttributeInt(ExifInterface.TAG_ORIENTATION, EXIF_NORMAL);
        } catch (Throwable ignored) {
            return EXIF_NORMAL;
        } finally {
            closeQuietly(exifIn);
        }
    }

    @Nullable
    private static byte[] finalizeThumbnail(Bitmap decoded, int orientation, int maxSide, int maxBytes) {
        Bitmap scaled = null;
        Bitmap oriented = null;
        try {
            int decodedW = decoded.getWidth();
            int decodedH = decoded.getHeight();
            int[] target = computeScaledDimensions(decodedW, decodedH, maxSide);
            if (target[0] <= 0 || target[1] <= 0) {
                return null;
            }
            Bitmap current = decoded;
            if (target[0] != decodedW || target[1] != decodedH) {
                scaled = Bitmap.createScaledBitmap(decoded, target[0], target[1], true);
                current = scaled;
            }
            oriented = applyExifOrientation(current, orientation);
            return compressJpegCapped(oriented, maxBytes);
        } finally {
            if (oriented != null && oriented != scaled && oriented != decoded && !oriented.isRecycled()) {
                oriented.recycle();
            }
            if (scaled != null && scaled != decoded && !scaled.isRecycled()) {
                scaled.recycle();
            }
            if (!decoded.isRecycled()) {
                decoded.recycle();
            }
        }
    }

    private static Bitmap applyExifOrientation(Bitmap src, int orientation) {
        int degrees = exifRotationDegrees(orientation);
        boolean flipH = exifIsFlippedHorizontal(orientation);
        boolean flipV = exifIsFlippedVertical(orientation);
        if (degrees == 0 && !flipH && !flipV) {
            return src;
        }
        Matrix matrix = new Matrix();
        if (degrees != 0) {
            matrix.postRotate(degrees);
        }
        if (flipH) {
            matrix.postScale(-1f, 1f);
        }
        if (flipV) {
            matrix.postScale(1f, -1f);
        }
        Bitmap transformed = Bitmap.createBitmap(
                src, 0, 0, src.getWidth(), src.getHeight(), matrix, true);
        return transformed != null ? transformed : src;
    }

    @Nullable
    private static byte[] compressJpegCapped(Bitmap source, int maxBytes) {
        Bitmap working = source;
        Bitmap shrunk = null;
        try {
            while (true) {
                byte[] last = null;
                for (int quality = DEFAULT_JPEG_QUALITY; ; quality -= QUALITY_STEP) {
                    int q = Math.max(MIN_JPEG_QUALITY, quality);
                    ByteArrayOutputStream baos = new ByteArrayOutputStream();
                    if (!working.compress(Bitmap.CompressFormat.JPEG, q, baos)) {
                        return null;
                    }
                    last = baos.toByteArray();
                    if (last.length <= maxBytes) {
                        return last;
                    }
                    if (q <= MIN_JPEG_QUALITY) {
                        break;
                    }
                }
                int w = working.getWidth();
                int h = working.getHeight();
                if (Math.max(w, h) <= MIN_DOWNSCALE_SIDE) {
                    return last != null && last.length <= maxBytes ? last : null;
                }
                int nextW = Math.max(1, (int) Math.round(w * 0.75));
                int nextH = Math.max(1, (int) Math.round(h * 0.75));
                Bitmap next = Bitmap.createScaledBitmap(working, nextW, nextH, true);
                if (shrunk != null && shrunk != source && shrunk != next && !shrunk.isRecycled()) {
                    shrunk.recycle();
                }
                shrunk = next;
                working = shrunk;
            }
        } finally {
            if (shrunk != null && shrunk != source && !shrunk.isRecycled()) {
                shrunk.recycle();
            }
        }
    }

    private static void closeQuietly(@Nullable InputStream in) {
        if (in != null) {
            try {
                in.close();
            } catch (IOException ignored) {
            }
        }
    }
}
