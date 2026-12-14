// @vitest-environment jsdom
//
// platform.ts 的原生桥接单元测试：验证 Android 通知权限请求走 window.mytgfsNative。
import { afterEach, describe, expect, it, vi } from 'vitest';
import { requestAndroidNotificationPermission } from './platform';

type NativeWindow = Window & {
  mytgfsNative?: { requestNotificationPermission?: () => void };
  mytgfsAndroid?: { requestNotificationPermission?: () => void };
};

afterEach(() => {
  const w = window as unknown as NativeWindow;
  delete w.mytgfsNative;
  delete w.mytgfsAndroid;
});

describe('requestAndroidNotificationPermission', () => {
  it('通过 window.mytgfsNative.requestNotificationPermission 请求权限并返回 true', () => {
    const requestNotificationPermission = vi.fn();
    (window as unknown as NativeWindow).mytgfsNative = { requestNotificationPermission };

    expect(requestAndroidNotificationPermission()).toBe(true);
    expect(requestNotificationPermission).toHaveBeenCalledTimes(1);
  });

  it('window.mytgfsNative 缺失或无对应方法时返回 false，不回退不存在的 window.mytgfsAndroid', () => {
    const wrongBridgeFn = vi.fn();
    (window as unknown as NativeWindow).mytgfsAndroid = {
      requestNotificationPermission: wrongBridgeFn,
    };

    expect(requestAndroidNotificationPermission()).toBe(false);
    expect(wrongBridgeFn).not.toHaveBeenCalled();

    (window as unknown as NativeWindow).mytgfsNative = {};
    expect(requestAndroidNotificationPermission()).toBe(false);
  });
});
