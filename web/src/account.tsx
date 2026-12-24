import { useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate, useSearch } from '@tanstack/react-router'
import { Archive, Download, FileJson, FileSpreadsheet, KeyRound, LogOut, Settings, UserRound, WifiOff } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import type { FormEvent } from 'react'
import { fetchSession, login, logout, notifyUnauthorized, safeNext, SessionUnavailable, sessionQuery, waitText } from './auth'
import type { LoginResult } from './auth'
import { CsvImport } from './csv-import'
import { useDismiss } from './popover'
import { endSession, resetPrivateState, useOnline, useResetWhenSignedOut, useSession } from './session'

const loginMessages = {
  expired: '로그인이 만료됐어요. 다시 로그인해 주세요.',
  logout: '로그아웃했어요.',
} as const

function loginError(result: Exclude<LoginResult, { ok: true }>, wait: number | undefined) {
  switch (result.kind) {
    case 'wrong': return '비밀번호가 맞지 않아요.'
    case 'limited': return `시도가 너무 많아요. ${waitText(wait)}에 다시 해 주세요.`
    case 'offline': return '서버에 연결할 수 없어요. 네트워크를 확인해 주세요.'
    case 'server': return '서버에 문제가 있어요. 잠시 뒤에 다시 해 주세요.'
  }
}

export function LoginPage() {
  const { next, reason } = useSearch({ from: '/login' })
  const client = useQueryClient()
  const navigate = useNavigate()
  const { state } = useSession()
  // The route can still render the old page for a moment while leaving it; clear again once this page is up.
  useResetWhenSignedOut(state === 'anon')
  const online = useOnline()
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<Exclude<LoginResult, { ok: true }>>()
  const [wait, setWait] = useState<number>()
  const input = useRef<HTMLInputElement>(null)
  const target = safeNext(next)

  useEffect(() => { if (state === 'authed') void navigate({ href: target, replace: true }) }, [state, target, navigate])
  // Limited: count down, then let the user try again.
  useEffect(() => {
    if (!wait || wait < 0) return
    const timer = window.setTimeout(() => setWait(wait - 1), 1000)
    return () => window.clearTimeout(timer)
  }, [wait])

  const limited = failure?.kind === 'limited' && (wait ?? 0) > 0
  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (busy || limited || !password) return
    setBusy(true)
    setFailure(undefined)
    const result = await login(password)
    setBusy(false)
    if (result.ok) {
      setPassword('')
      // Stale data from a previous user must never show; the new session starts clean.
      resetPrivateState(client)
      client.setQueryData(sessionQuery.queryKey, { authenticated: true })
      return
    }
    setFailure(result)
    if (result.kind === 'limited') setWait(result.retryAfter ?? 30)
    if (result.kind === 'wrong') { setPassword(''); input.current?.focus() }
  }
  const notice = reason ? loginMessages[reason] : undefined
  const message = failure && (failure.kind !== 'limited' || limited) ? loginError(failure, wait) : undefined
  return <main id="content" className="login-page">
    <form className="login-card" onSubmit={(event) => void submit(event)}>
      <h1><KeyRound size={26} aria-hidden="true" /> my-library</h1>
      <p className="login-lead">비밀번호를 입력하면 내 보관함이 열려요.</p>
      {notice && !message && <p className="form-note" role="status">{notice}</p>}
      {!online && <p className="form-note" role="status"><WifiOff size={16} aria-hidden="true" /> 오프라인이에요. 연결한 뒤 로그인해 주세요.</p>}
      <label className="field" htmlFor="password">비밀번호</label>
      <input ref={input} id="password" name="password" type="password" autoComplete="current-password" required autoFocus
        value={password} onChange={(event) => setPassword(event.target.value)} aria-invalid={failure?.kind === 'wrong' || undefined}
        aria-describedby={message ? 'login-error' : undefined} />
      {message && <p id="login-error" className="form-error" role="alert">{message}</p>}
      <button type="submit" className="primary-button" disabled={busy || limited || !password}>{busy ? '확인하는 중…' : '로그인'}</button>
    </form>
  </main>
}

// The shell is cached, but the library itself needs the server. Say so instead of showing an empty app.
export function ServerNeeded({ retry }: { retry: () => void }) {
  const online = useOnline()
  useEffect(() => {
    window.addEventListener('online', retry)
    return () => window.removeEventListener('online', retry)
  }, [retry])
  return <main id="content" className="login-page">
    <div className="login-card" role="alert">
      <h1><WifiOff size={26} aria-hidden="true" /> 연결이 필요해요</h1>
      <p className="login-lead">{online ? '서버에 연결할 수 없어요. 서버가 켜져 있는지, 같은 네트워크인지 확인해 주세요.' : '오프라인이에요. 인터넷에 연결하면 다시 열 수 있어요.'}</p>
      <button type="button" className="primary-button" onClick={retry}>다시 시도</button>
    </div>
  </main>
}

