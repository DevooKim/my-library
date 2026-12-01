import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { RefreshCw, Sparkles } from 'lucide-react'
import { useState } from 'react'
import type { CSSProperties } from 'react'
import { ApiError, generateReport, reportQuery, reportsQuery } from './api'
import type { GenerateReportResult, Report, ReportStats } from './api'
import { ArtLayer } from './artwork'
import { count, formatTime, periodTitle } from './period'

type Kind = NonNullable<GenerateReportResult['errorKind']>

const failureText: Record<Kind, string> = {
  invalid_output: '응답 형식이 맞지 않았어요.',
  truncated: '응답이 중간에 끊겼어요.',
  refused: '모델이 답하지 않았어요.',
  canceled: '요청이 취소됐어요.',
  timeout: '응답이 늦어요.',
  rate_limited: '요청이 많아요.',
  quota: '사용 한도를 넘었어요.',
  auth: 'AI 키를 확인해 주세요.',
  bad_request: '모델 설정을 확인해 주세요.',
  provider: 'AI 서버에 문제가 있어요.',
  network: 'AI 서버에 닿지 않아요.',
}

type Gen =
  | { period: string; kind: 'idle' }
  | { period: string; kind: 'busy' }
  | { period: string; kind: 'note'; state: 'empty' | 'disabled' | 'not_configured' }
  | { period: string; kind: 'error'; text: string }

const stars = (rating?: number) => rating ? `★${(rating / 2).toFixed(1)}` : ''

// The AI report of the period chosen in the stats toolbar. Every number on the
// card comes from the stored SQL snapshot (report.stats); the model only wrote
// the sentences. Making a report never changes records.
export function ReportPanel({ period, rounds, onPeriod }: { period: string; rounds?: number; onPeriod: (period: string) => void }) {
  const client = useQueryClient()
  const list = useQuery(reportsQuery)
  const report = useQuery(reportQuery(period))
  const [gen, setGen] = useState<Gen>({ period, kind: 'idle' })
  const current: Gen = gen.period === period ? gen : { period, kind: 'idle' }
  const busy = current.kind === 'busy'
  const availability = list.data?.availability
  const ready = availability === 'ready'
  const year = period.length === 4

  async function make() {
    const target = period
    setGen({ period: target, kind: 'busy' })
    try {
      const res = await generateReport(target)
      if (res.state === 'ok' && res.report) {
        client.setQueryData(reportQuery(target).queryKey, res.report)
        void client.invalidateQueries({ queryKey: reportsQuery.queryKey })
        setGen({ period: target, kind: 'idle' })
      } else if (res.state === 'failed') {
        setGen({ period: target, kind: 'error', text: failureText[res.errorKind ?? 'provider'] ?? failureText.provider })
      } else if (res.state === 'empty' || res.state === 'disabled' || res.state === 'not_configured') {
        if (res.state !== 'empty') void client.invalidateQueries({ queryKey: reportsQuery.queryKey })
        setGen({ period: target, kind: 'note', state: res.state })
      } else {
        setGen({ period: target, kind: 'error', text: '' })
      }
    } catch (error) {
      setGen({ period: target, kind: 'error', text: error instanceof ApiError && error.status === 409 ? '이미 다른 리포트를 만드는 중이에요. 잠시 뒤에 다시 해 주세요.' : '' })
    }
  }

  const stored = report.data
  const offState = current.kind === 'note' && current.state !== 'empty' ? current.state
    : availability === 'disabled' || availability === 'not_configured' ? availability : undefined
  const noRounds = rounds === 0 || (current.kind === 'note' && current.state === 'empty')
  const saved = (list.data?.reports ?? []).slice(0, 12)

  return <section className="report" aria-label="AI 리포트" aria-busy={busy || undefined}>
    {stored ? <ReportCard report={stored} canRemake={ready && !busy} busy={busy} onRemake={() => void make()} />
      : report.isError ? <div className="report-empty">
        <p role="alert">리포트를 불러오지 못했어요.</p>
        <button type="button" className="button" disabled={report.isFetching} onClick={() => void report.refetch()}>다시 시도</button>
      </div>
      : report.isPending ? <p className="report-empty report-loading" role="status">리포트를 불러오는 중…</p>
      : <div className="report-empty">
        <p className="eyebrow"><Sparkles size={14} aria-hidden="true" /> AI 리포트</p>
        <p>{noRounds ? `${year ? '이 해에' : '이 달에'} 끝낸 기록이 없어서 리포트를 만들 수 없어요.` : `${periodTitle(period)} 리포트가 아직 없어요.`}</p>
        {!noRounds && !offState && <button type="button" className="button report-make" disabled={!ready || busy} aria-busy={busy || undefined} onClick={() => void make()}>
          <Sparkles size={15} aria-hidden="true" />{busy ? '만드는 중…' : '리포트 만들기'}
        </button>}
      </div>}

    {busy && <p className="report-status" role="status">리포트를 만드는 중이에요. 1분쯤 걸릴 수 있어요.</p>}
    {offState && <div className="report-status" role="status">
      <p>{offState === 'disabled' ? 'AI가 꺼져 있어서 리포트를 만들 수 없어요.' : 'AI 설정이 부족해서 리포트를 만들 수 없어요.'}</p>
      <Link to="/settings">설정 보기</Link>
    </div>}
    {current.kind === 'error' && <div className="report-status error">
      <p role="alert">리포트를 만들지 못했어요. {current.text}</p>
      <button type="button" className="button" onClick={() => void make()}>다시 시도</button>
    </div>}

    {saved.length > 0 && <nav className="report-saved" aria-label="저장된 리포트">
      <span>저장된 리포트</span>
      <ul>
        {saved.map((item) => <li key={item.period}>
          <button type="button" aria-current={item.period === period ? 'true' : undefined} onClick={() => onPeriod(item.period)}>{periodTitle(item.period)}</button>
        </li>)}
      </ul>
    </nav>}
  </section>
}

