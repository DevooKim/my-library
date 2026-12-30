import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { Layers, Pencil } from 'lucide-react'
import { useMemo, useState } from 'react'
import { defaultSettings, deleteSeriesGroup, requestKey, setSeriesGroup, settingsQuery, worksQuery } from './api'
import { Thumb } from './catalog-preview'
import { filterWorks, statusLabel, useWorks, workLabels } from './library'
import type { Work } from './library'
import { Modal } from './modal'
import { SelectBox } from './select-box'

// The key of the series the user put this work in by hand, if any. A work is in one at a time.
export function ownSeriesKey(work: Work) {
  return work.seriesKey?.startsWith('manual:') ? work.seriesKey : undefined
}

const byRelease = (a: Work, b: Work) =>
  (a.releaseDate ?? '9999').localeCompare(b.releaseDate ?? '9999') || a.title.localeCompare(b.title, 'ko')

// The works put together by hand with this one, or the way to do that.
export function OwnSeries({ work }: { work: Work }) {
  const { data: works } = useWorks()
  const [picking, setPicking] = useState(false)
  // Saving sends every work of the series, so wait until they are known.
  if (!works) return null
  const key = ownSeriesKey(work)
  const members = key ? works.filter((item) => item.seriesKey === key).sort(byRelease) : []
  const mixed = new Set(members.map((item) => item.type)).size > 1
  return <>
    {key ? <section className="series-section" aria-labelledby="own-series-title">
      <div className="series-head">
        <h2 id="own-series-title"><Layers size={16} aria-hidden="true" />{work.seriesTitle}</h2>
        <button type="button" className="button series-group-btn" onClick={() => setPicking(true)}><Pencil size={14} aria-hidden="true" />시리즈 편집</button>
      </div>
      <ul className="series-list">
        {members.map((item) => <li key={item.id}>
          <Link to="/works/$id" params={{ id: item.id }} state={{ fromApp: true }} aria-current={item.id === work.id ? 'page' : undefined}
            className={`series-item is-saved${item.id === work.id ? ' is-current' : ''}`}>
            <span className="series-item-title">{item.title}</span>
            <span className="series-item-meta">
              {mixed && <span>{workLabels[item.type]}</span>}
              {item.releaseDate && <span>{item.releaseDate.slice(0, 4)}</span>}
              <span className="series-badge saved">{item.rating ? `★ ${(item.rating / 2).toFixed(1)}` : statusLabel(item.type, item.status)}</span>
            </span>
          </Link>
        </li>)}
      </ul>
    </section>
      : <button type="button" className="button series-group-btn own-series-start" onClick={() => setPicking(true)}><Layers size={14} aria-hidden="true" />시리즈 직접 묶기</button>}
    {picking && <SeriesPicker work={work} works={works} close={() => setPicking(false)} />}
  </>
}

