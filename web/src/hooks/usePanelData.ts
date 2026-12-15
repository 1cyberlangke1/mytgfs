import { useCallback, useEffect, useRef, useState, type MutableRefObject } from 'react';
import type { AppSettings, ConnectionStatus, DownloadTask, FileItem, Locale, NavTab, TransferTask, VolumeInfo } from '../types';
import {
  fetchProgress,
  getSettings,
  getState,
  isAbortError,
  listFiles,
  type ApiFile,
  type ApiTransfer,
} from '../api';
import { pickActiveVolume } from '../utils/fsLogic';
import { interpolate, type Translations } from '../utils/i18n';
import { errText } from '../utils/errorText';
import { subscribePush } from '../events';
import { STORAGE_KEYS, loadFromStorage, urlParam } from '../utils/storage';
import {
  EMPTY_CAPS,
  EMPTY_SETTINGS,
  capsEqual,
  connOf,
  createTrailingThrottle,
  mapCaps,
  mergeSettings,
  queueFromServer,
  sampleServerDownloads,
  tasksEqual,
  toFileItem,
  volumesEqual,
} from './panelDataMappers';

export function usePanelData(p: {
  tRef: MutableRefObject<Translations>;
  localeRef: MutableRefObject<Locale>;
  setProblem: (key: string, text: string) => void;
  clearProblem: (key: string) => void;
  reloadDownloads: () => Promise<void>;
  activeTab?: NavTab;
  syncDownloadTasks?: (tasks: DownloadTask[]) => void;
}) {
  const { tRef, localeRef, setProblem, clearProblem, reloadDownloads, activeTab, syncDownloadTasks } = p;
  const initialVol = urlParam('vol') || loadFromStorage<string>(STORAGE_KEYS.activeVol, '');
  const [volumes, setVolumes] = useState<VolumeInfo[]>([]);
  const [files, setFiles] = useState<FileItem[]>([]);
  const [filesLoading, setFilesLoading] = useState(true);
  const [serverTransfers, setServerTransfers] = useState<TransferTask[]>([]);
  const [serverQueue, setServerQueue] = useState<TransferTask[]>([]);
  const [settings, setSettings] = useState<AppSettings>(EMPTY_SETTINGS);
  const [connectionStatus, setConnectionStatus] = useState<ConnectionStatus>('connecting');
  const [caps, setCaps] = useState(EMPTY_CAPS);
  const [loginReady, setLoginReady] = useState<boolean | null>(null);
  const [activeVolumeId, setActiveVolumeId] = useState<string>(initialVol);
  const [currentFolderId, setCurrentFolderId] = useState<string | null>(null);

  const mountedRef = useRef(true);
  const filesLoadedRef = useRef(false);
  const volumesRef = useRef<VolumeInfo[]>([]);
  const preferredVolume = useRef<string>(initialVol);
  const connRef = useRef<ConnectionStatus>('connecting');
  const onConnectedRef = useRef<() => void>(() => {});
  const downloadSpeed = useRef(new Map<string, { bytes: number; at: number }>());
  const restoredFolder = useRef<string | null>(null);
  const initialLoadRef = useRef<Promise<void> | null>(null);
  const initialLoadingRef = useRef(false);
  const connectCountRef = useRef(0);
  const dirtyRef = useRef({ status: false, progress: false, files: false, downloads: false, settings: false });
  const lastVisibleFlushRef = useRef(0);
  const activeTabRef = useRef<NavTab | undefined>(activeTab);
  activeTabRef.current = activeTab;
  const syncDownloadTasksRef = useRef(syncDownloadTasks);
  syncDownloadTasksRef.current = syncDownloadTasks;

  const stateCtrlRef = useRef<AbortController | null>(null);
  const stateSeqRef = useRef(0);
  const progressCtrlRef = useRef<AbortController | null>(null);
  const progressSeqRef = useRef(0);
  const settingsCtrlRef = useRef<AbortController | null>(null);
  const settingsSeqRef = useRef(0);
  const fileCtrlsRef = useRef(new Map<string, AbortController>());
  const fileSeqRef = useRef(new Map<string, number>());
  const fullFilesSeqRef = useRef(0);

  const selectVolume = useCallback((id: string) => {
    preferredVolume.current = id;
    setActiveVolumeId(id);
  }, []);

  const sampleDownloads = useCallback(
    (items: ApiTransfer[]): TransferTask[] => sampleServerDownloads(items, downloadSpeed.current),
    []
  );

  const reloadState = useCallback(async (): Promise<string[] | null> => {
    stateCtrlRef.current?.abort();
    const ctrl = new AbortController();
    stateCtrlRef.current = ctrl;
    const seq = ++stateSeqRef.current;
    try {
      const st = await getState(ctrl.signal);
      if (!mountedRef.current || seq !== stateSeqRef.current || ctrl.signal.aborted) return null;
      const names = st.volumes.map((v) => v.name);
      const nextVolumes = st.volumes.map((v) => ({ id: v.name, name: v.name, title: v.title ?? '', cover: v.cover ?? '' }));
      setVolumes((prev) => (volumesEqual(prev, nextVolumes) ? prev : nextVolumes));
      setActiveVolumeId((cur) => pickActiveVolume(preferredVolume.current, cur, names));
      const next = connOf(st.status);
      const prev = connRef.current;
      if (next === 'connected' && prev !== 'connected' && prev !== 'connecting') onConnectedRef.current();
      connRef.current = next;
      setConnectionStatus(next);
      const nextTransfers = sampleDownloads(st.status?.transfers ?? []);
      setServerTransfers((prev) => (tasksEqual(prev, nextTransfers) ? prev : nextTransfers));
      const nextQueue = (st.status?.queue ?? []).map(queueFromServer);
      setServerQueue((prev) => (tasksEqual(prev, nextQueue) ? prev : nextQueue));
      const nextCaps = mapCaps(st.caps);
      setCaps((prev) => (capsEqual(prev, nextCaps) ? prev : nextCaps));
      setLoginReady(typeof st.login_ready === 'boolean' ? st.login_ready : null);
      clearProblem('state');
      return names;
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current || seq !== stateSeqRef.current || ctrl.signal.aborted) return null;
      setProblem('state', interpolate(tRef.current.errors.state, { message: errText(err) }, localeRef.current));
      return null;
    } finally {
      if (stateCtrlRef.current === ctrl) stateCtrlRef.current = null;
    }
  }, [sampleDownloads, setProblem, clearProblem, tRef, localeRef]);

  const reloadProgress = useCallback(async () => {
    progressCtrlRef.current?.abort();
    const ctrl = new AbortController();
    progressCtrlRef.current = ctrl;
    const seq = ++progressSeqRef.current;
    try {
      const pg = await fetchProgress(ctrl.signal);
      if (!mountedRef.current || seq !== progressSeqRef.current || ctrl.signal.aborted) return;
      if (pg.state_code) {
        const next = connOf({ state_code: pg.state_code });
        const prev = connRef.current;
        if (next === 'connected' && prev !== 'connected' && prev !== 'connecting') onConnectedRef.current();
        connRef.current = next;
        setConnectionStatus(next);
      }
      const nextTransfers = sampleDownloads(pg.transfers ?? []);
      setServerTransfers((prev) => (tasksEqual(prev, nextTransfers) ? prev : nextTransfers));
      const nextQueue = (pg.queue ?? []).map(queueFromServer);
      setServerQueue((prev) => (tasksEqual(prev, nextQueue) ? prev : nextQueue));
      if (pg.downloadTasks !== undefined) {
        syncDownloadTasksRef.current?.(pg.downloadTasks);
      } else if (activeTabRef.current === 'downloads' && nextTransfers.length > 0) {
        void reloadDownloads();
      }
      clearProblem('state');
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current || seq !== progressSeqRef.current || ctrl.signal.aborted) return;
      setProblem('state', interpolate(tRef.current.errors.state, { message: errText(err) }, localeRef.current));
    } finally {
      if (progressCtrlRef.current === ctrl) progressCtrlRef.current = null;
    }
  }, [sampleDownloads, reloadDownloads, setProblem, clearProblem, tRef, localeRef]);

  useEffect(() => {
    volumesRef.current = volumes;
  }, [volumes]);

  const reloadFiles = useCallback(
    async (names?: string[]) => {
      const targets = names ?? volumesRef.current.map((v) => v.id);
      if (targets.length === 0) {
        setFilesLoading(false);
        return;
      }
      if (!filesLoadedRef.current) setFilesLoading(true);
      const isFull = !names;
      const fullSeq = isFull ? ++fullFilesSeqRef.current : fullFilesSeqRef.current;
      if (isFull) {
        for (const ctrl of fileCtrlsRef.current.values()) ctrl.abort();
        fileCtrlsRef.current.clear();
      }
      const reqSeqs = new Map<string, number>();
      const results = await Promise.all(
        targets.map(
          async (name): Promise<{ status: 'ok'; list: ApiFile[] } | { status: 'aborted' } | { status: 'error' }> => {
            fileCtrlsRef.current.get(name)?.abort();
            const ctrl = new AbortController();
            fileCtrlsRef.current.set(name, ctrl);
            const seq = (fileSeqRef.current.get(name) ?? 0) + 1;
            fileSeqRef.current.set(name, seq);
            reqSeqs.set(name, seq);
            try {
              const list = await listFiles(name, true, '/', ctrl.signal);
              if (!mountedRef.current || fileSeqRef.current.get(name) !== seq || ctrl.signal.aborted) {
                return { status: 'aborted' };
              }
              clearProblem(`files:${name}`);
              return { status: 'ok', list };
            } catch (err) {
              if (isAbortError(err) || !mountedRef.current || fileSeqRef.current.get(name) !== seq || ctrl.signal.aborted) {
                return { status: 'aborted' };
              }
              setProblem(
                `files:${name}`,
                interpolate(tRef.current.errors.files, { volume: name, message: errText(err) }, localeRef.current)
              );
              return { status: 'error' };
            } finally {
              if (fileCtrlsRef.current.get(name) === ctrl) fileCtrlsRef.current.delete(name);
            }
          }
        )
      );
      if (!mountedRef.current) return;
      const fresh = new Map<string, ApiFile[]>();
      const failed = new Set<string>();
      const aborted = new Set<string>();
      targets.forEach((name, i) => {
        const res = results[i]!;
        const latest = fileSeqRef.current.get(name) === reqSeqs.get(name);
        if (!latest || res.status === 'aborted') aborted.add(name);
        else if (res.status === 'ok') fresh.set(name, res.list);
        else failed.add(name);
      });
      if (fresh.size === 0 && failed.size === 0 && (!isFull || fullSeq !== fullFilesSeqRef.current)) {
        return;
      }
      const pruneRemoved = isFull && fullSeq === fullFilesSeqRef.current;
      const keepOld = (vol: string) =>
        fresh.has(vol) ? false : pruneRemoved ? failed.has(vol) || aborted.has(vol) : true;
      setFiles((prev) => [
        ...prev.filter((f) => keepOld(f.volumeId)),
        ...Array.from(fresh.values()).flat().map(toFileItem),
      ]);
      filesLoadedRef.current = true;
      setFilesLoading(false);
    },
    [setProblem, clearProblem, tRef, localeRef]
  );

  const reloadSettings = useCallback(async () => {
    settingsCtrlRef.current?.abort();
    const ctrl = new AbortController();
    settingsCtrlRef.current = ctrl;
    const seq = ++settingsSeqRef.current;
    try {
      const s = await getSettings(ctrl.signal);
      if (!mountedRef.current || seq !== settingsSeqRef.current || ctrl.signal.aborted) return;
      setSettings((prev) => mergeSettings(prev, s));
      clearProblem('settings');
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current || seq !== settingsSeqRef.current || ctrl.signal.aborted) return;
      setProblem('settings', interpolate(tRef.current.errors.settings, { message: errText(err) }, localeRef.current));
    } finally {
      if (settingsCtrlRef.current === ctrl) settingsCtrlRef.current = null;
    }
  }, [setProblem, clearProblem, tRef, localeRef]);

  useEffect(() => {
    mountedRef.current = true;
    const state = createTrailingThrottle(400, () => void reloadState());
    const progressR = createTrailingThrottle(400, () => void reloadProgress());
    const fileR = createTrailingThrottle(1000, () => void reloadFiles());
    const dl = createTrailingThrottle(400, () => void reloadDownloads());
    const isHidden = () => document.hidden === true || document.visibilityState === 'hidden';
    const fireState = () => (isHidden() ? (dirtyRef.current.status = true) : state.fire());
    const fireProgress = () => (isHidden() ? (dirtyRef.current.progress = true) : progressR.fire());
    const fireFiles = () => (isHidden() ? (dirtyRef.current.files = true) : fileR.fire());
    const fireDownloads = () => (isHidden() ? (dirtyRef.current.downloads = true) : dl.fire());
    const fireSettings = () => (isHidden() ? (dirtyRef.current.settings = true) : void reloadSettings());
    const refreshAll = () => {
      fireState();
      fireFiles();
      fireDownloads();
    };
    onConnectedRef.current = refreshAll;
    const ensureInitialLoad = () => {
      if (!initialLoadRef.current) {
        initialLoadingRef.current = true;
        initialLoadRef.current = (async () => {
          const names = await reloadState();
          if (names && names.length > 0) await reloadFiles(names);
          await reloadSettings();
        })().finally(() => {
          initialLoadingRef.current = false;
        });
      }
      return initialLoadRef.current;
    };

    const unsubscribe = subscribePush(
      {
        status: () => {
          clearProblem('events');
          refreshAll();
        },
        progress: () => {
          clearProblem('events');
          fireProgress();
        },
        config: () => {
          fireSettings();
          refreshAll();
        },
      },
      {
        onConnect: () => {
          connectCountRef.current += 1;
          if (connectCountRef.current === 1) void ensureInitialLoad();
          else refreshAll();
        },
        onError: () => setProblem('events', tRef.current.errors.connection),
      }
    );

    void ensureInitialLoad();

    const flushDirty = (): boolean => {
      if (isHidden()) return false;
      const d = dirtyRef.current;
      if (!d.status && !d.progress && !d.files && !d.downloads && !d.settings) return false;
      dirtyRef.current = { status: false, progress: false, files: false, downloads: false, settings: false };
      lastVisibleFlushRef.current = Date.now();
      if (d.settings) void reloadSettings();
      if (d.status) state.fire();
      else if (d.progress) progressR.fire();
      if (d.files) fileR.fire();
      if (d.downloads) dl.fire();
      return true;
    };
    const onVisibilityChange = () => void flushDirty();
    const onFocus = () => {
      if (isHidden() || flushDirty()) return;
      if (Date.now() - lastVisibleFlushRef.current < 1000) return;
      lastVisibleFlushRef.current = Date.now();
      state.fire();
      fileR.fire();
    };
    window.addEventListener('focus', onFocus);
    document.addEventListener('visibilitychange', onVisibilityChange);

    return () => {
      mountedRef.current = false;
      state.stop();
      progressR.stop();
      fileR.stop();
      dl.stop();
      window.removeEventListener('focus', onFocus);
      document.removeEventListener('visibilitychange', onVisibilityChange);
      unsubscribe();
      onConnectedRef.current = () => {};
      connectCountRef.current = 0;
      if (!initialLoadingRef.current) {
        stateCtrlRef.current?.abort();
        progressCtrlRef.current?.abort();
        settingsCtrlRef.current?.abort();
        for (const ctrl of fileCtrlsRef.current.values()) ctrl.abort();
        fileCtrlsRef.current.clear();
      }
    };
  }, [reloadState, reloadProgress, reloadFiles, reloadSettings, reloadDownloads, clearProblem, setProblem, tRef]);

  useEffect(() => {
    if (!activeVolumeId || files.length === 0) return;
    if (restoredFolder.current === activeVolumeId) return;
    restoredFolder.current = activeVolumeId;
    const saved = loadFromStorage<string | null>(`mytgfs_folder_${activeVolumeId}_v1`, null);
    if (saved && files.some((f) => f.id === saved && f.isDir && f.volumeId === activeVolumeId)) setCurrentFolderId(saved);
  }, [activeVolumeId, files]);

  useEffect(() => {
    if (!activeVolumeId || restoredFolder.current !== activeVolumeId) return;
    try {
      window.localStorage.setItem(`mytgfs_folder_${activeVolumeId}_v1`, JSON.stringify(currentFolderId));
    } catch {
      // ignore storage errors in private browsing mode
    }
  }, [activeVolumeId, currentFolderId]);

  return {
    volumes,
    files,
    filesLoading,
    settings,
    setSettings,
    caps,
    loginReady,
    connectionStatus,
    serverTransfers,
    serverQueue,
    setServerQueue,
    activeVolumeId,
    selectVolume,
    currentFolderId,
    setCurrentFolderId,
    reloadState,
    reloadFiles,
    reloadSettings,
    onConnectedRef,
  };
}
