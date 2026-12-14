package com.wails.app;

/**
 * Pure Java helpers for notification channel routing and progress clamping.
 */
public final class NotificationHelper {
    public static final String CHANNEL_TRANSFER_PROGRESS = "mytgfs_transfer_progress";
    public static final String CHANNEL_TRANSFER_DONE = "mytgfs_transfer_done";
    public static final String CHANNEL_DEFAULT = "wails_default";

    private NotificationHelper() {
    }

    /**
     * Clamp transfer progress percentage into [0, 100].
     */
    public static int clampProgress(int pct) {
        if (pct < 0) {
            return 0;
        }
        if (pct > 100) {
            return 100;
        }
        return pct;
    }

    /**
     * Select the transfer notification channel based on whether a transfer is in progress.
     */
    public static String resolveTransferChannel(boolean inProgress) {
        return inProgress ? CHANNEL_TRANSFER_PROGRESS : CHANNEL_TRANSFER_DONE;
    }

    /**
     * Resolve the notification channel ID for an incoming bridge notification request.
     */
    public static String resolveChannelId(String action, String requestedChannel) {
        if ("progress".equals(action)) {
            return CHANNEL_TRANSFER_PROGRESS;
        }
        if (requestedChannel != null) {
            String trimmed = requestedChannel.trim();
            if (!trimmed.isEmpty()) {
                return trimmed;
            }
        }
        return CHANNEL_DEFAULT;
    }

    /**
     * Resolve the human-readable notification channel display name.
     */
    public static String resolveChannelName(String channelId) {
        if (CHANNEL_TRANSFER_PROGRESS.equals(channelId)) {
            return "Transfer Progress";
        }
        if (CHANNEL_TRANSFER_DONE.equals(channelId)) {
            return "Transfer Complete";
        }
        return "General";
    }
}
