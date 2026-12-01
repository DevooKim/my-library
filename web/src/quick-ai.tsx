import { X } from 'lucide-react'
import type { KeyboardEvent, RefObject } from 'react'
import type { QuickParseItem, SearchItem, Work } from './api'
import { Stars } from './detail'
import { duration, statusLabel, statuses, workLabels } from './library'
import type { Status, WorkType } from './library'

export const typeOrder = ['movie', 'tv', 'book', 'youtube'] as const satisfies readonly WorkType[]

export function itemMeta(item: SearchItem) {
  if (item.type === 'youtube') return [...item.creators, item.durationSec ? duration(item.durationSec) : null].filter(Boolean).join(' · ')
  return [item.releaseDate?.slice(0, 4), ...item.creators.slice(0, 2)].filter(Boolean).join(' · ')
}

// Search previews never load remote images; registered works show same-origin artwork instead.
export function Thumb({ type, large = false }: { type: WorkType; large?: boolean }) {
  return <span className={`qa-thumb ${type === 'youtube' ? 'video' : 'poster'}${large ? ' large' : ''}`} aria-hidden="true"><i /><i /></span>
}

// "AI로 해석" is offered only for a sentence that reads like a record: a score, a watch/read
// verb or a time word, or a long punctuated sentence. Titles ("듄 파트 2", "해리 포터와 마법사의 돌")
// stay plain searches, so ↵ on them keeps picking the first result.
const urlLike = /^(?:https?:\/\/|www\.)|:\/\/|youtu\.?be/i
const recordSignals = [
  /\d(?:\.\d)?\s*점/, // 4.5점, 8 점
  /\d+(?:\.\d)?\s*\/\s*(?:5|10)(?!\d)/, // 9/10
  /별\s*(?:[0-5](?:\.5)?|반|하나|한\s*개|둘|두\s*개|셋|세\s*개|넷|네\s*개|다섯)/, // 별 넷 반
  /[★☆]/,
  /봤|읽었|읽음|완독|하차|정주행|보는\s?중|읽는\s?중|보고\s?싶|읽고\s?싶|볼\s?거|볼\s?것|찜해/,
  /어제|그저께|그제|방금|지난\s?주|지난\s?달|이번\s?주|주말에/,
]
export function looksLikeSentence(value: string) {
  const text = value.trim()
  if (text.length < 5 || urlLike.test(text)) return false
  const words = text.split(/\s+/).length
  if (words < 2) return false
  if (recordSignals.some((pattern) => pattern.test(text))) return true
  return words >= 6 && /[.!?~]\s|[.!?~]$/.test(text)
}

// One work from the parse, as the person edits it before saving. options[choice] is the
// catalog item; choice -1 registers the extracted title manually (sourceId keeps retries idempotent).
export type Draft = {
  key: string
  title: string
  type: WorkType
  options: SearchItem[]
  choice: number
  status: Status
  rating: Work['rating']
  review: string
  date: string
  sourceId: string
  saved?: 'created' | 'existing'
  // The registration that failed last; a later created:false for the same one is our own lost insert.
  failedAttempt?: string
}

export const draftType = (draft: Draft) => draft.options[draft.choice]?.type ?? draft.type
export const draftTitle = (draft: Draft) => draft.options[draft.choice]?.title ?? draft.title
export const dated = (status: Status) => status === 'done' || status === 'in_progress'

export function toDraft(item: QuickParseItem, index: number, today: string, key: () => string): Draft {
  const options = [...(item.matched ? [item.matched] : []), ...item.candidates]
  const rating = item.rating ?? null
  // Same defaults as quick add: a rating means finished today; nothing means wishlist.
  const status: Status = item.status ?? (rating ? 'done' : 'wishlist')
  return {
    key: `${index}:${item.title}`, title: item.title, type: item.type ?? item.matched?.type ?? 'movie', options,
    choice: item.matched ? 0 : -1, status, rating, review: item.review ?? '', date: item.date ?? today, sourceId: key(),
  }
}