export function OfflineBanner() {
  const online = useOnline()
  const client = useQueryClient()
  const wasOffline = useRef(false)
  useEffect(() => {
    if (!online) { wasOffline.current = true; return }
    if (wasOffline.current) { wasOffline.current = false; void client.invalidateQueries() }
  }, [online, client])
  if (online) return null
  return <p className="offline-banner" role="status"><WifiOff size={16} aria-hidden="true" /> 오프라인이에요. 저장과 불러오기는 연결된 뒤에 돼요.</p>
}

export function AccountMenu() {
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [failed, setFailed] = useState(false)
  const root = useRef<HTMLDivElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const panelId = useId()
  const close = () => { setOpen(false); setFailed(false) }
  useDismiss(open, close, root, trigger)
  const signOut = async () => {
    setFailed(false)
    if (await logout()) endSession(client, 'logout')
    else setFailed(true)
  }
  return <div className="account-menu" ref={root}>
    <button type="button" ref={trigger} className="account-trigger" aria-label="계정 메뉴" aria-expanded={open}
      aria-controls={open ? panelId : undefined} onClick={() => setOpen(!open)}>
      <UserRound size={18} aria-hidden="true" /><span>계정</span>
    </button>
    {open && <div className="options-panel menu-panel" id={panelId}>
      <Link to="/settings" state={{ fromApp: true }} onClick={close}><Settings size={16} aria-hidden="true" /> 설정</Link>
      <Link to="/backup" state={{ fromApp: true }} onClick={close}><Archive size={16} aria-hidden="true" /> 백업·내보내기</Link>
      <button type="button" onClick={() => void signOut()}><LogOut size={16} aria-hidden="true" /> 로그아웃</button>
      {failed && <p className="form-error" role="alert">로그아웃하지 못했어요. 연결을 확인해 주세요.</p>}
    </div>}
  </div>
}

const downloads = [
  { href: '/api/backup', icon: Archive, title: '백업 ZIP', note: '기록 DB와 이미지를 한 파일로 묶어요. 복원할 때 이 파일을 써요.', wait: '이미지가 많으면 준비에 시간이 걸려요. 한 번에 하나만 받을 수 있어요.' },
  { href: '/api/export.json', icon: FileJson, title: 'JSON', note: '작품, 기록, 태그를 읽기 쉬운 형태로 내보내요.' },
  { href: '/api/export.csv', icon: FileSpreadsheet, title: 'CSV', note: '작품마다 한 줄이에요. 스프레드시트에서 열어요.' },
] as const

type DownloadState = { href: string; kind: 'started' | 'offline' }

export function BackupPage() {
  const online = useOnline()
  const [state, setState] = useState<DownloadState>()
  // A plain link would show the raw 401 page after expiry, so confirm the session first.
  const start = async (href: string) => {
    setState(undefined)
    try {
      const session = await fetchSession()
      if (!session.authenticated) { notifyUnauthorized(); return }
    } catch (error) {
      if (error instanceof SessionUnavailable) { setState({ href, kind: 'offline' }); return }
      throw error
    }
    const link = document.createElement('a')
    link.href = href
    link.download = ''
    document.body.append(link)
    link.click()
    link.remove()
    setState({ href, kind: 'started' })
  }
  return <div className="shell library-page backup-page">
    <h1>백업·내보내기</h1>
    <p className="login-lead">내 기록을 파일로 받아 둬요. 파일은 이 기기에만 저장돼요.</p>
    {!online && <p className="form-note" role="status"><WifiOff size={16} aria-hidden="true" /> 서버에 연결해야 받을 수 있어요.</p>}
    <ul className="download-list">
      {downloads.map(({ href, icon: Icon, title, note, ...rest }) => <li key={href} className="download-item">
        <Icon size={24} aria-hidden="true" />
        <div>
          <h2>{title}</h2>
          <p>{note}</p>
          {'wait' in rest && <p className="download-hint">{rest.wait}</p>}
          {state?.href === href && (state.kind === 'started'
            ? <p className="form-note" role="status">받기를 시작했어요. 브라우저의 다운로드 목록을 확인해 주세요.</p>
            : <p className="form-error" role="alert">서버에 연결할 수 없어 받지 못했어요.</p>)}
        </div>
        <button type="button" className="button" disabled={!online} onClick={() => void start(href)} aria-label={`${title} 내려받기`}>
          <Download size={17} aria-hidden="true" /> 받기
        </button>
      </li>)}
    </ul>
    <CsvImport online={online} />
  </div>
}
