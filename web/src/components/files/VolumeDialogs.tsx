import React, { useState } from 'react';
import { AlertTriangle, List, Loader2 } from 'lucide-react';
import type { Locale, ManageableChannel, VolumeInfo } from '../../types';
import { listChannels as apiListChannels } from '../../api';
import { errText } from '../../utils/errorText';
import { interpolate, type Translations } from '../../utils/i18n';
import { Modal } from '../Modal';
import { Button, Input } from '../ui';
import {
  DIALOG_PANEL_CLASS,
  DialogBody,
  DialogErrorText,
  DialogFooter,
  DialogHeadline,
  DialogHint,
  DialogLabel,
} from './dialogPrimitives';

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

export function VolumeFormDialog({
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
      <form onSubmit={submitVolume} className={DIALOG_PANEL_CLASS}>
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

        <DialogBody>
          {mode === 'create' ? (
            <>
              <div className="space-y-1.5">
                <DialogLabel htmlFor="volume-name">{t.volume.nameLabel}</DialogLabel>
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
                <DialogHint id="volume-name-hint">{t.volume.nameHint}</DialogHint>
                {volumeFormError && <DialogErrorText>{volumeFormError}</DialogErrorText>}
              </div>
              <div className="space-y-1.5">
                <DialogLabel htmlFor="volume-title">{t.volume.titleLabel}</DialogLabel>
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
                  {channelsState === 'ready' && channels.length === 0 && (
                    <DialogHint>{t.volume.channelsEmpty}</DialogHint>
                  )}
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
                <DialogLabel htmlFor="attach-volume-name">{t.volume.nameLabel}</DialogLabel>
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
                <DialogHint id="attach-volume-name-hint">{t.volume.nameHint}</DialogHint>
              </div>
              <div className="space-y-1.5">
                <DialogLabel htmlFor="attach-volume-chat">{t.volume.chatIdLabel}</DialogLabel>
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
                <DialogHint id="attach-volume-chat-hint">{t.volume.chatIdHint}</DialogHint>
                {attachFormError && <DialogErrorText>{attachFormError}</DialogErrorText>}
              </div>
            </>
          )}
        </DialogBody>

        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            {t.files.cancel}
          </Button>
          <Button type="submit" variant="accent">
            {mode === 'create' ? t.volume.createConfirm : t.volume.attachConfirm}
          </Button>
        </DialogFooter>
      </form>
    </Modal>
  );
}

export function DeleteVolumeDialog({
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
      <div className={DIALOG_PANEL_CLASS}>
        <DialogHeadline
          id="modal-delete-volume-title"
          title={t.volume.deleteConfirmTitle}
          description={interpolate(t.volume.deleteConfirmDesc, { name: currentVolume.name }, locale)}
          icon={<AlertTriangle className="w-5 h-5" />}
        />
        <DialogBody>
          <div className="space-y-1.5">
            <DialogLabel htmlFor="delete-volume-name">
              {interpolate(t.volume.typeToConfirm, { name: currentVolume.name }, locale)}
            </DialogLabel>
            <Input
              id="delete-volume-name"
              dir="ltr"
              autoFocus
              value={input}
              onChange={(e) => setInput(e.target.value)}
              placeholder={currentVolume.name}
            />
          </div>
        </DialogBody>
        <DialogFooter>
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
        </DialogFooter>
      </div>
    </Modal>
  );
}
