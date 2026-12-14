package com.wails.app;

import org.junit.Test;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

/**
 * JVM unit tests for Android helper classes (MediaThumbHelper, NotificationHelper, CacheHeaderHelper).
 */
public class AndroidHelpersTest {

    // --- MediaThumbHelper.computeInSampleSize ---

    @Test
    public void computeInSampleSize_8kLandscape() {
        assertEquals(16, MediaThumbHelper.computeInSampleSize(7680, 4320, 320));
    }

    @Test
    public void computeInSampleSize_4kLandscape() {
        assertEquals(8, MediaThumbHelper.computeInSampleSize(3840, 2160, 320));
    }

    @Test
    public void computeInSampleSize_4kPortrait() {
        assertEquals(8, MediaThumbHelper.computeInSampleSize(2160, 3840, 320));
    }

    @Test
    public void computeInSampleSize_smallImageReturnsOne() {
        assertEquals(1, MediaThumbHelper.computeInSampleSize(200, 150, 320));
        assertEquals(1, MediaThumbHelper.computeInSampleSize(320, 320, 320));
    }

    @Test
    public void computeInSampleSize_zeroAndNegativeReturnOne() {
        assertEquals(1, MediaThumbHelper.computeInSampleSize(0, 4320, 320));
        assertEquals(1, MediaThumbHelper.computeInSampleSize(7680, 0, 320));
        assertEquals(1, MediaThumbHelper.computeInSampleSize(-100, 200, 320));
        assertEquals(1, MediaThumbHelper.computeInSampleSize(7680, 4320, 0));
        assertEquals(1, MediaThumbHelper.computeInSampleSize(7680, 4320, -16));
    }

    // --- MediaThumbHelper.computeScaledDimensions ---

    @Test
    public void computeScaledDimensions_8kAnd4kLandscape() {
        assertArrayEquals(new int[]{320, 180}, MediaThumbHelper.computeScaledDimensions(7680, 4320, 320));
        assertArrayEquals(new int[]{320, 180}, MediaThumbHelper.computeScaledDimensions(3840, 2160, 320));
    }

    @Test
    public void computeScaledDimensions_portraitPreservesAspectRatio() {
        assertArrayEquals(new int[]{180, 320}, MediaThumbHelper.computeScaledDimensions(2160, 3840, 320));
    }

    @Test
    public void computeScaledDimensions_smallImageNotUpscaled() {
        assertArrayEquals(new int[]{200, 150}, MediaThumbHelper.computeScaledDimensions(200, 150, 320));
        assertArrayEquals(new int[]{320, 240}, MediaThumbHelper.computeScaledDimensions(320, 240, 320));
    }

    @Test
    public void computeScaledDimensions_zeroAndNegativeReturnZeroPair() {
        assertArrayEquals(new int[]{0, 0}, MediaThumbHelper.computeScaledDimensions(0, 100, 320));
        assertArrayEquals(new int[]{0, 0}, MediaThumbHelper.computeScaledDimensions(100, 0, 320));
        assertArrayEquals(new int[]{0, 0}, MediaThumbHelper.computeScaledDimensions(-50, 100, 320));
        assertArrayEquals(new int[]{0, 0}, MediaThumbHelper.computeScaledDimensions(100, -50, 320));
        assertArrayEquals(new int[]{0, 0}, MediaThumbHelper.computeScaledDimensions(100, 100, 0));
        assertArrayEquals(new int[]{0, 0}, MediaThumbHelper.computeScaledDimensions(100, 100, -1));
    }

    @Test
    public void computeScaledDimensions_extremeAspectRatioHasMinimumOnePixel() {
        assertArrayEquals(new int[]{320, 1}, MediaThumbHelper.computeScaledDimensions(10000, 1, 320));
        assertArrayEquals(new int[]{1, 320}, MediaThumbHelper.computeScaledDimensions(1, 10000, 320));
    }

    // --- MediaThumbHelper EXIF orientation & constants ---

    @Test
    public void exifRotationDegrees_allOrientations() {
        assertEquals(0, MediaThumbHelper.exifRotationDegrees(0));
        assertEquals(0, MediaThumbHelper.exifRotationDegrees(1));
        assertEquals(0, MediaThumbHelper.exifRotationDegrees(2));
        assertEquals(180, MediaThumbHelper.exifRotationDegrees(3));
        assertEquals(0, MediaThumbHelper.exifRotationDegrees(4));
        assertEquals(90, MediaThumbHelper.exifRotationDegrees(5));
        assertEquals(90, MediaThumbHelper.exifRotationDegrees(6));
        assertEquals(270, MediaThumbHelper.exifRotationDegrees(7));
        assertEquals(270, MediaThumbHelper.exifRotationDegrees(8));
        assertEquals(0, MediaThumbHelper.exifRotationDegrees(99));
        assertEquals(0, MediaThumbHelper.exifRotationDegrees(-1));
    }

