import React, { useMemo, useState } from 'react';
import type { FileItem, Locale, VolumeInfo } from '../types';
import { collectRecursiveDeleteIds } from '../utils/fsLogic';
import { formatPlural, interpolate, type Translations } from '../utils/i18n';
import { errText } from '../utils/errorText';
import { FolderTree } from './FolderTree';
import { joinPath, targetPathText, validateEntryName } from './filesHelpers';
import { Modal } from './Modal';
import { Button, Input } from './ui';
import {
  DIALOG_PANEL_CLASS,
  DialogBody,
  DialogErrorText,
  DialogFooter,
  DialogHeadline,
  DialogLabel,
} from './files/dialogPrimitives';
import { DeleteVolumeDialog, VolumeFormDialog } from './files/VolumeDialogs';

function NewFolderDialog({
  t,
  onClose,
  onSubmit,
}: {
  t: Translations;
  onClose: () => void;
  onSubmit: (name: string) => boolean;
}) {
  const [name, setName] = useState('');
  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    if (onSubmit(name)) onClose();
  };
  return (
    <Modal onClose={onClose} labelledBy="modal-new-folder-title" panelClassName="w-full max-w-md">
      <form onSubmit={handleSubmit} className={DIALOG_PANEL_CLASS}>
        <DialogHeadline id="modal-new-folder-title" title={t.files.modalNewFolderTitle} />
        <DialogBody>
          <div className="space-y-1.5">
            <DialogLabel htmlFor="new-folder-name-input">{t.files.modalNewFolderLabel}</DialogLabel>
            <Input
              id="new-folder-name-input"
              type="text"
              required
              autoFocus
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={t.files.modalNewFolderPlaceholder}
            />
          </div>
        </DialogBody>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            {t.files.cancel}
          </Button>
          <Button type="submit" variant="accent">
            {t.files.create}
          </Button>
        </DialogFooter>
      </form>
    </Modal>
  );
}

function RenameMoveDialog({
  t,
  files,
  volumeDirectories,
  rootLabel,
  editingItem,
  onClose,
  onSubmit,
}: {
  t: Translations;
  files: FileItem[];
  volumeDirectories: FileItem[];
  rootLabel: string;
  editingItem: FileItem;
  onClose: () => void;
  onSubmit: (item: FileItem, name: string, targetFolderId: string | null) => void;
}) {
  const [editName, setEditName] = useState(editingItem.name);
  const [editTargetFolderId, setEditTargetFolderId] = useState<string | null>(editingItem.parentId);

  const disabledIds = useMemo(
    () => collectRecursiveDeleteIds(files, [editingItem.id]),
    [files, editingItem.id]
  );
  const nameError = validateEntryName(editName, editingItem, editTargetFolderId, files, t);

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = editName.trim();
    if (validateEntryName(trimmed, editingItem, editTargetFolderId, files, t)) return;
    onSubmit(editingItem, trimmed, editTargetFolderId);
    onClose();
  };

  return (
    <Modal onClose={onClose} labelledBy="modal-rename-move-title" panelClassName="w-full max-w-md">
      <form onSubmit={handleSubmit} className={DIALOG_PANEL_CLASS}>
        <DialogHeadline id="modal-rename-move-title" title={t.files.modalRenameMoveTitle} />
        <DialogBody>
          <div className="space-y-1.5">
            <DialogLabel htmlFor="rename-item-input">{t.files.modalRenameLabel}</DialogLabel>
            <Input
              id="rename-item-input"
              type="text"
              required
              value={editName}
              aria-invalid={Boolean(nameError)}
              onChange={(e) => setEditName(e.target.value)}
            />
            {nameError && <DialogErrorText>{nameError}</DialogErrorText>}
          </div>
          <div className="space-y-1.5">
            <span className="block text-xs font-medium text-zinc-700 dark:text-zinc-300">
              {t.files.moveTargetTree}
            </span>
            <FolderTree
              dirs={volumeDirectories}
              value={editTargetFolderId}
              onChange={setEditTargetFolderId}
              disabledIds={disabledIds}
              rootLabel={rootLabel}
              ariaLabel={t.files.modalMoveTargetLabel}
            />
            <p className="text-[11px] text-zinc-500 dark:text-zinc-400 font-mono" dir="ltr">
              {t.files.movePreview}:{' '}
              {joinPath(targetPathText(files, editingItem.volumeId, editTargetFolderId), editName.trim() || '…')}
            </p>
          </div>
        </DialogBody>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            {t.files.cancel}
          </Button>
          <Button type="submit" variant="accent">
            {t.files.save}
          </Button>
        </DialogFooter>
      </form>
    </Modal>
  );
}

