import React, { useMemo, useState } from 'react';
import { AlertTriangle, List, Loader2 } from 'lucide-react';
import type { FileItem, Locale, ManageableChannel, VolumeInfo } from '../types';
import { listChannels as apiListChannels } from '../api';
import { collectRecursiveDeleteIds } from '../utils/fsLogic';
import { formatPlural, interpolate, type Translations } from '../utils/i18n';
import { errText } from '../utils/errorText';
import { FolderTree } from './FolderTree';
import { joinPath, targetPathText, validateEntryName } from './filesHelpers';
import { Modal } from './Modal';
import { Button, Input } from './ui';

/** 面板容器：统一圆角、卡片底色、最大高度与纵向布局 */
const PANEL_CLASS =
  'w-full max-w-md rounded-2xl surface-card shadow-2xl flex flex-col max-h-[calc(100dvh-2.5rem)] overflow-hidden';
const HEADER_CLASS = 'p-5 sm:p-6 pb-3 shrink-0 border-b border-zinc-200/60 dark:border-zinc-800/60';
const BODY_CLASS =
  'flex-1 min-h-0 overflow-y-auto custom-scrollbar p-5 sm:p-6 space-y-4 overscroll-contain';
const FOOTER_CLASS =
  'p-4 sm:p-5 pt-3 shrink-0 border-t border-zinc-200/60 dark:border-zinc-800/60 flex items-center justify-end gap-2 bg-zinc-50/50 dark:bg-zinc-900/50';

/** 卷名规则：字母/数字/下划线/连字符，1~32 位；与后端 config.ValidVolumeName 一致 */
const VOLUME_NAME_RE = /^[A-Za-z0-9_-]{1,32}$/;

// 按频道标题猜一个合法卷名；标题全是中文时回落 ch-<id>。
function suggestVolumeName(title: string, id: number): string {
  const cleaned = title
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 32);
  return cleaned || `ch-${id}`;
}

function Headline({
  id,
  title,
  description,
  icon,
  children,
}: {
  id: string;
  title: string;
  description?: string;
  icon?: React.ReactNode;
  children?: React.ReactNode;
}) {
  const heading = (
    <div>
      <h3 id={id} className="text-base font-semibold text-zinc-950 dark:text-white">
        {title}
      </h3>
      {description && (
        <p className="text-xs text-zinc-600 dark:text-zinc-400 leading-relaxed mt-1">{description}</p>
      )}
      {children}
    </div>
  );
  return icon ? (
    <div className={`${HEADER_CLASS} flex items-start gap-3`}>
      <div className="w-9 h-9 rounded-xl bg-red-500/10 text-red-600 dark:text-red-400 flex items-center justify-center shrink-0">
        {icon}
      </div>
      {heading}
    </div>
  ) : (
    <div className={HEADER_CLASS}>{heading}</div>
  );
}

const Body = ({ children }: { children: React.ReactNode }) => <div className={BODY_CLASS}>{children}</div>;
const Footer = ({ children }: { children: React.ReactNode }) => <div className={FOOTER_CLASS}>{children}</div>;
const Label = ({ htmlFor, children }: { htmlFor?: string; children: React.ReactNode }) => (
  <label htmlFor={htmlFor} className="block text-xs font-medium text-zinc-700 dark:text-zinc-300">
    {children}
  </label>
);
const Hint = ({ id, children }: { id?: string; children: React.ReactNode }) => (
  <p id={id} className="text-[11px] text-zinc-500 dark:text-zinc-400">
    {children}
  </p>
);
const ErrorText = ({ children }: { children: React.ReactNode }) => (
  <p role="alert" className="text-[11px] text-red-600 dark:text-red-400">
    {children}
  </p>
);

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
      <form onSubmit={handleSubmit} className={PANEL_CLASS}>
        <Headline id="modal-new-folder-title" title={t.files.modalNewFolderTitle} />
        <Body>
          <div className="space-y-1.5">
            <Label htmlFor="new-folder-name-input">{t.files.modalNewFolderLabel}</Label>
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
        </Body>
        <Footer>
          <Button type="button" variant="outline" onClick={onClose}>
            {t.files.cancel}
          </Button>
          <Button type="submit" variant="accent">
            {t.files.create}
          </Button>
        </Footer>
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
      <form onSubmit={handleSubmit} className={PANEL_CLASS}>
        <Headline id="modal-rename-move-title" title={t.files.modalRenameMoveTitle} />
        <Body>
          <div className="space-y-1.5">
            <Label htmlFor="rename-item-input">{t.files.modalRenameLabel}</Label>
            <Input
              id="rename-item-input"
              type="text"
              required
              value={editName}
              aria-invalid={Boolean(nameError)}
              onChange={(e) => setEditName(e.target.value)}
            />
            {nameError && <ErrorText>{nameError}</ErrorText>}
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
        </Body>
        <Footer>
          <Button type="button" variant="outline" onClick={onClose}>
            {t.files.cancel}
          </Button>
          <Button type="submit" variant="accent">
            {t.files.save}
          </Button>
        </Footer>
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
      <form onSubmit={handleSubmit} className={PANEL_CLASS}>
        <Headline id="modal-batch-move-title" title={t.files.modalBatchMoveTitle} />
        <Body>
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
        </Body>
        <Footer>
          <Button type="button" variant="outline" onClick={onClose}>
            {t.files.cancel}
          </Button>
          <Button type="submit" variant="accent">
            {t.files.confirm}
          </Button>
        </Footer>
      </form>
    </Modal>
  );
}