    @Test
    public void exifFlipFlags_allOrientations() {
        assertFalse(MediaThumbHelper.exifIsFlippedHorizontal(1));
        assertTrue(MediaThumbHelper.exifIsFlippedHorizontal(2));
        assertFalse(MediaThumbHelper.exifIsFlippedHorizontal(3));
        assertFalse(MediaThumbHelper.exifIsFlippedHorizontal(4));
        assertTrue(MediaThumbHelper.exifIsFlippedHorizontal(5));
        assertFalse(MediaThumbHelper.exifIsFlippedHorizontal(6));
        assertTrue(MediaThumbHelper.exifIsFlippedHorizontal(7));
        assertFalse(MediaThumbHelper.exifIsFlippedHorizontal(8));
        assertFalse(MediaThumbHelper.exifIsFlippedHorizontal(0));

        assertFalse(MediaThumbHelper.exifIsFlippedVertical(1));
        assertFalse(MediaThumbHelper.exifIsFlippedVertical(2));
        assertFalse(MediaThumbHelper.exifIsFlippedVertical(3));
        assertTrue(MediaThumbHelper.exifIsFlippedVertical(4));
        assertFalse(MediaThumbHelper.exifIsFlippedVertical(5));
        assertFalse(MediaThumbHelper.exifIsFlippedVertical(6));
        assertFalse(MediaThumbHelper.exifIsFlippedVertical(7));
        assertFalse(MediaThumbHelper.exifIsFlippedVertical(8));
    }

    @Test
    public void thumbConstants_expectedBounds() {
        assertEquals(320, MediaThumbHelper.DEFAULT_MAX_SIDE);
        assertEquals(64 * 1024, MediaThumbHelper.MAX_THUMB_BYTES);
    }

    // --- NotificationHelper ---

    @Test
    public void clampProgress_bounds() {
        assertEquals(0, NotificationHelper.clampProgress(Integer.MIN_VALUE));
        assertEquals(0, NotificationHelper.clampProgress(-1));
        assertEquals(0, NotificationHelper.clampProgress(0));
        assertEquals(42, NotificationHelper.clampProgress(42));
        assertEquals(100, NotificationHelper.clampProgress(100));
        assertEquals(100, NotificationHelper.clampProgress(101));
        assertEquals(100, NotificationHelper.clampProgress(Integer.MAX_VALUE));
    }

    @Test
    public void notificationChannelRouting() {
        assertEquals(NotificationHelper.CHANNEL_TRANSFER_PROGRESS,
                NotificationHelper.resolveTransferChannel(true));
        assertEquals(NotificationHelper.CHANNEL_TRANSFER_DONE,
                NotificationHelper.resolveTransferChannel(false));

        assertEquals(NotificationHelper.CHANNEL_TRANSFER_PROGRESS,
                NotificationHelper.resolveChannelId("progress", ""));
        assertEquals(NotificationHelper.CHANNEL_TRANSFER_DONE,
                NotificationHelper.resolveChannelId("", NotificationHelper.CHANNEL_TRANSFER_DONE));
        assertEquals(NotificationHelper.CHANNEL_DEFAULT,
                NotificationHelper.resolveChannelId("", ""));
        assertEquals(NotificationHelper.CHANNEL_DEFAULT,
                NotificationHelper.resolveChannelId(null, null));

        assertEquals("Transfer Progress",
                NotificationHelper.resolveChannelName(NotificationHelper.CHANNEL_TRANSFER_PROGRESS));
        assertEquals("Transfer Complete",
                NotificationHelper.resolveChannelName(NotificationHelper.CHANNEL_TRANSFER_DONE));
        assertEquals("General",
                NotificationHelper.resolveChannelName(NotificationHelper.CHANNEL_DEFAULT));
    }

    // --- CacheHeaderHelper ---

    @Test
    public void shouldCacheImmutable_positiveCases() {
        assertTrue(CacheHeaderHelper.shouldCacheImmutable("/assets/app.js", null));
        assertTrue(CacheHeaderHelper.shouldCacheImmutable("assets/app.js", ""));
        assertTrue(CacheHeaderHelper.shouldCacheImmutable("/api/thumb", "v=123"));
        assertTrue(CacheHeaderHelper.shouldCacheImmutable("/api/thumb", "vol=a&path=/p.jpg&v=99"));
        assertTrue(CacheHeaderHelper.shouldCacheImmutable("/api/vthumb", "v=123"));
        assertTrue(CacheHeaderHelper.shouldCacheImmutable("/api/cover", "vol=a&v=42"));
        assertEquals(CacheHeaderHelper.CACHE_CONTROL_IMMUTABLE,
                CacheHeaderHelper.cacheControlFor("/assets/app.js", null));
        assertEquals(CacheHeaderHelper.CACHE_CONTROL_IMMUTABLE,
                CacheHeaderHelper.cacheControlFor("/api/thumb", "v=123"));
        assertEquals(CacheHeaderHelper.CACHE_CONTROL_IMMUTABLE,
                CacheHeaderHelper.cacheControlFor("/api/vthumb", "v=123"));
    }

    @Test
    public void shouldCacheImmutable_negativeCases() {
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/api/thumb", null));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/api/thumb", ""));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/api/thumb", "vol=a&path=/p.jpg"));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/api/thumb", "vol=a&v="));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/api/cover", "vol=a"));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/api/cover", "vol=a&v="));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/api/vthumb", null));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/api/files", "all=1"));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/api/files", "v=123"));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("/", null));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable("", null));
        assertFalse(CacheHeaderHelper.shouldCacheImmutable(null, "v=1"));
        assertEquals(CacheHeaderHelper.CACHE_CONTROL_NO_CACHE,
                CacheHeaderHelper.cacheControlFor("/api/thumb", "vol=a"));
        assertEquals(CacheHeaderHelper.CACHE_CONTROL_NO_CACHE,
                CacheHeaderHelper.cacheControlFor("/api/files", "all=1"));
    }
}
