// @vitest-environment jsdom
//
// SettingsView 的组件测试：默认值、按卡保存、超范围拒绝、快捷键录制与冲突、缩略图补全开关、
// Switch 无障碍标签、通知开关独立并发锁与权限重请、长路径校验与响应式保护类。
//
// 输入：假的 schema/values 与 vi.fn() 回调
// 输出：断言渲染值、提交的 payload（只含改动键）、错误提示、无障碍名称与快捷键映射
// 预期：不碰网络；不合法的值不提交；冲突键位拒绝且不覆盖旧动作；缩略图补全默认开启
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';

import { SettingsView } from './SettingsView';
import { DICTIONARY } from '../utils/i18n';
import type { Translations } from '../utils/i18n';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import type { AppSettingDef, AppSettings } from '../types';

const t = DICTIONARY.zh as Translations;

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const schema: AppSettingDef[] = [
  { key: 'telegram.proxy', kind: 'string' },
  { key: 'mount.auto_sync', kind: 'bool' },
  { key: 'mount.sync_seconds', kind: 'int', min: 0, max: 86400 },
  { key: 'mount.download_parallel', kind: 'int', min: 1, max: 16 },
  { key: 'downloads.dir', kind: 'string' },
  { key: 'downloads.backfill_thumb_on_download', kind: 'bool' },
  { key: 'log.level', kind: 'string', options: ['error', 'info', 'debug'] },
  { key: 'notify.notify_transfer_complete', kind: 'bool' },
  { key: 'notify.notify_android_progress', kind: 'bool' },
  { key: 'tray.lightweight_mode', kind: 'bool' },
];

const settings: AppSettings = {
  schema,
  values: {
    'telegram.proxy': '',
    'mount.auto_sync': 'true',
    'mount.sync_seconds': '15',
    'mount.download_parallel': '4',
    'downloads.dir': 'data/downloads',
    'log.level': 'info',
  },
};

const renderView = (overrides: Partial<Parameters<typeof SettingsView>[0]> = {}) => {
  const handlers = {
    onChangeShortcuts: vi.fn(),
    onSaveSettings: vi.fn(() => Promise.resolve()),
    onNotifyError: vi.fn(),
  };
  render(
    <SettingsView
      t={t}
      locale="zh"
      settings={settings}
      canAutostart={false}
      canUseShortcuts
      canSetDownloadsDir
      shortcuts={{ ...DEFAULT_SHORTCUTS }}
      onChangeShortcuts={handlers.onChangeShortcuts}
      onSaveSettings={handlers.onSaveSettings}
      onNotifyError={handlers.onNotifyError}
      {...overrides}
    />
  );
  return handlers;
};

// saveButtons 按卡片顺序返回保存按钮（SECTION_ORDER=telegram/mount/downloads/log）
const saveButtons = () => screen.getAllByRole('button', { name: t.settings.saveCard });

