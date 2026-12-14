import React, { useEffect, useState } from 'react';
import { CheckCircle2, Loader2, RefreshCw, ShieldCheck, UserRound } from 'lucide-react';
import {
  finishUserLogin,
  getCredentials,
  getIdentity,
  loginBot,
  saveCredentials,
  startUserLogin,
} from '../../api';
import type { ApiCredentials, ApiIdentity } from '../../api';
import { errText } from '../../utils/errorText';
import { interpolate, type Translations } from '../../utils/i18n';
import { Button, Input } from '../ui';

/** 已保存密钥的占位：输入框里显示它表示不修改 */
const ACCOUNT_MASK = '********';
type Busy = '' | 'save' | 'bot' | 'code' | 'finish' | 'check';

/** AccountController 是凭证/登录状态的契约（AccountCard 内部使用） */
type AccountController = ReturnType<typeof useAccount>;

function useAccount({
  t,
  onNotify,
}: {
  t: Translations;
  onNotify: (msg: string, kind: 'success' | 'error') => void;
}) {
  const a = t.account;
  const [creds, setCreds] = useState<ApiCredentials | null>(null);
  const [apiId, setApiId] = useState('');
  const [apiHash, setApiHash] = useState(ACCOUNT_MASK);
  const [botToken, setBotToken] = useState(ACCOUNT_MASK);
  const [busy, setBusy] = useState<Busy>('');
  const [botIdentity, setBotIdentity] = useState<ApiIdentity | null>(null);
  const [userIdentity, setUserIdentity] = useState<ApiIdentity | null>(null);
  const [phone, setPhone] = useState('');
  const [codeHash, setCodeHash] = useState('');
  const [code, setCode] = useState('');
  const [password, setPassword] = useState('');
  const [needPassword, setNeedPassword] = useState(false);

  const applyCreds = (st: ApiCredentials) => {
    setCreds(st);
    setApiId(st.api_id > 0 ? ACCOUNT_MASK : '');
    setApiHash(st.api_hash_set ? ACCOUNT_MASK : '');
    setBotToken(st.bot_token_set ? ACCOUNT_MASK : '');
  };
  const refresh = () => getCredentials().then(applyCreds).catch(() => setCreds(null));
  useEffect(() => {
    void refresh();
  }, []);

  // 已保存的凭证够不够登录：后端只认盘上的 config.toml + 密钥文件
  const savedReady = Boolean(creds?.api_id && creds?.api_hash_set);
  // 输入框里刚填、还没保存的也算：点登录会先自动落盘再继续
  const fillingReady =
    apiId !== ACCOUNT_MASK && Number(apiId) > 0 && apiHash !== ACCOUNT_MASK && apiHash.trim() !== '';
  const loginReady = savedReady || fillingReady;

  const body = () => ({
    api_id: apiId === ACCOUNT_MASK ? 0 : Number(apiId) || 0,
    api_hash: apiHash === ACCOUNT_MASK ? '' : apiHash.trim(),
    bot_token: botToken === ACCOUNT_MASK ? '' : botToken.trim(),
  });
  // 登录前先把输入框里的凭证落盘：安卓全新安装没有 config.toml
  const ensureCreds = async () => {
    const b = body();
    if (!b.api_id && !b.api_hash && !b.bot_token) return;
    applyCreds((await saveCredentials(b)).status);
  };

  const saveCreds = () => {
    setBusy('save');
    saveCredentials(body())
      .then((res) => {
        applyCreds(res.status);
        onNotify(a.saved, 'success');
      })
      .catch((err) => onNotify(errText(err), 'error'))
      .finally(() => setBusy(''));
  };
  const doBotLogin = () => {
    setBusy('bot');
    const token = botToken === ACCOUNT_MASK ? '' : botToken.trim();
    ensureCreds()
      .then(() => loginBot(token))
      .then((res) => {
        setBotIdentity(res.user);
        setBotToken('');
        onNotify(interpolate(a.loggedIn, { name: res.user.username || res.user.name }), 'success');
        refresh();
      })
      .catch((err) => onNotify(errText(err), 'error'))
      .finally(() => setBusy(''));
  };
  const doSendCode = () => {
    setBusy('code');
    ensureCreds()
      .then(() => startUserLogin(phone.trim()))
      .then((res) => {
        setCodeHash(res.phone_code_hash);
        onNotify(a.codeSent, 'success');
      })
      .catch((err) => onNotify(errText(err), 'error'))
      .finally(() => setBusy(''));
  };
  const doFinishLogin = () => {
    setBusy('finish');
    ensureCreds()
      .then(() =>
        finishUserLogin({
          phone: phone.trim(),
          code: code.trim(),
          phone_code_hash: codeHash,
          password: needPassword ? password : undefined,
        })
      )
      .then((res) => {
        if (res.need_password) {
          setNeedPassword(true);
          onNotify(a.needPasswordHint, 'error');
          return;
        }
        setUserIdentity(res.user);
        setCode('');
        setPassword('');
        setCodeHash('');
        setNeedPassword(false);
        onNotify(interpolate(a.loggedIn, { name: res.user.username || res.user.name }), 'success');
        refresh();
      })
      .catch((err) => onNotify(errText(err), 'error'))
      .finally(() => setBusy(''));
  };
  // checkIdentity 只有点了才连 Telegram，避免每次进设置页都建连接
  const checkIdentity = (kind: 'bot' | 'user') => {
    setBusy('check');
    getIdentity(kind)
      .then((res) => (kind === 'bot' ? setBotIdentity(res.user) : setUserIdentity(res.user)))
      .catch((err) => onNotify(errText(err), 'error'))
      .finally(() => setBusy(''));
  };

  return {
    creds,
    apiId,
    setApiId,
    apiHash,
    setApiHash,
    botToken,
    setBotToken,
    busy,
    botIdentity,
    userIdentity,
    phone,
    setPhone,
    codeHash,
    code,
    setCode,
    password,
    setPassword,
    needPassword,
    loginReady,
    saveCreds,
    doBotLogin,
    doSendCode,
    doFinishLogin,
    checkIdentity,
  };
}

