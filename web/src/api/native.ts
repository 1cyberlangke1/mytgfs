import { ApiError } from './client';

// Android native picker bridge injected on window.mytgfsNative.
export interface MytgfsNativeBridge {
  pickFileImport?: (this: MytgfsNativeBridge, v: string, d: string) => void;
  pickFolderImport?: (this: MytgfsNativeBridge, v: string, d: string) => void;
  pickCover?: (this: MytgfsNativeBridge, vol: string) => void;
}

let activeImportPromise: Promise<{ uploaded: number; failed: number; failedNames: string[] }> | null = null;
let activeCoverPromise: Promise<boolean> | null = null;

function nativeImport(
  zone: 'file' | 'folder',
  volume: string,
  dir: string
): Promise<{ uploaded: number; failed: number; failedNames: string[] }> {
  if (activeImportPromise) return activeImportPromise;
  const promise = new Promise<{ uploaded: number; failed: number; failedNames: string[] }>((resolve, reject) => {
    const w = window as unknown as {
      mytgfsNative?: MytgfsNativeBridge;
      _mytgfsFileImport?: (uploaded: number, failed: number, failedNames?: string[]) => void;
      _mytgfsFolderImport?: (uploaded: number, failed: number, failedNames?: string[]) => void;
    };
    const native = w.mytgfsNative;
    const hasMethod =
      zone === 'file' ? typeof native?.pickFileImport === 'function' : typeof native?.pickFolderImport === 'function';
    if (!native || !hasMethod) {
      reject(new ApiError('native picker unavailable', 0));
      return;
    }
    let settled = false;
    const cleanup = () => {
      delete w._mytgfsFileImport;
      delete w._mytgfsFolderImport;
    };
    const done = (uploaded: number, failed: number, failedNames?: string[]) => {
      if (settled) return;
      settled = true;
      cleanup();
      resolve({ uploaded, failed, failedNames: failedNames ?? [] });
    };
    try {
      if (zone === 'file') {
        w._mytgfsFileImport = (uploaded, failed, failedNames) => done(uploaded, failed, failedNames);
        native.pickFileImport!(volume, dir);
      } else {
        w._mytgfsFolderImport = (uploaded, failed, failedNames) => done(uploaded, failed, failedNames);
        native.pickFolderImport!(volume, dir);
      }
    } catch (err) {
      if (!settled) {
        settled = true;
        cleanup();
        reject(err);
      }
    }
  }).finally(() => {
    if (activeImportPromise === promise) activeImportPromise = null;
  });
  activeImportPromise = promise;
  return promise;
}

export const importFileNative = (volume: string, dir: string) => nativeImport('file', volume, dir);

export const importFolderNative = (volume: string, dir: string) => nativeImport('folder', volume, dir);

export function pickCoverNative(volume: string): Promise<boolean> {
  if (activeCoverPromise) return activeCoverPromise;
  const promise = new Promise<boolean>((resolve, reject) => {
    const w = window as unknown as {
      mytgfsNative?: MytgfsNativeBridge;
      _mytgfsCoverPicked?: (ok: boolean) => void;
    };
    const native = w.mytgfsNative;
    if (typeof native?.pickCover !== 'function') {
      reject(new ApiError('native cover picker unavailable', 0));
      return;
    }
    let settled = false;
    const cleanup = () => {
      delete w._mytgfsCoverPicked;
    };
    const done = (ok: boolean) => {
      if (settled) return;
      settled = true;
      cleanup();
      resolve(ok);
    };
    try {
      w._mytgfsCoverPicked = (ok) => done(ok);
      native.pickCover(volume);
    } catch (err) {
      if (!settled) {
        settled = true;
        cleanup();
        reject(err);
      }
    }
  }).finally(() => {
    if (activeCoverPromise === promise) activeCoverPromise = null;
  });
  activeCoverPromise = promise;
  return promise;
}