function DraftCard({ draft, today, removable, disabled, change, remove }: {
  draft: Draft
  today: string
  removable: boolean
  disabled: boolean
  change: (next: (draft: Draft) => Draft) => void
  remove: () => void
}) {
  const type = draftType(draft)
  const title = draftTitle(draft)
  const picked = draft.options[draft.choice]
  const meta = picked ? [workLabels[picked.type], itemMeta(picked)].filter(Boolean).join(' · ') : `${workLabels[type]} · 검색 결과 없이 기록`
  const locked = disabled || !!draft.saved
  return <article className={draft.saved ? 'qa-ai-card qa-ai-saved' : 'qa-ai-card'} role="group" aria-label={`${title} 기록`}>
    <Thumb type={type} />
    <div className="qa-ai-body">
      <div className="qa-ai-head">
        <b>{title}</b>
        {draft.saved ? <span className="qa-tag">기록함</span>
          : picked?.workId ? <span className="qa-tag">기록됨</span>
          : picked ? <span className="qa-ai-ok">✓ 매칭됨</span>
          : <span className="qa-ai-manual">직접 추가</span>}
        {removable && !draft.saved && <button type="button" className="qa-ai-remove" aria-label={`${title} 빼기`} disabled={disabled} onClick={remove}>
          <X size={16} aria-hidden="true" />
        </button>}
      </div>
      <span className="qa-ai-meta">{meta}</span>
      {picked?.workId && !draft.saved && <span className="qa-ai-meta">이미 있는 기록은 바꾸지 않아요.</span>}
      {!draft.saved && <div className="qa-ai-fields">
        {(draft.options.length > 0) && <select className="qa-type qa-ai-pick" aria-label="작품" value={draft.choice} disabled={locked}
          onChange={(event) => { const choice = Number(event.currentTarget.value); change((d) => ({ ...d, choice })) }}>
          {draft.options.map((option, index) => <option key={`${option.type}:${option.source}:${option.sourceId}`} value={index}>
            {[option.title, option.releaseDate?.slice(0, 4), workLabels[option.type]].filter(Boolean).join(' · ')}
          </option>)}
          <option value={-1}>직접 추가 · {draft.title}</option>
        </select>}
        {!picked && <select className="qa-type" aria-label="종류" value={draft.type} disabled={locked} onChange={(event) => {
          const next = typeOrder.find((value) => value === event.currentTarget.value)
          if (next) change((d) => ({ ...d, type: next }))
        }}>{typeOrder.map((value) => <option key={value} value={value}>{workLabels[value]}</option>)}</select>}
        <select className="qa-type" aria-label="상태" value={draft.status} disabled={locked} onChange={(event) => {
          const next = statuses.find((value) => value === event.currentTarget.value)
          if (next) change((d) => ({ ...d, status: next }))
        }}>{statuses.map((value) => <option key={value} value={value}>{statusLabel(type, value)}</option>)}</select>
        {dated(draft.status) && <input type="date" className="qa-type qa-ai-date num" aria-label={draft.status === 'done' ? '완료일' : '시작일'}
          value={draft.date} max={today} required disabled={locked}
          onChange={(event) => { const date = event.currentTarget.value; change((d) => ({ ...d, date })) }} />}
        <Stars rating={draft.rating} change={(next) => change((d) => ({ ...d, rating: next(d.rating) }))} />
        <input type="text" className="qa-review" aria-label="한줄평" placeholder="한 줄 남기기… (선택)" maxLength={1000} value={draft.review}
          disabled={locked} onChange={(event) => { const review = event.currentTarget.value; change((d) => ({ ...d, review })) }} />
      </div>}
    </div>
  </article>
}

export function AIPreview({ drafts, today, saving, error, stage, change, remove, save }: {
  drafts: Draft[]
  today: string
  saving: boolean
  error: boolean
  stage: RefObject<HTMLDivElement | null>
  change: (key: string, next: (draft: Draft) => Draft) => void
  remove: (key: string) => void
  save: () => void
}) {
  const pending = drafts.filter((draft) => !draft.saved).length
  const onKey = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key !== 'Enter' || event.nativeEvent.isComposing || event.keyCode === 229) return
    const target = event.target as HTMLElement
    if (target.tagName === 'BUTTON' || target.tagName === 'SELECT') return
    event.preventDefault()
    save()
  }
  return <div className="qa-ai" ref={stage} role="group" aria-label="AI 해석 확인" onKeyDown={onKey}>
    <p className="qa-ai-title">확인하고 저장</p>
    <div className="qa-ai-list">
      {drafts.map((draft) => <DraftCard key={draft.key} draft={draft} today={today} removable={drafts.length > 1} disabled={saving}
        change={(next) => change(draft.key, next)} remove={() => remove(draft.key)} />)}
    </div>
    {error && <p className="qa-save-error" role="alert">일부를 저장하지 못했어요. 다시 시도해 주세요.</p>}
    <div className="qa-ai-foot">
      <span>{pending > 1 ? `${pending}개를 한 번에 기록해요` : '고친 뒤 저장해요'}</span>
      <button type="button" className="button qa-save" onClick={save} disabled={saving}>
        {saving ? '저장 중…' : error ? '다시 시도' : '저장'}
      </button>
    </div>
    <p className="qa-keys" id="qa-hint"><kbd>1</kbd>~<kbd>5</kbd> 별점 · <kbd>Tab</kbd> 다음 칸 · <kbd>↵</kbd> 저장 · <kbd>esc</kbd> 뒤로</p>
  </div>
}