describe('SettingsView', () => {
  it('渲染真实生效值，且没有改动时保存按钮全部禁用', () => {
    renderView();

    expect((document.getElementById('setting-mount.sync_seconds') as HTMLInputElement).value).toBe(
      '15'
    );
    expect((document.getElementById('setting-downloads.dir') as HTMLInputElement).value).toBe(
      'data/downloads'
    );
    expect((document.getElementById('setting-log.level') as HTMLSelectElement).value).toBe('info');

    for (const btn of saveButtons()) expect(btn.hasAttribute('disabled')).toBe(true);
  });

  it('改动只提交所在卡片的那一张，提交成功后重新禁用', async () => {
    const handlers = renderView();

    fireEvent.change(document.getElementById('setting-mount.sync_seconds')!, {
      target: { value: '17' },
    });

    // 只有 mount 那张卡（索引 1：telegram=0, mount=1, downloads=2, log=3）变可保存
    expect(saveButtons()[0]!.hasAttribute('disabled')).toBe(true);
    expect(saveButtons()[1]!.hasAttribute('disabled')).toBe(false);
    expect(saveButtons()[2]!.hasAttribute('disabled')).toBe(true);
    expect(saveButtons()[3]!.hasAttribute('disabled')).toBe(true);

    fireEvent.click(saveButtons()[1]!);
    await waitFor(() => expect(handlers.onSaveSettings).toHaveBeenCalledTimes(1));
    expect(handlers.onSaveSettings).toHaveBeenCalledWith({ 'mount.sync_seconds': '17' });
    expect(handlers.onNotifyError).not.toHaveBeenCalled();

    await waitFor(() => expect(saveButtons()[1]!.hasAttribute('disabled')).toBe(true));
  });

  it('超范围的值标红并拒绝提交', async () => {
    const handlers = renderView();

    fireEvent.change(document.getElementById('setting-mount.sync_seconds')!, {
      target: { value: '999999' },
    });
    fireEvent.click(saveButtons()[1]!);

    await waitFor(() => expect(handlers.onNotifyError).toHaveBeenCalledTimes(1));
    expect(handlers.onSaveSettings).not.toHaveBeenCalled();

    const input = document.getElementById('setting-mount.sync_seconds')!;
    expect(input.getAttribute('aria-invalid')).toBe('true');
    // 保存按钮被阻塞，避免反复点
    expect(saveButtons()[1]!.hasAttribute('disabled')).toBe(true);
  });

  it('SettingField 布尔开关与开机自启开关均暴露正确的 aria-label，且字段容器具备 min-w-0 与 break-words', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify({ enabled: false }), { status: 200 }))
    );
    renderView({ canAutostart: true });

    // SettingField bool Switch 与 AutostartCard Switch 必须通过 ariaLabel 暴露可访问名称
    const autoSyncSwitch = screen.getByRole('switch', { name: t.settingLabels['mount.auto_sync'] });
    expect(autoSyncSwitch.getAttribute('aria-checked')).toBe('true');

    const autostartSwitch = screen.getByRole('switch', { name: t.settings.autostartLabel });
    expect(autostartSwitch).toBeTruthy();

    // SettingField 外层具备 min-w-0，提示段落具备 break-words（320-360px 窄屏防溢出）
    const dirInput = document.getElementById('setting-downloads.dir') as HTMLElement;
    const fieldWrap = dirInput.parentElement as HTMLElement;
    expect(fieldWrap.className).toContain('min-w-0');
    const hintPara = fieldWrap.querySelector('p') as HTMLElement;
    expect(hintPara.className).toContain('break-words');
  });

  it('允许超过 64 字符的合法长路径（downloads.dir）与代理地址（telegram.proxy）提交', async () => {
    const handlers = renderView();
    const longPath =
      '/Users/example-developer/Documents/MyProjects/TelegramStorage/Archive/2026/Downloads/Subfolder';
    expect(longPath.length).toBeGreaterThan(64);

    fireEvent.change(document.getElementById('setting-downloads.dir')!, {
      target: { value: longPath },
    });
    fireEvent.click(saveButtons()[2]!);

    await waitFor(() => expect(handlers.onSaveSettings).toHaveBeenCalledWith({ 'downloads.dir': longPath }));
    expect(handlers.onNotifyError).not.toHaveBeenCalled();

    const longProxy =
      'socks5://very-long-proxy-user:very-long-proxy-pass@proxy-gateway.internal.example.com:10808';
    expect(longProxy.length).toBeGreaterThan(64);
    fireEvent.change(document.getElementById('setting-telegram.proxy')!, {
      target: { value: longProxy },
    });
    fireEvent.click(saveButtons()[0]!);

    await waitFor(() => expect(handlers.onSaveSettings).toHaveBeenCalledWith({ 'telegram.proxy': longProxy }));
    expect(handlers.onNotifyError).not.toHaveBeenCalled();
  });

  // pressKey 先等录制态真正渲染出来，再灌按键。
  const pressKey = async (chip: HTMLElement, key: string) => {
    await waitFor(() => expect(chip.textContent).toBe(t.settings.shortcutListening));
    window.dispatchEvent(new KeyboardEvent('keydown', { key, cancelable: true }));
  };

  it('录制键位时冲突会被拒绝并指出占用的动作', async () => {
    const handlers = renderView();

    const upLabel = t.files.shortcutMoveUp;
    const row = screen.getByText(upLabel).parentElement as HTMLElement;
    const chip = within(row).getAllByRole('button')[0]!;

    fireEvent.click(chip);
    // ArrowDown 已经被「下移」占用
    await pressKey(chip, 'ArrowDown');

    expect(handlers.onChangeShortcuts).not.toHaveBeenCalled();
    const alert = screen.getByRole('alert');
    expect(alert.textContent).toContain(t.files.shortcutMoveDown);
  });

  it('录制不冲突的键会写回映射，Esc 取消则不写', async () => {
    const handlers = renderView();

    const upLabel = t.files.shortcutMoveUp;
    const row = screen.getByText(upLabel).parentElement as HTMLElement;
    const chip = within(row).getAllByRole('button')[0]!;

    fireEvent.click(chip);
    await pressKey(chip, 'Escape');
    expect(handlers.onChangeShortcuts).not.toHaveBeenCalled();

    fireEvent.click(chip);
    await pressKey(chip, 'j');
    expect(handlers.onChangeShortcuts).toHaveBeenCalledWith({
      ...DEFAULT_SHORTCUTS,
      moveUp: 'J',
    });
  });

  it('不允许改下载目录时整个字段不渲染（安卓沙盒固定路径）', () => {
    renderView({ canSetDownloadsDir: false });

    expect(document.getElementById('setting-downloads.dir')).toBeNull();
    // 其它字段照常出现
    expect(document.getElementById('setting-log.level')).not.toBeNull();
  });

  it('恢复全部键位写回默认映射', () => {
    const handlers = renderView({
      shortcuts: { ...DEFAULT_SHORTCUTS, moveUp: 'J' },
    });

    fireEvent.click(screen.getByRole('button', { name: t.settings.shortcutResetAll }));
    expect(handlers.onChangeShortcuts).toHaveBeenCalledWith(DEFAULT_SHORTCUTS);
  });

  it('桌面端通知开关默认关闭且不误显 Android 专属进度开关，点击切换后提交 notify_transfer_complete', async () => {
    const handlers = renderView({ canNotifyAndroidProgress: false });

    const completeSwitch = screen.getByRole('switch', { name: t.settings.notifyTransferCompleteLabel });
    expect(completeSwitch.getAttribute('aria-checked')).toBe('false');
    expect(screen.queryByRole('switch', { name: t.settings.notifyAndroidProgressLabel })).toBeNull();

    fireEvent.click(completeSwitch);
    await waitFor(() => expect(handlers.onSaveSettings).toHaveBeenCalledWith({ notify_transfer_complete: true }));
    expect(completeSwitch.getAttribute('aria-checked')).toBe('true');

    fireEvent.click(completeSwitch);
    await waitFor(() => expect(handlers.onSaveSettings).toHaveBeenCalledWith({ notify_transfer_complete: false }));
    expect(completeSwitch.getAttribute('aria-checked')).toBe('false');
  });

  it('Android 端开启/重新开启通知开关时允许再次请求系统通知权限，且双开关并发切换互不覆盖忙碌态', async () => {
    const requestNotificationPermission = vi.fn();
    const w = window as unknown as { mytgfsNative?: { requestNotificationPermission?: () => void } };
    w.mytgfsNative = { requestNotificationPermission };
    try {
      let resolveFirst!: () => void;
      let resolveSecond!: () => void;
      const firstPending = new Promise<void>((r) => {
        resolveFirst = r;
      });
      const secondPending = new Promise<void>((r) => {
        resolveSecond = r;
      });
      const onSaveSettings = vi
        .fn()
        .mockReturnValueOnce(firstPending)
        .mockReturnValueOnce(secondPending)
        .mockResolvedValue(undefined);

      renderView({ canNotifyAndroidProgress: true, onSaveSettings });

      const completeSwitch = screen.getByRole('switch', { name: t.settings.notifyTransferCompleteLabel });
      const progressSwitch = screen.getByRole('switch', { name: t.settings.notifyAndroidProgressLabel });

      // 快速连续点击两个开关：各自独立进入 disabled，不互相覆盖
      fireEvent.click(completeSwitch);
      fireEvent.click(progressSwitch);
      expect(completeSwitch.hasAttribute('disabled')).toBe(true);
      expect(progressSwitch.hasAttribute('disabled')).toBe(true);
      expect(requestNotificationPermission).toHaveBeenCalledTimes(2);

      // 第一个完成时，只释放第一个的 disabled，第二个仍保持 disabled
      resolveFirst();
      await waitFor(() => expect(completeSwitch.hasAttribute('disabled')).toBe(false));
      expect(progressSwitch.hasAttribute('disabled')).toBe(true);

      resolveSecond();
      await waitFor(() => expect(progressSwitch.hasAttribute('disabled')).toBe(false));

      // 关闭不请求权限；重新开启时允许再次请求系统通知权限
      fireEvent.click(progressSwitch);
      await waitFor(() => expect(onSaveSettings).toHaveBeenCalledWith({ notify_android_progress: false }));
      expect(requestNotificationPermission).toHaveBeenCalledTimes(2);

      fireEvent.click(progressSwitch);
      await waitFor(() => expect(onSaveSettings).toHaveBeenCalledWith({ notify_android_progress: true }));
      expect(requestNotificationPermission).toHaveBeenCalledTimes(3);
    } finally {
      delete w.mytgfsNative;
    }
  });

  it('下载时自动补全缺失缩略图开关默认开启，关闭提交 backfill_thumb_on_download=false，失败回滚并具备响应式保护类', async () => {
    const handlers = renderView({ canNotifyAndroidProgress: true });

    // schema 中同名的 downloads.backfill_thumb_on_download 不应在通用卡片重复渲染
    expect(document.getElementById('setting-downloads.backfill_thumb_on_download')).toBeNull();

    const backfillSwitch = screen.getByRole('switch', { name: t.settings.backfillThumbOnDownloadLabel });
    expect(backfillSwitch.getAttribute('aria-checked')).toBe('true');

    // 验证响应式保护类：左侧文字 min-w-0，右侧开关 shrink-0
    const backfillSwitchWrap = backfillSwitch.parentElement as HTMLElement;
    expect(backfillSwitchWrap.className).toContain('shrink-0');
    const backfillRow = backfillSwitchWrap.parentElement as HTMLElement;
    const backfillTextWrap = backfillRow.firstElementChild as HTMLElement;
    expect(backfillTextWrap.className).toContain('min-w-0');

    // NotificationsCard 左侧文字容器也具备 min-w-0 防止极窄屏幕溢出
    const notifySwitch = screen.getByRole('switch', { name: t.settings.notifyTransferCompleteLabel });
    const notifyRow = notifySwitch.parentElement!.parentElement as HTMLElement;
    expect((notifyRow.firstElementChild as HTMLElement).className).toContain('min-w-0');

    // 点击关闭提交 backfill_thumb_on_download: false
    fireEvent.click(backfillSwitch);
    await waitFor(() => expect(handlers.onSaveSettings).toHaveBeenCalledWith({ backfill_thumb_on_download: false }));
    expect(backfillSwitch.getAttribute('aria-checked')).toBe('false');

    // 保存失败时回滚状态并提示错误
    handlers.onSaveSettings.mockRejectedValueOnce(new Error('save failed'));
    fireEvent.click(backfillSwitch);
    await waitFor(() => expect(handlers.onNotifyError).toHaveBeenCalledWith('save failed'));
    expect(backfillSwitch.getAttribute('aria-checked')).toBe('false');
  });

  it('轻量模式仅桌面端渲染，默认关闭，切换提交 lightweight_mode 并支持失败回滚', async () => {
    const handlers = renderView({ canLightweightMode: true });

    // schema 中同名的 tray.lightweight_mode 不应在通用卡片重复渲染
    expect(document.getElementById('setting-tray.lightweight_mode')).toBeNull();

    const lwSwitch = screen.getByRole('switch', { name: t.settings.lightweightModeLabel });
    expect(lwSwitch.getAttribute('aria-checked')).toBe('false');

    fireEvent.click(lwSwitch);
    await waitFor(() => expect(handlers.onSaveSettings).toHaveBeenCalledWith({ lightweight_mode: true }));
    expect(lwSwitch.getAttribute('aria-checked')).toBe('true');

    // 保存失败时回滚回 true 并提示错误
    handlers.onSaveSettings.mockRejectedValueOnce(new Error('lw failed'));
    fireEvent.click(lwSwitch);
    await waitFor(() => expect(handlers.onNotifyError).toHaveBeenCalledWith('lw failed'));
    expect(lwSwitch.getAttribute('aria-checked')).toBe('true');

    // Android 端（canLightweightMode=false）完全不渲染轻量模式卡片
    cleanup();
    renderView({ canLightweightMode: false });
    expect(screen.queryByRole('switch', { name: t.settings.lightweightModeLabel })).toBeNull();
  });
});