function BatchMoveDialog({
  t,
  locale,
  files,
  volumeDirectories,
  activeVolumeId,
  initialTargetFolderId,
  selectedIds,
  rootLabel,
  onClose,
  onSubmit,
}: {
  t: Translations;
  locale: Locale;
  files: FileItem[];
  volumeDirectories: FileItem[];
  activeVolumeId: string;
  initialTargetFolderId: string | null;
  selectedIds: Set<string>;
  rootLabel: string;
  onClose: () => void;
  onSubmit: (targetFolderId: string | null) => void;
}) {
  const [targetFolderId, setTargetFolderId] = useState<string | null>(initialTargetFolderId);
  const disabledIds = useMemo(
    () => collectRecursiveDeleteIds(files, Array.from(selectedIds)),
    [files, selectedIds]
  );

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    onSubmit(targetFolderId);
    onClose();
  };

  return (
    <Modal onClose={onClose} labelledBy="modal-batch-move-title" panelClassName="w-full max-w-md">
      <form onSubmit={handleSubmit} className={DIALOG_PANEL_CLASS}>
        <DialogHeadline id="modal-batch-move-title" title={t.files.modalBatchMoveTitle} />
        <DialogBody>
          <div className="space-y-1.5">
            <span className="block text-xs font-medium text-zinc-700 dark:text-zinc-300">
              {t.files.moveTargetTree}
            </span>
            <FolderTree
              dirs={volumeDirectories}
              value={targetFolderId}
              onChange={setTargetFolderId}
              disabledIds={disabledIds}
              rootLabel={rootLabel}
              ariaLabel={t.files.modalMoveTargetLabel}
            />
            <p className="text-[11px] text-zinc-500 dark:text-zinc-400 font-mono" dir="ltr">
              {t.files.movePreview}: {targetPathText(files, activeVolumeId, targetFolderId)} ·{' '}
              {formatPlural(selectedIds.size, t.plurals.selectedItems, locale)}
            </p>
          </div>
        </DialogBody>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            {t.files.cancel}
          </Button>
          <Button type="submit" variant="accent">
            {t.files.confirm}
          </Button>
        </DialogFooter>
      </form>
    </Modal>
  );
}

interface FilesDialogsProps {
  t: Translations;
  locale: Locale;
  files: FileItem[];
  volumeDirectories: FileItem[];
  currentVolume?: VolumeInfo;
  activeVolumeId: string;
  showNewFolderModal: boolean;
  onCloseNewFolder: () => void;
  onSubmitNewFolder: (name: string) => boolean;
  editingItem: FileItem | null;
  onCloseEdit: () => void;
  onSubmitRenameMove: (item: FileItem, name: string, targetFolderId: string | null) => void;
  showBatchMoveModal: boolean;
  initialBatchTargetFolderId: string | null;
  selectedIds: Set<string>;
  onCloseBatchMove: () => void;
  onSubmitBatchMove: (targetFolderId: string | null) => void;
  deleteConfirmIds: string[] | null;
  onCloseDeleteConfirm: () => void;
  onConfirmDelete: () => void;
  showCreateVolume: boolean;
  canAttachVolume: boolean;
  canListChannels: boolean;
  onCloseCreateVolume: () => void;
  onCreateVolume: (name: string, title: string) => void;
  onAttachVolume: (name: string, chatId: number) => void;
  showDeleteVolume: boolean;
  onCloseDeleteVolume: () => void;
  onDeleteVolume: (name: string) => void;
  showRebuildConfirm: boolean;
  onCloseRebuildConfirm: () => void;
  onRebuildVolume?: (volumeId: string) => Promise<void>;
  rebuilding: boolean;
  setRebuilding: (busy: boolean) => void;
  onNotifyError: (msg: string) => void;
}

