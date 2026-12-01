import { useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { FileUp, Upload } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import type { ChangeEvent } from 'react'
import { ImportRefused, importCSV } from './api'
import type { ImportReport, ImportRow } from './api'

const maxBytes = 5 * 1024 * 1024
const shownRows = 100

type Step =
  | { kind: 'idle' }
  | { kind: 'checking' | 'saving'; file: File }
  | { kind: 'preview'; file: File; report: ImportReport }
  | { kind: 'done'; report: ImportReport }
  | { kind: 'failed'; text: string; file?: File }

const outcomeText: Record<ImportRow['outcome'], string> = { add: '추가', duplicate: '이미 있음', invalid: '건너뜀' }
const columnNames: Record<string, string> = { platform: '플랫폼', rounds: '회차', cast: '출연' }

function failure(error: unknown) {
  if (error instanceof DOMException && error.name === 'AbortError') return ''
  if (error instanceof ImportRefused) {
    if (error.status === 401) return '로그인이 필요해요.'
    if (error.status === 413) return '파일이 너무 커요. 5MB까지 가져올 수 있어요.'
    if (error.detail) return error.detail
  }
  return '가져오지 못했어요. 아무것도 저장하지 않았어요. 연결을 확인하고 다시 해 주세요.'
}

function Summary({ report }: { report: ImportReport }) {
  const older = report.missing.filter((name) => name in columnNames)
  const rows = report.rows.slice(0, shownRows)
  return <>
    <dl className="import-counts">
      <div><dt>{report.committed ? '추가했어요' : '추가'}</dt><dd>{report.added}</dd></div>
      <div><dt>이미 있음</dt><dd>{report.duplicates}</dd></div>
      <div><dt>건너뜀</dt><dd>{report.invalid}</dd></div>
    </dl>
    {report.rounds > 0 && <p className="import-hint">2회차 이후 기록 {report.rounds}개도 함께 들어가요.</p>}
    {older.length > 0 && <p className="import-hint">
      예전 형식이라 {older.map((name) => columnNames[name]).join('·')} 열이 없어요. 없는 값은 비워 둬요.
    </p>}
    {report.ignored.length > 0 && <p className="import-hint">모르는 열은 읽지 않았어요: {report.ignored.join(', ')}</p>}
    {rows.length > 0 && <ul className="import-rows" aria-label="행별 결과">
      {rows.map((row) => <li key={`${row.line}-${row.outcome}`} data-outcome={row.outcome}>
        <span className="import-line">{row.line}행 · {outcomeText[row.outcome]}</span>
        <strong>{row.title || '제목 없음'}</strong>
        <span>{row.reason}</span>
      </li>)}
    </ul>}
    {report.rows.length > shownRows && <p className="import-hint">나머지 {report.rows.length - shownRows}행은 생략했어요.</p>}
  </>
}

// CSV import on the backup page: pick a file, preview (a dry run on the server), then save.
export function CsvImport({ online }: { online: boolean }) {
  const client = useQueryClient()
  const [step, setStep] = useState<Step>({ kind: 'idle' })
  const input = useRef<HTMLInputElement>(null)
  const abort = useRef<AbortController | null>(null)
  const inputId = useId()
  const headingId = useId()
  useEffect(() => () => abort.current?.abort(), [])

  const send = async (file: File, commit: boolean) => {
    abort.current?.abort()
    const controller = new AbortController()
    abort.current = controller
    setStep({ kind: commit ? 'saving' : 'checking', file })
    try {
      const report = await importCSV(file, commit, controller.signal)
      if (commit) {
        setStep({ kind: 'done', report })
        // The library, its details and statistics all read the new rows.
        void client.invalidateQueries()
      } else {
        setStep({ kind: 'preview', file, report })
      }
    } catch (error) {
      const text = failure(error)
      if (text) setStep({ kind: 'failed', text, file: commit ? file : undefined })
    }
  }
  const pick = (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0]
    event.target.value = ''
    if (!file) return
    if (file.size > maxBytes) { setStep({ kind: 'failed', text: '파일이 너무 커요. 5MB까지 가져올 수 있어요.' }); return }
    void send(file, false)
  }
  const reset = () => { abort.current?.abort(); setStep({ kind: 'idle' }); input.current?.focus() }
  const busy = step.kind === 'checking' || step.kind === 'saving'

  return <section className="settings-section csv-import" aria-labelledby={headingId}>
    <h2 id={headingId}><FileUp size={20} aria-hidden="true" /> CSV 가져오기</h2>
    <p className="settings-lead">이 앱에서 내보낸 CSV를 다시 들여와요. 예전 버전의 CSV도 돼요.</p>
    <ul className="import-rules">
      <li>먼저 미리 보고, 확인한 뒤 가져와요.</li>
      <li>이미 있는 작품(같은 출처·ID, 책은 같은 ISBN)은 건너뛰어요. 기존 기록은 바꾸거나 지우지 않아요.</li>
      <li>문제가 있는 행만 건너뛰고 나머지를 가져와요. 저장은 한 번에 처리돼서 중간에 실패하거나 취소되면 아무것도 바뀌지 않아요.</li>
      <li>CSV에는 포스터·줄거리·러닝타임·쪽수가 없어요. 작품 상세의 ⋯ 메뉴에서 ‘작품 정보 새로 받기’로 채울 수 있어요. 파일 속 링크는 열어 보지 않아요.</li>
      <li>UTF-8 CSV, 5MB·5,000행까지예요.</li>
    </ul>
    <div className="import-actions">
      <input ref={input} id={inputId} className="sr-only import-input" type="file" accept=".csv,text/csv" disabled={!online || busy} onChange={pick} />
      <label htmlFor={inputId} className="button import-pick" aria-disabled={!online || busy || undefined}>
        <Upload size={17} aria-hidden="true" /> {step.kind === 'idle' || step.kind === 'done' ? 'CSV 파일 고르기' : '다른 파일 고르기'}
      </label>
      {step.kind !== 'idle' && step.kind !== 'done' && 'file' in step && step.file && <span className="import-file">{step.file.name}</span>}
    </div>
    <div aria-live="polite">
      {step.kind === 'checking' && <p className="import-hint" role="status">파일을 확인하는 중…</p>}
      {step.kind === 'saving' && <p className="import-hint" role="status">가져오는 중…</p>}
      {step.kind === 'failed' && <p className="form-error" role="alert">{step.text}</p>}
      {step.kind === 'preview' && <>
        <p className="import-hint">미리 보기예요. 아직 저장하지 않았어요.</p>
        <Summary report={step.report} />
        <div className="import-confirm">
          <button type="button" className="primary-button" disabled={!online || step.report.added === 0} onClick={() => void send(step.file, true)}>
            {step.report.added > 0 ? `${step.report.added}개 가져오기` : '가져올 작품이 없어요'}
          </button>
          <button type="button" className="button" onClick={reset}>취소</button>
        </div>
      </>}
      {step.kind === 'done' && <>
        <p className="form-note" role="status">{step.report.added}개를 가져왔어요.</p>
        <Summary report={step.report} />
        <p className="import-hint"><Link to="/library">보관함에서 보기</Link></p>
      </>}
    </div>
  </section>
}