function VolumeFormDialog({
  t,
  canAttachVolume,
  canListChannels,
  onClose,
  onCreateVolume,
  onAttachVolume,
}: {
  t: Translations;
  canAttachVolume: boolean;
  canListChannels: boolean;
  onClose: () => void;
  onCreateVolume: (name: string, title: string) => void;
  onAttachVolume: (name: string, chatId: number) => void;
}) {
  const [mode, setMode] = useState<'create' | 'attach'>('create');
  const [newVolume, setNewVolume] = useState({ name: '', title: '' });
  const [volumeFormError, setVolumeFormError] = useState('');
  const [attachForm, setAttachForm] = useState({ name: '', chatId: '' });
  const [attachFormError, setAttachFormError] = useState('');
  const [channels, setChannels] = useState<ManageableChannel[]>([]);
  const [channelsState, setChannelsState] = useState<'idle' | 'loading' | 'ready' | 'error'>('idle');
  const [channelsError, setChannelsError] = useState('');

  const switchMode = (next: 'create' | 'attach') => {
    setMode(next);
    if (next === 'create') {
      setNewVolume({ name: '', title: '' });
      setVolumeFormError('');
    } else {
      setAttachForm({ name: '', chatId: '' });
      setAttachFormError('');
    }
  };

  const loadChannels = () => {
    setChannelsState('loading');
    setChannelsError('');
    apiListChannels()
      .then((res) => {
        setChannels(res.channels ?? []);
        setChannelsState('ready');
      })
      .catch((err) => {
        setChannelsError(errText(err));
        setChannelsState('error');
      });
  };

  const pickChannel = (ch: ManageableChannel) =>
    setAttachForm((v) => ({
      name: v.name || suggestVolumeName(ch.title, ch.id),
      chatId: String(ch.chat_id),
    }));

  const submitVolume = (e: React.FormEvent) => {
    e.preventDefault();
    if (mode === 'create') {
      const name = newVolume.name.trim();
      if (!VOLUME_NAME_RE.test(name)) return setVolumeFormError(t.volume.invalidName);
      onCreateVolume(name, newVolume.title.trim());
    } else {
      const name = attachForm.name.trim();
      const id = Number(attachForm.chatId.trim());
      if (!VOLUME_NAME_RE.test(name)) return setAttachFormError(t.volume.invalidName);
      if (!Number.isInteger(id) || id === 0) return setAttachFormError(t.volume.chatIdInvalid);
      onAttachVolume(name, id);
    }
    onClose();
  };

  return (
    <Modal onClose={onClose} labelledBy="modal-volume-title" panelClassName="w-full max-w-md">
      <form onSubmit={submitVolume} className={PANEL_CLASS}>
        <div className="p-5 sm:p-6 pb-3 shrink-0 border-b border-zinc-200/60 dark:border-zinc-800/60 space-y-1">
          <h3 id="modal-volume-title" className="text-base font-semibold text-zinc-950 dark:text-white">
            {mode === 'create' ? t.volume.createTitle : t.volume.attachTitle}
          </h3>
          <p className="text-xs text-zinc-500 dark:text-zinc-400">
            {mode === 'create' ? t.volume.createDesc : t.volume.attachDesc}
          </p>
          <div role="tablist" aria-label={t.volume.createTitle} className="flex gap-2 pt-1">
            {(
              [
                ['create', t.volume.createBtn, true],
                ['attach', t.volume.attachBtn, canAttachVolume],
              ] as const
            ).map(([m, label, shown]) =>
              shown ? (
                <button
                  key={m}
                  type="button"
                  role="tab"
                  aria-selected={mode === m}
                  onClick={() => switchMode(m)}
                  className={`px-3 py-1.5 rounded-lg text-xs font-medium transition-colors ${
                    mode === m
                      ? 'bg-sky-50 text-sky-700 dark:bg-sky-500/10 dark:text-sky-300'
                      : 'text-zinc-600 hover:bg-zinc-100 dark:text-zinc-300 dark:hover:bg-zinc-800/60'
                  }`}
                >
                  {label}
                </button>
              ) : null
            )}
          </div>
        </div>

        <Body>
          {mode === 'create' ? (
            <>
              <div className="space-y-1.5">
                <Label htmlFor="volume-name">{t.volume.nameLabel}</Label>
                <Input
                  id="volume-name"
                  required
                  autoFocus
                  dir="ltr"
                  pattern="[A-Za-z0-9_-]{1,32}"
                  aria-invalid={volumeFormError ? true : undefined}
                  aria-describedby="volume-name-hint"
                  value={newVolume.name}
                  onChange={(e) => {
                    setVolumeFormError('');
                    setNewVolume({ ...newVolume, name: e.target.value });
                  }}
                />
                <Hint id="volume-name-hint">{t.volume.nameHint}</Hint>
                {volumeFormError && <ErrorText>{volumeFormError}</ErrorText>}
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="volume-title">{t.volume.titleLabel}</Label>
                <Input
                  id="volume-title"
                  value={newVolume.title}
                  onChange={(e) => setNewVolume({ ...newVolume, title: e.target.value })}
                />
              </div>
            </>
          ) : (
            <>
              {canListChannels && (
                <div className="space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="text-xs font-medium">{t.volume.pickChannel}</span>
                    <Button type="button" variant="outline" onClick={loadChannels} disabled={channelsState === 'loading'}>
                      {channelsState === 'loading' ? (
                        <Loader2 className="w-3.5 h-3.5 animate-spin" />
                      ) : (
                        <List className="w-3.5 h-3.5" />
                      )}
                      <span>{t.volume.loadChannels}</span>
                    </Button>
                  </div>
                  {channelsState === 'error' && (
                    <p className="text-[11px] text-rose-500 break-words">
                      {t.volume.channelsFailed}: {channelsError}
                    </p>
                  )}
                  {channelsState === 'ready' && channels.length === 0 && <Hint>{t.volume.channelsEmpty}</Hint>}
                  {channels.length > 0 && (
                    <div
                      className="max-h-40 overflow-y-auto rounded-lg border border-zinc-200 dark:border-zinc-800 divide-y divide-zinc-200 dark:divide-zinc-800 custom-scrollbar"
                      role="listbox"
                      aria-label={t.volume.pickChannel}
                    >
                      {channels.map((ch) => {
                        const active = String(ch.chat_id) === attachForm.chatId;
                        return (
                          <button
                            key={ch.id}
                            type="button"
                            role="option"
                            aria-selected={active}
                            onClick={() => pickChannel(ch)}
                            className={`w-full text-left px-3 py-2 transition-colors ${
                              active ? 'bg-sky-50 dark:bg-sky-500/10' : 'hover:bg-zinc-50 dark:hover:bg-zinc-800/60'
                            }`}
                          >
                            <span className="block text-xs font-medium truncate text-zinc-900 dark:text-zinc-100">
                              {ch.title || ch.username || String(ch.id)}
                            </span>
                            <span className="block text-[11px] text-zinc-500 dark:text-zinc-400 truncate" dir="ltr">
                              {ch.chat_id}
                              {ch.username ? ` · @${ch.username}` : ''}
                              {ch.creator ? ' · owner' : ch.admin ? ' · admin' : ''}
                            </span>
                          </button>
                        );
                      })}
                    </div>
                  )}
                </div>
              )}
              <div className="space-y-1.5">
                <Label htmlFor="attach-volume-name">{t.volume.nameLabel}</Label>
                <Input
                  id="attach-volume-name"
                  required
                  autoFocus
                  dir="ltr"
                  pattern="[A-Za-z0-9_-]{1,32}"
                  aria-invalid={attachFormError ? true : undefined}
                  aria-describedby="attach-volume-name-hint"
                  value={attachForm.name}
                  onChange={(e) => {
                    setAttachFormError('');
                    setAttachForm({ ...attachForm, name: e.target.value });
                  }}
                />
                <Hint id="attach-volume-name-hint">{t.volume.nameHint}</Hint>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="attach-volume-chat">{t.volume.chatIdLabel}</Label>
                <Input
                  id="attach-volume-chat"
                  required
                  dir="ltr"
                  inputMode="numeric"
                  aria-invalid={attachFormError ? true : undefined}
                  aria-describedby="attach-volume-chat-hint"
                  value={attachForm.chatId}
                  onChange={(e) => {
                    setAttachFormError('');
                    setAttachForm({ ...attachForm, chatId: e.target.value });
                  }}
                />
                <Hint id="attach-volume-chat-hint">{t.volume.chatIdHint}</Hint>
                {attachFormError && <ErrorText>{attachFormError}</ErrorText>}
              </div>
            </>
          )}
        </Body>

        <Footer>
          <Button type="button" variant="outline" onClick={onClose}>
            {t.files.cancel}
          </Button>
          <Button type="submit" variant="accent">
            {mode === 'create' ? t.volume.createConfirm : t.volume.attachConfirm}
          </Button>
        </Footer>
      </form>
    </Modal>
  );
}