function ReportCard({ report, canRemake, busy, onRemake }: { report: Report; canRemake: boolean; busy: boolean; onRemake: () => void }) {
  const stats: ReportStats = report.stats
  const { narrative } = report
  const year = report.unit === 'year'
  const best = stats.topWorks.find((work) => work.rating)
  const low = stats.lowWorks.find((work) => work.id !== best?.id)
  const art = stats.topWorks.filter((work) => work.rating).length > 0 ? stats.topWorks.filter((work) => work.rating) : stats.topWorks
  const tiles = art.length > 0 ? Array.from({ length: 18 }, (_, i) => art[i % art.length]).filter((work) => work !== undefined) : []
  const made = new Date(report.updatedAt)
  return <article className="report-card" aria-labelledby={`report-${report.period}`}>
    <div className="report-bg" aria-hidden="true">
      {tiles.map((work, i) => <div key={i} className="report-tile"
        style={/^#[0-9a-f]{6}$/i.test(work.color) ? { '--art-color': work.color } as CSSProperties : undefined}>
        <ArtLayer url={work.posterUrl ?? work.backdropUrl} />
      </div>)}
    </div>
    <div className="report-shade" aria-hidden="true" />
    <div className="report-in">
      <p className="report-kicker">{periodTitle(report.period)} 리포트</p>
      <h3 id={`report-${report.period}`} className="report-headline">{narrative.headline}<em className="report-src llm" title="AI가 쓴 문장">LLM</em></h3>
      <p className="report-persona">{year ? '올해의 너' : '이번 달의 너'} · <b>{narrative.persona}</b></p>
      <dl className="report-stats" aria-label="기록에서 계산한 숫자">
        <div><dt>회차</dt><dd>{count(stats.rounds)}</dd></div>
        <div><dt>시간</dt><dd>{formatTime(stats.timeSec)}</dd></div>
        <div><dt>평균 별점</dt><dd>{stats.avgStars != null ? stats.avgStars.toFixed(1) : '–'}</dd></div>
        <div><dt>★4.5 이상<em className="report-src sql" title="기록에서 SQL로 계산">SQL</em></dt><dd>{count(stats.highRated)}</dd></div>
      </dl>
      {(best || low) && <p className="report-best">
        {best && <span>최고 {stars(best.rating)} <b>{best.title}</b></span>}
        {low && <span>아쉬움 {stars(low.rating)} <b>{low.title}</b></span>}
      </p>}
      <p className="report-summary">{narrative.summary}</p>
      {narrative.highlights.length > 0 && <ul className="report-highlights">
        {narrative.highlights.map((line, i) => <li key={i}>{line}</li>)}
      </ul>}
      {narrative.keywords.length > 0 && <ul className="report-chips" aria-label="키워드">
        {narrative.keywords.map((word) => <li key={word}>#{word}</li>)}
      </ul>}
      <div className="report-foot">
        <p>숫자는 기록에서 계산했고, 문장은 AI가 썼어요.{!Number.isNaN(made.getTime()) && ` ${made.toLocaleDateString('ko-KR')} 만듦.`}</p>
        <button type="button" className="button report-make" disabled={!canRemake} aria-busy={busy || undefined} onClick={onRemake}>
          <RefreshCw size={15} aria-hidden="true" />{busy ? '만드는 중…' : '다시 만들기'}
        </button>
      </div>
    </div>
  </article>
}
