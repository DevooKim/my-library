import { useQuery } from '@tanstack/react-query'
import { ChevronLeft, ChevronRight } from 'lucide-react'
import type { ReactNode } from 'react'
import { statsQuery } from './api'
import type { Stats } from './api'
import { workLabels } from './library'

// Same bounds as the server: the exclusive end date must keep a four-digit year.
const minYear = 1000
const maxYear = 9998
const periodPattern = /^(\d{4})(?:-(0[1-9]|1[0-2]))?$/
const weekdays = ['일', '월', '화', '수', '목', '금', '토']

export interface StatsSearch { period?: string }

// The router parses ?period=2026 as a number, so a bare year arrives as one.
export function validStatsPeriod(raw: unknown): string | undefined {
  const value = typeof raw === 'number' && Number.isInteger(raw) ? String(raw) : raw
  if (typeof value !== 'string') return undefined
  const match = periodPattern.exec(value)
  if (!match) return undefined
  const year = Number(match[1])
  return year >= minYear && year <= maxYear ? value : undefined
}

const pad = (value: number) => String(value).padStart(2, '0')

// The viewer's local month, not UTC: late evening on the last day still belongs to that month.
export function currentMonth(now = new Date()) {
  return `${now.getFullYear()}-${pad(now.getMonth() + 1)}`
}

function parse(period: string) {
  return { year: Number(period.slice(0, 4)), month: period.length > 4 ? Number(period.slice(5, 7)) : undefined }
}

function shift(period: string, delta: number) {
  const { year, month } = parse(period)
  if (month === undefined) return String(year + delta)
  const index = year * 12 + month - 1 + delta
  return `${Math.floor(index / 12)}-${pad(index % 12 + 1)}`
}

function periodTitle(period: string) {
  const { year, month } = parse(period)
  return month === undefined ? `${year}년` : `${year}년 ${month}월`
}

function formatTime(seconds: number) {
  if (seconds <= 0) return '0분'
  const minutes = Math.round(seconds / 60)
  if (minutes === 0) return '1분 미만'
  const hours = Math.floor(minutes / 60)
  return [hours ? `${hours.toLocaleString('ko-KR')}시간` : '', minutes % 60 ? `${minutes % 60}분` : ''].filter(Boolean).join(' ')
}

const count = (value: number) => value.toLocaleString('ko-KR')
const stars = (rating: number) => `★${(rating / 2).toFixed(1)}`

export function StatsPage({ period, onPeriod }: { period: string; onPeriod: (period: string) => void }) {
  const { data, error, refetch, isFetching } = useQuery(statsQuery(period))
  const { year, month } = parse(period)
  const unitName = month === undefined ? '해' : '달'
  const current = currentMonth()
  const now = month === undefined ? current.slice(0, 4) : current
  const canShift = (delta: number) => { const y = parse(shift(period, delta)).year; return y >= minYear && y <= maxYear }
  return <div className="shell stats-page">
    <h1>통계</h1>
    <div className="stats-toolbar">
      <div className="layout-options" role="group" aria-label="기간 단위">
        <button type="button" aria-pressed={month !== undefined} onClick={() => {
          if (month === undefined) onPeriod(String(year) === current.slice(0, 4) ? current : `${year}-01`)
        }}>월</button>
        <button type="button" aria-pressed={month === undefined} onClick={() => { if (month !== undefined) onPeriod(String(year)) }}>연</button>
      </div>
      <div className="stats-period">
        <button type="button" className="button" aria-label={`이전 ${unitName}`} disabled={!canShift(-1)} onClick={() => onPeriod(shift(period, -1))}>
          <ChevronLeft size={18} aria-hidden="true" />
        </button>
        <h2 aria-live="polite">{periodTitle(period)}</h2>
        <button type="button" className="button" aria-label={`다음 ${unitName}`} disabled={!canShift(1)} onClick={() => onPeriod(shift(period, 1))}>
          <ChevronRight size={18} aria-hidden="true" />
        </button>
        {period !== now && <button type="button" className="button stats-now" onClick={() => onPeriod(now)}>{month === undefined ? '올해' : '이번 달'}</button>}
      </div>
    </div>
    {data && data.period === period ? <StatsBody stats={data} />
      : error ? <div className="page-message"><p role="alert">통계를 불러오지 못했어요.</p>
        <button type="button" className="button" disabled={isFetching} onClick={() => void refetch()}>{isFetching ? '불러오는 중…' : '다시 시도'}</button></div>
        : <p className="page-message" role="status">통계를 불러오는 중…</p>}
  </div>
}

