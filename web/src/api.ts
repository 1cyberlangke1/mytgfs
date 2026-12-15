// Re-export facade preserving all existing imports from './api'.
export { isAbortError, type ApiPathFailure } from './api/client';

export type {
  ApiCredentials,
  ApiFile,
  ApiIdentity,
  ApiQueueItem,
  ApiSettings,
  ApiState,
  ApiTransfer,
} from './api/types';

export {
  discardUpload,
  fileURL,
  listFiles,
  mkdir,
  moveItems,
  removeItems,
  thumbURL,
  uploadFile,
  UploadPaused,
  uploadPoster,
  type UploadResume,
} from './api/files';

export {
  attachVolume,
  cancelQueueJob,
  clearQueue,
  coverURL,
  createVolume,
  deleteVolume,
  fetchProgress,
  getState,
  listChannels,
  rebuildVolume,
  setCover,
  setVolumeTitle,
} from './api/volumes';

export {
  cancelDownload,
  getDownloads,
  localFileURL,
  openDownloadedFile,
  openDownloads,
  pauseDownload,
  removeDownload,
  resumeDownload,
  startDownload,
} from './api/downloads';

export {
  finishUserLogin,
  getAutostart,
  getCredentials,
  getIdentity,
  getSettings,
  loginBot,
  saveCredentials,
  saveSettings,
  setAutostart,
  startUserLogin,
} from './api/settings';

export {
  importFileNative,
  importFolderNative,
  pickCoverNative,
  type MytgfsNativeBridge,
} from './api/native';
