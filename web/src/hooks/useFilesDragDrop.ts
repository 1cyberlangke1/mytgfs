import { useCallback, useState, type DragEvent, type RefObject } from 'react';
import type { FileItem } from '../types';
import { canMoveItemsToFolder } from '../utils/fsLogic';
import { collectDroppedFiles } from '../utils/dropEntries';
import type { UploadSource } from '../utils/uploadPlan';

/** Internal drag payload MIME type to distinguish in-app moves from OS file uploads. */
const DRAG_MIME = 'application/x-mytgfs-ids';

interface UseFilesDragDropParams {
  files: FileItem[];
  activeVolumeId: string;
  currentFolderId: string | null;
  selectedIdsRef: RefObject<Set<string>>;
  dropReadFailedMsg: string;
  onUploadSources: (sources: UploadSource[], volumeId: string, parentId: string | null) => void;
  onMoveItems: (itemIds: string[], targetParentId: string | null) => void;
  onNotifyError: (msg: string) => void;
}

export function useFilesDragDrop(p: UseFilesDragDropParams) {
  const {
    files,
    activeVolumeId,
    currentFolderId,
    selectedIdsRef,
    dropReadFailedMsg,
    onUploadSources,
    onMoveItems,
    onNotifyError,
  } = p;

  const [dropTargetId, setDropTargetId] = useState<string | null>(null);

  const clearDropTarget = useCallback(() => setDropTargetId(null), []);

  const onContainerDragOver = useCallback((e: DragEvent<HTMLDivElement>) => {
    // Only accept external OS files on the container; internal drags are handled by rows and breadcrumbs.
    if (e.dataTransfer.types.includes('Files')) e.preventDefault();
  }, []);

  const onDropFiles = useCallback(
    (e: DragEvent<HTMLDivElement>) => {
      if (e.dataTransfer.types.includes(DRAG_MIME)) return;
      e.preventDefault();
      void collectDroppedFiles(e.dataTransfer)
        .then((sources) => {
          if (sources.length > 0) onUploadSources(sources, activeVolumeId, currentFolderId);
        })
        .catch(() => onNotifyError(dropReadFailedMsg));
    },
    [activeVolumeId, currentFolderId, dropReadFailedMsg, onNotifyError, onUploadSources]
  );

  const onDragStartItem = useCallback(
    (e: DragEvent, item: FileItem) => {
      const curSelected = selectedIdsRef.current;
      const ids = curSelected.has(item.id) ? Array.from(curSelected) : [item.id];
      e.dataTransfer.setData(DRAG_MIME, JSON.stringify(ids));
      e.dataTransfer.effectAllowed = 'move';
    },
    [selectedIdsRef]
  );

  const onFolderDragOver = useCallback((e: DragEvent, folderId: string) => {
    if (!e.dataTransfer.types.includes(DRAG_MIME)) return;
    e.preventDefault();
    e.stopPropagation();
    e.dataTransfer.dropEffect = 'move';
    setDropTargetId(folderId);
  }, []);

  const onFolderDrop = useCallback(
    (e: DragEvent, folderId: string | null) => {
      if (!e.dataTransfer.types.includes(DRAG_MIME)) return;
      e.preventDefault();
      e.stopPropagation();
      setDropTargetId(null);
      let ids: string[] = [];
      try {
        ids = JSON.parse(e.dataTransfer.getData(DRAG_MIME)) as string[];
      } catch {
        return;
      }
      if (ids.length > 0 && (!folderId || canMoveItemsToFolder(files, ids, folderId))) {
        onMoveItems(ids, folderId);
      }
    },
    [files, onMoveItems]
  );

  return {
    dropTargetId,
    clearDropTarget,
    onContainerDragOver,
    onDropFiles,
    onDragStartItem,
    onFolderDragOver,
    onFolderDragLeave: clearDropTarget,
    onFolderDrop,
  };
}