function CredentialsCard({ t, account }: { t: Translations; account: AccountController }) {
  const a = t.account;
  const field = (
    id: string,
    label: string,
    value: string,
    onChange: (v: string) => void,
    extra: { type?: string; placeholder?: string; inputMode?: 'numeric' | 'tel'; hint?: string; span?: boolean }
  ) => (
    <div className={`space-y-1.5 ${extra.span ? 'md:col-span-2' : ''}`}>
      <label htmlFor={id} className="block text-xs font-medium">
        {label}
      </label>
      <Input
        id={id}
        type={extra.type ?? 'password'}
        dir="ltr"
        inputMode={extra.inputMode}
        autoComplete="off"
        placeholder={extra.placeholder}
        value={value}
        onFocus={(e) => e.currentTarget.select()}
        onChange={(e) => onChange(e.target.value)}
      />
      {extra.hint && <p className="text-[11px] text-zinc-500 dark:text-zinc-400">{extra.hint}</p>}
    </div>
  );
  return (
    <section className="surface-card rounded-2xl p-6 space-y-4">
      <h2 className="text-sm font-semibold text-zinc-950 dark:text-white">{a.credentials}</h2>
      <div className="grid grid-cols-1 md:grid-cols-2 gap-5">
        {field('acc-api-id', a.apiId, account.apiId, account.setApiId, { inputMode: 'numeric', hint: a.apiIdHint })}
        {field('acc-api-hash', a.apiHash, account.apiHash, account.setApiHash, { placeholder: a.apiHashEmpty })}
        {field('acc-bot-token', a.botToken, account.botToken, account.setBotToken, {
          placeholder: a.botTokenEmpty,
          hint: a.botTokenHint,
          span: true,
        })}
      </div>
      <div className="flex items-center justify-end">
        <Button type="button" variant="accent" onClick={account.saveCreds} disabled={account.busy !== ''}>
          {account.busy === 'save' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <ShieldCheck className="w-3.5 h-3.5" />}
          <span>{a.save}</span>
        </Button>
      </div>
    </section>
  );
}

