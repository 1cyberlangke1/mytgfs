// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { useToasts } from './useToasts';

describe('useToasts', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it('dismissToast clears the pending auto-dismiss timer', () => {
    const clearSpy = vi.spyOn(window, 'clearTimeout');
    const { result } = renderHook(() => useToasts());

    let id = '';
    act(() => {
      id = result.current.pushToast('done', 'success');
    });

    expect(result.current.toasts).toHaveLength(1);
    expect(vi.getTimerCount()).toBe(1);

    act(() => {
      result.current.dismissToast(id);
    });

    expect(clearSpy).toHaveBeenCalledTimes(1);
    expect(vi.getTimerCount()).toBe(0);
    expect(result.current.toasts).toHaveLength(0);

    act(() => {
      vi.advanceTimersByTime(5000);
    });
    expect(result.current.toasts).toHaveLength(0);
  });

  it('clears all remaining timers on unmount', () => {
    const clearSpy = vi.spyOn(window, 'clearTimeout');
    const { result, unmount } = renderHook(() => useToasts());

    act(() => {
      result.current.pushToast('first', 'success');
      result.current.pushToast('second', 'error');
      result.current.pushToast('loading', 'pending');
    });

    expect(vi.getTimerCount()).toBe(2);

    unmount();

    expect(clearSpy).toHaveBeenCalledTimes(2);
    expect(vi.getTimerCount()).toBe(0);
  });
});
