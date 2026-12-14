import { useCallback, useEffect, useRef, useState, type MutableRefObject } from 'react';
import type { AppSettings, ConnectionStatus, DownloadTask, FileCategory, FileItem, Locale, NavTab, TransferTask, VolumeInfo } from '../types';
import { fetchProgress, getSettings, getState, listFiles, type ApiFile, type ApiQueueItem, type ApiState, type ApiTransfer } from '../api';
import { inferFileCategory, pickActiveVolume } from '../utils/fsLogic';
import { interpolate, type Translations } from '../utils/i18n';
import { errText } from '../utils/errorText';
import { subscribePush } from '../events';
import { STORAGE_KEYS, loadFromStorage, urlParam } from '../utils/storage';

const EMPTY_SETTINGS: AppSettings = {
  schema: [],
  values: {},
  notify_transfer_complete: false,
  notify_android_progress: false,
  backfill_thumb_on_download: true,
};

const parseBool = (value: unknown): boolean => value === true || value === 'true';
const parseBoolDefaultTrue = (value: unknown): boolean =>
  value === undefined || value === null || value === '' ? true : value === true || value === 'true';

// toFileItem 把服务端条目转成前端展示结构。
const toFileItem = (f: ApiFile): FileItem => ({
  id: f.id,
  volumeId: f.volumeId,
  parentId: f.parentId,
  name: f.name,
  isDir: f.isDir,
  size: f.size,
  updatedAt: f.updatedAt,
  category: f.category as FileCategory,
  thumbnailUrl: f.thumbnailUrl,
  previewUrl: f.previewUrl,
});

// transferFromServer 把服务端下载进度转成传输任务（路径形如 vol:path）。
function transferFromServer(t: ApiTransfer, index: number): TransferTask {
  const at = t.path.indexOf(':');
  const volumeId = at > 0 ? t.path.slice(0, at) : '';
  const name = at > 0 ? t.path.slice(at + 1) : t.path;
  return {
    id: `dl-${index}-${t.path}`,
    fileName: name.split('/').pop() || name,
    volumeId,
    targetParentId: null,
    direction: 'download',
    size: t.total,
    transferredBytes: t.done,
    state: 'transferring',
    speedBps: 0,
    isChunkedResume: false,
    chunkSize: 0,
    currentChunk: 0,
    totalChunks: 0,
    createdAt: new Date().toISOString(),
    category: inferFileCategory(name, false),
    opKind: 'download',
  };
}

// queueFromServer 把服务端队列快照转成传输任务；已完成/失败/取消都按服务端状态显示。
function queueFromServer(q: ApiQueueItem, index: number): TransferTask {
  const raw = q.kind || 'upload';
  const opKind: TransferTask['opKind'] =
    raw === 'upload' || raw === 'copy' || raw === 'download'
      ? raw
      : raw === 'mkdir'
        ? 'mkdir'
        : raw === 'rename'
          ? 'rename'
          : raw === 'remove'
            ? 'remove'
            : 'other';
  const state: TransferTask['state'] =
    q.state === 'done'
      ? 'completed'
      : q.state === 'failed'
        ? 'failed'
        : q.state === 'cancelled'
          ? 'cancelled'
          : q.state === 'running'
            ? 'transferring'
            : 'queued';
  return {
    id: `q-${index}-${q.id}`,
    fileName: q.name.split('/').pop() || q.name,
    volumeId: q.volume || '',
    targetParentId: null,
    direction: opKind === 'download' ? 'download' : 'upload',
    size: q.size ?? 0,
    transferredBytes: q.done ?? 0,
    state,
    speedBps: 0,
    phase: 'remote',
    isChunkedResume: false,
    chunkSize: 0,
    currentChunk: 0,
    totalChunks: 0,
    createdAt: new Date().toISOString(),
    category: inferFileCategory(q.name, false),
    errorMessage: q.error,
    opKind,
    queueVolume: q.volume,
    queueJobId: q.id,
  };
}