export const FilesDialogs: React.FC<FilesDialogsProps> = (p) => {
  const { t, locale, files, volumeDirectories, currentVolume } = p;
  const rootLabel = `/${currentVolume?.name ?? ''} (${t.files.rootCrumb})`;

  const deleteDescription =
    p.deleteConfirmIds && p.deleteConfirmIds.length > 0
      ? p.deleteConfirmIds.length === 1
        ? interpolate(
            t.files.modalConfirmDeleteDesc,
            { name: files.find((f) => f.id === p.deleteConfirmIds![0])?.name || '' },
            locale
          )
        : formatPlural(p.deleteConfirmIds.length, t.plurals.batchDeleteConfirm, locale)
      : '';

  return (
    <>
      {p.showNewFolderModal && (
        <NewFolderDialog t={t} onClose={p.onCloseNewFolder} onSubmit={p.onSubmitNewFolder} />
      )}

      {p.editingItem && (
        <RenameMoveDialog
          key={p.editingItem.id}
          t={t}
          files={files}
          volumeDirectories={volumeDirectories}
          rootLabel={rootLabel}
          editingItem={p.editingItem}
          onClose={p.onCloseEdit}
          onSubmit={p.onSubmitRenameMove}
        />
      )}

      {p.showBatchMoveModal && (
        <BatchMoveDialog
          t={t}
          locale={locale}
          files={files}
          volumeDirectories={volumeDirectories}
          activeVolumeId={p.activeVolumeId}
          initialTargetFolderId={p.initialBatchTargetFolderId}
          selectedIds={p.selectedIds}
          rootLabel={rootLabel}
          onClose={p.onCloseBatchMove}
          onSubmit={p.onSubmitBatchMove}
        />
      )}

      {p.deleteConfirmIds && p.deleteConfirmIds.length > 0 && (
        <Modal onClose={p.onCloseDeleteConfirm} labelledBy="modal-delete-confirm-title" panelClassName="w-full max-w-md">
          <div className={DIALOG_PANEL_CLASS}>
            <DialogHeadline id="modal-delete-confirm-title" title={t.files.modalConfirmDeleteTitle} />
            <DialogBody>
              <p className="text-xs text-zinc-600 dark:text-zinc-400 leading-relaxed">{deleteDescription}</p>
            </DialogBody>
            <DialogFooter>
              <Button type="button" variant="outline" autoFocus onClick={p.onCloseDeleteConfirm}>
                {t.files.cancel}
              </Button>
              <Button type="button" variant="destructive" onClick={p.onConfirmDelete}>
                {t.files.deleteConfirmBtn}
              </Button>
            </DialogFooter>
          </div>
        </Modal>
      )}

      {p.showCreateVolume && (
        <VolumeFormDialog
          t={t}
          canAttachVolume={p.canAttachVolume}
          canListChannels={p.canListChannels}
          onClose={p.onCloseCreateVolume}
          onCreateVolume={p.onCreateVolume}
          onAttachVolume={p.onAttachVolume}
        />
      )}

      {p.showDeleteVolume && currentVolume && (
        <DeleteVolumeDialog
          t={t}
          locale={locale}
          currentVolume={currentVolume}
          onClose={p.onCloseDeleteVolume}
          onDeleteVolume={p.onDeleteVolume}
        />
      )}

      {p.onRebuildVolume && p.showRebuildConfirm && (
        <Modal onClose={p.onCloseRebuildConfirm} labelledBy="modal-rebuild-title" panelClassName="w-full max-w-md">
          <div className={DIALOG_PANEL_CLASS}>
            <DialogHeadline id="modal-rebuild-title" title={t.files.rebuildConfirmTitle} />
            <DialogBody>
              <p className="text-xs text-zinc-600 dark:text-zinc-400 leading-relaxed">{t.files.rebuildConfirmDesc}</p>
            </DialogBody>
            <DialogFooter>
              <Button type="button" variant="outline" disabled={p.rebuilding} onClick={p.onCloseRebuildConfirm}>
                {t.files.cancel}
              </Button>
              <Button
                type="button"
                variant="destructive"
                disabled={p.rebuilding}
                onClick={async () => {
                  p.setRebuilding(true);
                  try {
                    await p.onRebuildVolume!(p.activeVolumeId);
                    p.onCloseRebuildConfirm();
                  } catch (err) {
                    // 失败时保留弹窗，让用户看得见是哪一步出错
                    p.onNotifyError(errText(err));
                  } finally {
                    p.setRebuilding(false);
                  }
                }}
              >
                {t.files.rebuildConfirm}
              </Button>
            </DialogFooter>
          </div>
        </Modal>
      )}
    </>
  );
};