function SeriesPicker({ work, works, close }: { work: Work; works: Work[]; close: () => void }) {
  const client = useQueryClient()
  const own = ownSeriesKey(work)
  // Made once, so trying again after a lost answer does not make a second series.
  const [newKey] = useState(() => `manual:${requestKey()}`)
  // A series opens with its works and this one ticked.
  const start = (key: string) => {
    const members = works.filter((item) => item.seriesKey === key)
    return { key, title: members[0]?.seriesTitle ?? work.seriesTitle ?? work.title, ids: new Set([work.id, ...members.map((item) => item.id)]) }
  }
  const [form, setForm] = useState(() => start(own ?? newKey))
  const [query, setQuery] = useState('')
  // Ticked works come first, but only from the next search on: a row must not jump away under the finger.
  const [first, setFirst] = useState(form.ids)
  const [confirming, setConfirming] = useState(false)

  const others = new Map(works.flatMap((item) => {
    const key = ownSeriesKey(item)
    return key ? [[key, item.seriesTitle] as const] : []
  }))
  const rows = useMemo(() => {
    const word = work.title.split(/[\s:]/, 1)[0]
    const rank = (item: Work) => first.has(item.id) ? 0
      : item.title.split(/[\s:]/, 1)[0] === word || item.creators.some((name) => work.creators.includes(name)) ? 1 : 2
    return filterWorks(works, 'all', undefined, 'title', query)
      .map((item) => ({ item, rank: rank(item) })).sort((a, b) => a.rank - b.rank).map(({ item }) => item)
  }, [works, work, query, first])
  const shown = rows.slice(0, first.size + 40)

  // The panel stays until the page behind shows the new series.
  const onSuccess = async (groupedSeries: string[]) => {
    client.setQueryData(settingsQuery.queryKey, (current) => ({ ...(current ?? defaultSettings), groupedSeries }))
    await Promise.all([client.invalidateQueries({ queryKey: worksQuery.queryKey }), client.invalidateQueries({ queryKey: ['work'] })])
    close()
  }
  const save = useMutation({ mutationFn: () => setSeriesGroup({ seriesKey: form.key, title: form.title.trim(), workIds: [...form.ids] }), onSuccess })
  const takeApart = useMutation({ mutationFn: () => deleteSeriesGroup(form.key), onSuccess })
  const busy = save.isPending || takeApart.isPending
  const missing = form.ids.size < 2 ? '두 편 이상 골라 주세요' : !form.title.trim() ? '이름을 적어 주세요' : ''
  const heading = own ? '시리즈 편집' : '시리즈 직접 묶기'

  const toggle = (id: string) => setForm((current) => {
    const ids = new Set(current.ids)
    if (!ids.delete(id)) ids.add(id)
    return { ...current, ids }
  })

  return <Modal label={heading} close={close} head={<h2>{heading}</h2>}>
    <div className="modal-body">
      {!own && others.size > 0 && <label className="picker-field">묶을 곳
        <SelectBox value={form.key} onChange={(event) => {
          const next = start(event.currentTarget.value)
          setForm(next)
          setFirst(next.ids)
        }}>
          <option value={newKey}>새 시리즈</option>
          {[...others].map(([key, title]) => <option key={key} value={key}>{title}</option>)}
        </SelectBox>
      </label>}
      <label className="picker-field">시리즈 이름
        <input type="text" value={form.title} maxLength={200} onChange={(event) => {
          const title = event.currentTarget.value
          setForm((current) => ({ ...current, title }))
        }} />
      </label>
      <label className="picker-field">작품 찾기
        <input type="search" placeholder="제목, 감독·배우·저자" value={query} enterKeyHint="search"
          onChange={(event) => { setQuery(event.currentTarget.value); setFirst(form.ids) }} />
      </label>
      <ul className="picker-list" aria-label="묶을 작품">
        {shown.map((item) => {
          const key = ownSeriesKey(item)
          const elsewhere = key && key !== form.key && `'${item.seriesTitle}'에 있음`
          return <li key={item.id}><label className="picker-row">
            <input type="checkbox" checked={form.ids.has(item.id)} onChange={() => toggle(item.id)} />
            <Thumb type={item.type} src={item.posterUrl} />
            <span className="qa-text"><b>{item.title}</b><span>{[workLabels[item.type], item.releaseDate?.slice(0, 4), elsewhere].filter(Boolean).join(' · ')}</span></span>
          </label></li>
        })}
      </ul>
      {!rows.length && <p className="person-note">찾은 작품이 없어요.</p>}
      {rows.length > shown.length && <p className="person-note">{rows.length - shown.length}편이 더 있어요. 검색해서 찾아 주세요.</p>}
    </div>
    <div className="modal-foot">
      {(save.isError || takeApart.isError) && <p className="series-note error" role="alert">저장하지 못했어요. 다시 눌러 주세요.</p>}
      {confirming ? <>
        <p>묶음만 풀려요. 작품과 기록은 그대로예요.</p>
        <button type="button" className="button" disabled={busy} onClick={() => setConfirming(false)}>취소</button>
        <button type="button" className="button" disabled={busy} onClick={() => takeApart.mutate()}>{takeApart.isPending ? '푸는 중…' : '묶음 풀기'}</button>
      </> : <>
        {own && <button type="button" className="button" disabled={busy} onClick={() => setConfirming(true)}>묶음 풀기</button>}
        <button type="button" className="primary-button" disabled={busy || Boolean(missing)} onClick={() => save.mutate()}>
          {save.isPending ? '저장 중…' : missing || `${form.ids.size}편 묶기`}
        </button>
      </>}
    </div>
  </Modal>
}