const connOf = (st?: ApiState['status']): ConnectionStatus => {
  switch (st?.state_code) {
    case 'reconnecting':
      return 'reconnecting';
    case 'auth_lost':
      return 'invalid_credentials';
    case 'connecting':
    case 'starting':
      return 'connecting';
    default:
      return 'connected';
  }
};

// volumesEqual 判断两次卷摘要是否等价；等价时保留旧引用避免无效重渲染。
function volumesEqual(a: VolumeInfo[], b: VolumeInfo[]): boolean {
  if (a.length !== b.length) return false;
  return a.every((v, i) => {
    const n = b[i];
    return (
      !!n &&
      v.id === n.id &&
      v.name === n.name &&
      (v.title ?? '') === (n.title ?? '') &&
      (v.cover ?? '') === (n.cover ?? '')
    );
  });
}

// capsEqual 判断能力位对象是否等价（键固定，逐键比较布尔值）。
function capsEqual(
  a: Record<string, boolean>,
  b: Record<string, boolean>
): boolean {
  const keys = Object.keys(b);
  return keys.length === Object.keys(a).length && keys.every((k) => a[k] === b[k]);
}

// tasksEqual 判断两次服务端任务列表是否等价；createdAt 每次映射都变，故不参与比较。
function tasksEqual(a: TransferTask[], b: TransferTask[]): boolean {
  if (a.length !== b.length) return false;
  return a.every((t, i) => {
    const n = b[i];
    return (
      !!n &&
      t.id === n.id &&
      t.fileName === n.fileName &&
      t.volumeId === n.volumeId &&
      t.direction === n.direction &&
      t.size === n.size &&
      t.transferredBytes === n.transferredBytes &&
      t.state === n.state &&
      t.speedBps === n.speedBps &&
      t.errorMessage === n.errorMessage &&
      t.category === n.category &&
      t.opKind === n.opKind &&
      t.queueVolume === n.queueVolume &&
      t.queueJobId === n.queueJobId &&
      t.phase === n.phase
    );
  });
}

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
  const [caps, setCaps] = useState({
    createVolume: false,
    deleteVolume: false,
    attachVolume: false,
    listChannels: false,
    login: false,
    autostart: false,
    cover: false,
    rebuild: false,
  });
  const [loginReady, setLoginReady] = useState<boolean | null>(null);
  const [activeVolumeId, setActiveVolumeId] = useState<string>(initialVol);
  const [currentFolderId, setCurrentFolderId] = useState<string | null>(null);

  const filesLoadedRef = useRef(false);
  const volumesRef = useRef<VolumeInfo[]>([]);
  const preferredVolume = useRef<string>(initialVol);
  const connRef = useRef<ConnectionStatus>('connecting');
  const onConnectedRef = useRef<() => void>(() => {});
  const downloadSpeed = useRef(new Map<string, { bytes: number; at: number }>());
  const restoredFolder = useRef<string | null>(null);
  // initialLoadRef 是启动首拉的单飞承诺：onConnect 与 effect 首拉共用，只做一次
  const initialLoadRef = useRef<Promise<void> | null>(null);
  // connectCountRef 数 onConnect 次数：第一次是冷启动，后续才是重连
  const connectCountRef = useRef(0);
  // dirtyRef 是页面不可见期间攒下的待补拉标记，可见时合并补拉一次并清零
  const dirtyRef = useRef({ status: false, progress: false, files: false, downloads: false, settings: false });
  const lastVisibleFlushRef = useRef(0);
  const activeTabRef = useRef<NavTab | undefined>(activeTab);
  activeTabRef.current = activeTab;
  const syncDownloadTasksRef = useRef(syncDownloadTasks);
  syncDownloadTasksRef.current = syncDownloadTasks;

  const selectVolume = useCallback((id: string) => {
    preferredVolume.current = id;
    setActiveVolumeId(id);
  }, []);

  // 速度只看两次采样的字节差；stream 读取不算队列任务
  const sampleDownloads = useCallback((items: ApiTransfer[]): TransferTask[] => {
    const now = performance.now();
    const seen = new Set<string>();
    const out = items
      .filter((t) => t.kind !== 'stream')
      .map((t, i) => {
        const task = transferFromServer(t, i);
        seen.add(task.id);
        const prev = downloadSpeed.current.get(task.id);
        if (prev && now > prev.at && task.transferredBytes >= prev.bytes) {
          task.speedBps = ((task.transferredBytes - prev.bytes) * 1000) / (now - prev.at);
        }
        downloadSpeed.current.set(task.id, { bytes: task.transferredBytes, at: now });
        return task;
      });
    for (const id of downloadSpeed.current.keys()) if (!seen.has(id)) downloadSpeed.current.delete(id);
    return out;
  }, []);

  // reloadState 刷新卷摘要、能力位、连接状态与传输进度；失败写常驻横幅
  const reloadState = useCallback(async (): Promise<string[] | null> => {
    try {
      const st = await getState();
      const names = st.volumes.map((v) => v.name);
      const nextVolumes = st.volumes.map((v) => ({ id: v.name, name: v.name, title: v.title ?? '', cover: v.cover ?? '' }));
      setVolumes((prev) => (volumesEqual(prev, nextVolumes) ? prev : nextVolumes));
      setActiveVolumeId((cur) => pickActiveVolume(preferredVolume.current, cur, names));
      // 断线恢复才触发 onConnected 补拉；connecting→connected 是冷启动首次连接，
      // 初始拉取本身已覆盖，不触发可避免 getState/listFiles 重复拉取
      const next = connOf(st.status);
      const prev = connRef.current;
      if (next === 'connected' && prev !== 'connected' && prev !== 'connecting') onConnectedRef.current();
      connRef.current = next;
      setConnectionStatus(next);
      const nextTransfers = sampleDownloads(st.status?.transfers ?? []);
      setServerTransfers((prev) => (tasksEqual(prev, nextTransfers) ? prev : nextTransfers));
      const nextQueue = (st.status?.queue ?? []).map(queueFromServer);
      setServerQueue((prev) => (tasksEqual(prev, nextQueue) ? prev : nextQueue));
      const nextCaps = {
        createVolume: Boolean(st.caps?.createVolume),
        deleteVolume: Boolean(st.caps?.deleteVolume),
        attachVolume: Boolean(st.caps?.attachVolume),
        listChannels: Boolean(st.caps?.listChannels),
        login: Boolean(st.caps?.login),
        autostart: Boolean(st.caps?.autostart),
        cover: Boolean(st.caps?.cover),
        rebuild: Boolean(st.caps?.rebuild),
      };
      setCaps((prev) => (capsEqual(prev, nextCaps) ? prev : nextCaps));
      setLoginReady(typeof st.login_ready === 'boolean' ? st.login_ready : null);
      clearProblem('state');
      return names;
    } catch (err) {
      setProblem('state', interpolate(tRef.current.errors.state, { message: errText(err) }, localeRef.current));
      return null;
    }
  }, [sampleDownloads, setProblem, clearProblem]);

  // reloadProgress 走轻量 /api/progress：仅更新传输进度、队列与下载任务，避免在纯上传或非下载页扫描下载目录。
  const reloadProgress = useCallback(async () => {
    try {
      const pg = await fetchProgress();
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
      setProblem('state', interpolate(tRef.current.errors.state, { message: errText(err) }, localeRef.current));
    }
  }, [sampleDownloads, reloadDownloads, setProblem, clearProblem]);

  useEffect(() => {
    volumesRef.current = volumes;
  }, [volumes]);

  // reloadFiles 拉全部卷的完整条目（读本地索引，不进 Telegram）
  const reloadFiles = useCallback(
    async (names?: string[]) => {
      const targets = names ?? volumesRef.current.map((v) => v.id);
      if (targets.length === 0) {
        setFilesLoading(false);
        return;
      }
      // 骨架只在首次加载时占位，刷新不再重插
      if (!filesLoadedRef.current) setFilesLoading(true);
      const results = await Promise.all(
        targets.map(async (name): Promise<ApiFile[] | null> => {
          try {
            const list = await listFiles(name, true);
            clearProblem(`files:${name}`);
            return list;
          } catch (err) {
            setProblem(
              `files:${name}`,
              interpolate(tRef.current.errors.files, { volume: name, message: errText(err) }, localeRef.current)
            );
            return null;
          }
        })
      );
      const fresh = new Map<string, ApiFile[]>();
      const failed = new Set<string>();
      targets.forEach((name, i) => {
        const list = results[i];
        if (list) fresh.set(name, list);
        else failed.add(name);
      });
      // 单卷刷新时其它卷原样保留；全量刷新时只保留读失败的卷，已删卷随之消失
      const keepOld = (vol: string) => (fresh.has(vol) ? false : names ? true : failed.has(vol));
      setFiles((prev) => [...prev.filter((f) => keepOld(f.volumeId)), ...Array.from(fresh.values()).flat().map(toFileItem)]);
      filesLoadedRef.current = true;
      setFilesLoading(false);
    },
    [setProblem, clearProblem]
  );

  const reloadSettings = useCallback(async () => {
    try {
      const s = await getSettings();
      const values = s.values ?? {};
      setSettings((prev) => ({
        ...prev,
        schema: s.schema ?? [],
        values,
        notify_transfer_complete:
          typeof s.notify_transfer_complete === 'boolean'
            ? s.notify_transfer_complete
            : parseBool(values.notify_transfer_complete ?? values['notify.notify_transfer_complete']),
        notify_android_progress:
          typeof s.notify_android_progress === 'boolean'
            ? s.notify_android_progress
            : parseBool(values.notify_android_progress ?? values['notify.notify_android_progress']),
        backfill_thumb_on_download:
          typeof s.backfill_thumb_on_download === 'boolean'
            ? s.backfill_thumb_on_download
            : parseBoolDefaultTrue(
                values.backfill_thumb_on_download ??
                  values['downloads.backfill_thumb_on_download'] ??
                  values['thumb.backfill_thumb_on_download']
              ),
      }));
      clearProblem('settings');
    } catch (err) {
      setProblem('settings', interpolate(tRef.current.errors.settings, { message: errText(err) }, localeRef.current));
    }
  }, [setProblem, clearProblem]);

  // 事件驱动：服务端有变化才推送，前端收到后拉最新快照。突发合并用 trailing 定时器。
  useEffect(() => {
    const throttle = (ms: number, run: () => void) => {
      let timer = 0;
      let trailing = false;
      const fire = () => {
        if (timer !== 0) {
          trailing = true;
          return;
        }
        run();
        timer = window.setTimeout(() => {
          timer = 0;
          if (trailing) {
            trailing = false;
            fire();
          }
        }, ms);
      };
      return { fire, stop: () => window.clearTimeout(timer) };
    };
    const state = throttle(400, () => void reloadState());
    const progressR = throttle(400, () => void reloadProgress());
    const fileR = throttle(1000, () => void reloadFiles());
    const dl = throttle(400, () => void reloadDownloads());
    // 页面不可见时不发请求，只攒脏标记；回到可见时由 flushDirty 合并补拉
    const isHidden = () => document.hidden === true || document.visibilityState === 'hidden';
    const fireState = () => {
      if (isHidden()) dirtyRef.current.status = true;
      else state.fire();
    };
    const fireProgress = () => {
      if (isHidden()) dirtyRef.current.progress = true;
      else progressR.fire();
    };
    const fireFiles = () => {
      if (isHidden()) dirtyRef.current.files = true;
      else fileR.fire();
    };
    const fireDownloads = () => {
      if (isHidden()) dirtyRef.current.downloads = true;
      else dl.fire();
    };
    const fireSettings = () => {
      if (isHidden()) dirtyRef.current.settings = true;
      else void reloadSettings();
    };
    const refreshAll = () => {
      fireState();
      fireFiles();
      fireDownloads();
    };
    onConnectedRef.current = refreshAll;
    // ensureInitialLoad 是冷启动首拉的单飞入口：桌面端 onConnect 同步触发、
    // 网页端 ready 异步触发、effect 首拉都会走到这里，只执行一次
    const ensureInitialLoad = () => {
      if (!initialLoadRef.current) {
        initialLoadRef.current = (async () => {
          const names = await reloadState();
          if (names && names.length > 0) await reloadFiles(names);
          await reloadSettings();
        })();
      }
      return initialLoadRef.current;
    };

    const unsubscribe = subscribePush(
      {
        status: () => {
          clearProblem('events');
          refreshAll();
        },
        // 进度事件只走轻量 /api/progress：不重拉文件树，也不在纯上传或非下载页扫描下载目录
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
        // 第一次连接只是冷启动信号：走单飞首拉不重复请求；之后是重连，走全量刷新
        onConnect: () => {
          connectCountRef.current += 1;
          if (connectCountRef.current === 1) void ensureInitialLoad();
          else refreshAll();
        },
        // 断线时浏览器会一直静默重连；不提示的话用户会以为数据是实时的
        onError: () => setProblem('events', tRef.current.errors.connection),
      }
    );

    // 先订阅再首拉：订阅前发生的变化由这次拉取覆盖；与 onConnect 共用单飞承诺
    void ensureInitialLoad();

    // flushDirty 把不可见期间攒下的脏标记合并补拉一次并清零；无脏标记返回 false 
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
    const onVisibilityChange = () => {
      void flushDirty();
    };
    // focus 常紧随 visibilitychange：脏标记已被补拉清零后不要再拉一遍；
    // 无脏标记时保留原有的聚焦补拉（宿主 webview 可能晚于挂载才显示）
    const onFocus = () => {
      if (isHidden()) return;
      if (flushDirty()) return;
      if (Date.now() - lastVisibleFlushRef.current < 1000) return;
      lastVisibleFlushRef.current = Date.now();
      state.fire();
      fileR.fire();
    };
    window.addEventListener('focus', onFocus);
    document.addEventListener('visibilitychange', onVisibilityChange);

    return () => {
      state.stop();
      progressR.stop();
      fileR.stop();
      dl.stop();
      window.removeEventListener('focus', onFocus);
      document.removeEventListener('visibilitychange', onVisibilityChange);
      unsubscribe();
      onConnectedRef.current = () => {};
      // StrictMode 模拟卸载会保留 ref：连接计数清零，使重挂后的首次 onConnect
      // 仍走单飞首拉入口；initialLoadRef 故意不清，重挂复用同一承诺不重复拉取。
      connectCountRef.current = 0;
    };
  }, [reloadState, reloadProgress, reloadFiles, reloadSettings]);

  // 记住每个卷上次停留的目录：刷新后回到原处；目录已被删则回根。
  useEffect(() => {
    if (!activeVolumeId || files.length === 0) return;
    if (restoredFolder.current === activeVolumeId) return;
    restoredFolder.current = activeVolumeId;
    const saved = loadFromStorage<string | null>(`mytgfs_folder_${activeVolumeId}_v1`, null);
    if (saved && files.some((f) => f.id === saved && f.isDir && f.volumeId === activeVolumeId)) setCurrentFolderId(saved);
  }, [activeVolumeId, files]);

  useEffect(() => {
    // 恢复完成前不要用初始的 null 覆盖已保存的目录
    if (!activeVolumeId || restoredFolder.current !== activeVolumeId) return;
    try {
      window.localStorage.setItem(`mytgfs_folder_${activeVolumeId}_v1`, JSON.stringify(currentFolderId));
    } catch {
      // 隐私模式禁用存储时忽略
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