function StatsBody({ stats }: { stats: Stats }) {
  const year = stats.unit === 'year'
  const undated = stats.undatedAllTime > 0 && <p className="stats-note">완료일이 없는 회차 {count(stats.undatedAllTime)}개는 어느 기간에도 넣지 않았어요.</p>
  if (stats.rounds === 0) {
    return <div className="stats-empty">
      <p>{year ? '이 해에' : '이 달에'} 끝낸 기록이 없어요.</p>
      {undated}
    </div>
  }
  const rated = stats.ratings.reduce((sum, bucket) => sum + bucket.rounds, 0)
  return <div className="stats-body">
    <dl className="stats-summary">
      <div><dt>회차</dt><dd>{count(stats.rounds)}<small>회</small></dd><dd className="stats-sub">작품 {count(stats.works)}개</dd></div>
      <div><dt>시간</dt><dd>{formatTime(stats.timeSec)}</dd>
        <dd className="stats-sub">{stats.timeUnknown > 0 ? `길이 모르는 ${count(stats.timeUnknown)}회차 빼고` : '책 빼고 모두'}</dd></div>
      <div><dt>책</dt><dd>{count(stats.pages)}<small>쪽</small></dd>
        <dd className="stats-sub">{stats.pagesUnknown > 0 ? `쪽수 모르는 ${count(stats.pagesUnknown)}회차 빼고` : '회차마다 쪽수 합산'}</dd></div>
    </dl>
    <p className="stats-note">회차 기준이에요. 같은 작품을 두 번 보면 두 번 세요.</p>
    {undated}

    <Section title="종류별">
      <Bars label="종류별 회차" unit="회차" rows={stats.byType.map((row) => ({
        key: row.type, label: workLabels[row.type], value: row.rounds,
        detail: row.type === 'book' ? `${count(row.pages)}쪽${row.pagesUnknown ? ` · 모름 ${row.pagesUnknown}` : ''}`
          : `${formatTime(row.timeSec)}${row.timeUnknown ? ` · 모름 ${row.timeUnknown}` : ''}`,
      }))} />
      <p className="stats-note">OTT 시간은 회차 수 × 회당 러닝타임으로 셌어요. 둘 중 하나라도 없으면 ‘모름’으로 뺐어요.</p>
    </Section>

    <Section title={year ? '월별' : '일별'}>
      {year ? <Bars label="월별 회차" unit="회차" rows={stats.trend.map((bucket) => ({
        key: bucket.bucket, label: `${Number(bucket.bucket.slice(5, 7))}월`, value: bucket.rounds,
      }))} /> : <Calendar trend={stats.trend} />}
    </Section>

    <Section title="별점">
      <Bars label="별점 분포" unit="회차" accent rows={[...stats.ratings].reverse().map((bucket) => ({
        key: String(bucket.rating), label: stars(bucket.rating), value: bucket.rounds,
      }))} />
      <p className="stats-note">{stats.unrated > 0 ? `별점 없는 ${count(stats.unrated)}회차는 빼고 셌어요. ` : ''}별점 남긴 회차 {count(rated)}개.</p>
    </Section>

    <Section title="플랫폼">
      {stats.platforms.length > 0 ? <Bars label="플랫폼별 회차" unit="회차" rows={stats.platforms.map((bucket) => ({
        key: bucket.platform, label: bucket.platform, value: bucket.rounds,
      }))} /> : <p className="stats-note">플랫폼을 남긴 회차가 없어요.</p>}
      {stats.platformUnknown > 0 && <p className="stats-note">플랫폼을 안 남긴 영화·OTT {count(stats.platformUnknown)}회차는 빼고 셌어요.</p>}
    </Section>
  </div>
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return <section className="stats-section" aria-label={title}><h2>{title}</h2>{children}</section>
}

interface BarRow { key: string; label: string; value: number; detail?: string }

// Numbers are text, so they stay visible and readable without the bars.
function Bars({ label, unit, rows, accent = false }: { label: string; unit: string; rows: BarRow[]; accent?: boolean }) {
  const max = Math.max(1, ...rows.map((row) => row.value))
  return <ul className={`stats-bars${accent ? ' stats-bars-accent' : ''}`} aria-label={label}>
    {rows.map((row) => <li key={row.key}>
      <span className="stats-bar-label">{row.label}</span>
      <span className="stats-bar" aria-hidden="true"><span style={{ inlineSize: `${(row.value / max) * 100}%` }} /></span>
      <span className="stats-bar-value">{count(row.value)}<span className="sr-only">{unit}</span></span>
      {row.detail && <small className="stats-bar-detail">{row.detail}</small>}
    </li>)}
  </ul>
}

function Calendar({ trend }: { trend: Stats['trend'] }) {
  if (!trend[0]) return null
  const first = new Date(`${trend[0].bucket}T00:00:00`)
  const max = Math.max(1, ...trend.map((bucket) => bucket.rounds))
  const month = first.getMonth() + 1
  return <div className="stats-calendar">
    <div className="stats-weekdays" aria-hidden="true">{weekdays.map((day) => <span key={day}>{day}</span>)}</div>
    <ol aria-label="일별 회차">
      {trend.map((bucket, index) => {
        const day = Number(bucket.bucket.slice(8, 10))
        const level = bucket.rounds === 0 ? 0 : Math.ceil((bucket.rounds / max) * 4)
        return <li key={bucket.bucket} data-level={level} style={index === 0 ? { gridColumnStart: first.getDay() + 1 } : undefined}>
          <span className="stats-day"><span className="sr-only">{month}월 </span>{day}<span className="sr-only">일</span></span>
          <span className="stats-day-count">{bucket.rounds}<span className="sr-only">회차</span></span>
        </li>
      })}
    </ol>
  </div>
}
