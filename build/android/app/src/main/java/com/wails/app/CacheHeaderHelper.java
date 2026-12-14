package com.wails.app;

/**
 * Pure Java helpers for deciding HTTP Cache-Control headers on WebView asset and API responses.
 */
public final class CacheHeaderHelper {
    public static final String CACHE_CONTROL_IMMUTABLE = "public, max-age=31536000, immutable";
    public static final String CACHE_CONTROL_NO_CACHE = "no-cache";

    private CacheHeaderHelper() {
    }

    /**
     * Return true when the request targets a static asset under /assets/ (or assets/)
     * or a versioned /api/thumb, /api/vthumb, or /api/cover endpoint carrying a non-empty v= query param.
     */
    public static boolean shouldCacheImmutable(String path, String query) {
        if (path == null || path.isEmpty()) {
            return false;
        }
        if (path.startsWith("/assets/") || path.startsWith("assets/")) {
            return true;
        }
        if (!"/api/thumb".equals(path) && !"/api/vthumb".equals(path) && !"/api/cover".equals(path)) {
            return false;
        }
        if (query == null || query.isEmpty()) {
            return false;
        }
        for (String part : query.split("&")) {
            if (part.startsWith("v=") && part.length() > 2) {
                return true;
            }
        }
        return false;
    }

    /**
     * Return the Cache-Control header value for the given path and query string.
     */
    public static String cacheControlFor(String path, String query) {
        return shouldCacheImmutable(path, query) ? CACHE_CONTROL_IMMUTABLE : CACHE_CONTROL_NO_CACHE;
    }
}