function DeleteVolumeDialog({
  t,
  locale,
  currentVolume,
  onClose,
  onDeleteVolume,
}: {
  t: Translations;
  locale: Locale;
  currentVolume: VolumeInfo;
  onClose: () => void;
  onDeleteVolume: (name: string) => void;
}) {
  const [input, setInput] = useState('');
  return (
    <Modal onClose={onClose} labelledBy="modal-delete-volume-title" panelClassName="w-full max-w-md">
      <div className={PANEL_CLASS}>
        <Headline
          id="modal-delete-volume-title"
          title={t.volume.deleteConfirmTitle}
          description={interpolate(t.volume.deleteConfirmDesc, { name: currentVolume.name }, locale)}
          icon={<AlertTriangle className="w-5 h-5" />}
        />
        <Body>
          <div className="space-y-1.5">
            <Label htmlFor="delete-volume-name">
              {interpolate(t.volume.typeToConfirm, { name: currentVolume.name }, locale)}
            </Label>
            <Input
              id="delete-volume-name"
              dir="ltr"
              autoFocus
              value={input}
              onChange={(e) => setInput(e.target.value)}
              placeholder={currentVolume.name}
            />
          </div>
        </Body>
        <Footer>
          <Button type="button" variant="outline" onClick={onClose}>
            {t.files.cancel}
          </Button>
          <Button
            type="button"
            variant="destructive"
            disabled={input.trim() !== currentVolume.name}
            onClick={() => {
              onDeleteVolume(currentVolume.name);
              onClose();
            }}
          >
            {t.volume.deleteConfirm}
          </Button>
        </Footer>
      </div>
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
          <div className={PANEL_CLASS}>
            <Headline id="modal-delete-confirm-title" title={t.files.modalConfirmDeleteTitle} />
            <Body>
              <p className="text-xs text-zinc-600 dark:text-zinc-400 leading-relaxed">{deleteDescription}</p>
            </Body>
            <Footer>
              <Button type="button" variant="outline" autoFocus onClick={p.onCloseDeleteConfirm}>
                {t.files.cancel}
              </Button>
              <Button type="button" variant="destructive" onClick={p.onConfirmDelete}>
                {t.files.deleteConfirmBtn}
              </Button>
            </Footer>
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
          <div className={PANEL_CLASS}>
            <Headline id="modal-rebuild-title" title={t.files.rebuildConfirmTitle} />
            <Body>
              <p className="text-xs text-zinc-600 dark:text-zinc-400 leading-relaxed">{t.files.rebuildConfirmDesc}</p>
            </Body>
            <Footer>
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
            </Footer>
          </div>
        </Modal>
      )}
    </>
  );
};