function LoginCard({ t, account }: { t: Translations; account: AccountController }) {
  const a = t.account;
  const identityText = (idn: ApiIdentity | null, hasSession: boolean | undefined) =>
    idn ? `@${idn.username || '—'} · ${idn.name || ''}`.trim() : hasSession ? a.checkHint : a.notLoggedIn;

  return (
    <section className="surface-card rounded-2xl p-6 space-y-5">
      <h2 className="text-sm font-semibold text-zinc-950 dark:text-white">{a.login}</h2>
      {!account.loginReady && <p className="text-[11px] text-amber-600 dark:text-amber-400">{a.credentialsRequired}</p>}

      <div className="space-y-2">
        <div className="flex items-center justify-between gap-3">
          <span className="text-xs font-medium">{a.botStatus}</span>
          <Button type="button" variant="ghost" onClick={() => account.checkIdentity('bot')} disabled={account.busy !== ''}>
            <RefreshCw className={`w-3.5 h-3.5 ${account.busy === 'check' ? 'animate-spin' : ''}`} />
            <span>{a.check}</span>
          </Button>
        </div>
        <p className="text-xs text-zinc-500 dark:text-zinc-400 break-all">
          {identityText(account.botIdentity, account.creds?.bot_session)}
        </p>
        {account.creds?.bot_session && !account.botIdentity && (
          <p className="text-[11px] text-zinc-500 dark:text-zinc-400">{a.botLoginHint}</p>
        )}
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="outline"
            onClick={account.doBotLogin}
            disabled={account.busy !== '' || !account.loginReady}
          >
            {account.busy === 'bot' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <UserRound className="w-3.5 h-3.5" />}
            <span>{a.botLogin}</span>
          </Button>
        </div>
      </div>

      <div className="border-t border-zinc-200/80 dark:border-zinc-800/80 pt-5 space-y-3">
        <div className="flex items-center justify-between gap-3">
          <span className="text-xs font-medium">{a.userStatus}</span>
          <Button type="button" variant="ghost" onClick={() => account.checkIdentity('user')} disabled={account.busy !== ''}>
            <RefreshCw className={`w-3.5 h-3.5 ${account.busy === 'check' ? 'animate-spin' : ''}`} />
            <span>{a.check}</span>
          </Button>
        </div>
        <p className="text-xs text-zinc-500 dark:text-zinc-400 break-all">
          {identityText(account.userIdentity, account.creds?.user_session)}
        </p>

        <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div className="space-y-1.5">
            <label htmlFor="acc-phone" className="block text-xs font-medium">
              {a.phone}
            </label>
            <Input
              id="acc-phone"
              dir="ltr"
              inputMode="tel"
              placeholder={a.phonePlaceholder}
              value={account.phone}
              onChange={(e) => account.setPhone(e.target.value)}
            />
          </div>
          <div className="flex items-end">
            <Button
              type="button"
              variant="outline"
              onClick={account.doSendCode}
              disabled={account.busy !== '' || !account.phone.trim() || !account.loginReady}
            >
              {account.busy === 'code' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <ShieldCheck className="w-3.5 h-3.5" />}
              <span>{a.sendCode}</span>
            </Button>
          </div>
        </div>

        {account.codeHash !== '' && (
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <div className="space-y-1.5">
              <label htmlFor="acc-code" className="block text-xs font-medium">
                {a.code}
              </label>
              <Input
                id="acc-code"
                dir="ltr"
                inputMode="numeric"
                placeholder={a.codePlaceholder}
                value={account.code}
                onChange={(e) => account.setCode(e.target.value)}
              />
            </div>
            {account.needPassword && (
              <div className="space-y-1.5">
                <label htmlFor="acc-2fa" className="block text-xs font-medium">
                  {a.twofa}
                </label>
                <Input
                  id="acc-2fa"
                  type="password"
                  dir="ltr"
                  autoComplete="off"
                  placeholder={a.twofaPlaceholder}
                  value={account.password}
                  onChange={(e) => account.setPassword(e.target.value)}
                />
              </div>
            )}
            <div className="md:col-span-2 flex items-center gap-2">
              <Button
                type="button"
                variant="accent"
                onClick={account.doFinishLogin}
                disabled={account.busy !== '' || !account.code.trim() || !account.loginReady}
              >
                {account.busy === 'finish' ? (
                  <Loader2 className="w-3.5 h-3.5 animate-spin" />
                ) : (
                  <CheckCircle2 className="w-3.5 h-3.5" />
                )}
                <span>{a.submitLogin}</span>
              </Button>
              <span className="text-[11px] text-zinc-500 dark:text-zinc-400">{a.userLoginHint}</span>
            </div>
          </div>
        )}
      </div>
    </section>
  );
}

export const AccountCard: React.FC<{
  t: Translations;
  onNotify: (msg: string, kind: 'success' | 'error') => void;
}> = ({ t, onNotify }) => {
  const account = useAccount({ t, onNotify });
  return (
    <div className="stagger space-y-6">
      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-4">
        <h2 className="text-lg font-semibold tracking-tight text-zinc-950 dark:text-white">{t.account.title}</h2>
      </div>
      <CredentialsCard t={t} account={account} />
      <LoginCard t={t} account={account} />
    </div>
  );
};
