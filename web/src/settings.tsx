import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { defaultSettings, patchSettings, settingsQuery } from './api'
import type { Settings, SettingsPatch } from './api'
import { AISettings } from './ai-settings'
import tmdbLogo from './assets/tmdb-logo.svg'

export const tmdbNotice = 'This product uses the TMDB API but is not endorsed or certified by TMDB.'

// Until the server answers, nothing is assumed: ready stays false so screens that depend on the
// layout can wait. A failed load falls back to the defaults (A) without saving anything.
export function useSettings() {
  const query = useQuery(settingsQuery)
  return { settings: query.data ?? defaultSettings, ready: query.isSuccess || query.isError, query }
}

const layouts = [
  { value: 'a', title: '가로 카드', note: '모두 16:9 카드로 맞춰요.' },
  { value: 'b', title: '갤러리 벽', note: '원래 비율대로 줄을 꽉 채워요.' },
] as const satisfies readonly { value: Settings['libraryLayout']; title: string; note: string }[]

type SaveState = { kind: 'idle' } | { kind: 'busy' } | { kind: 'failed'; patch: SettingsPatch }

// Optimistic: the choice shows at once. On failure only the fields of this change go back,
// then the server value is refetched; 다시 시도 sends the same change again.
export async function saveSettings(client: QueryClient, patch: SettingsPatch) {
  const key = settingsQuery.queryKey
  await client.cancelQueries({ queryKey: key })
  const before = client.getQueryData(key) ?? defaultSettings
  client.setQueryData(key, (current) => ({ ...(current ?? defaultSettings), ...patch }))
  try {
    client.setQueryData(key, await patchSettings(patch))
  } catch (error) {
    client.setQueryData(key, (current) => {
      const next = { ...(current ?? defaultSettings) }
      if (patch.libraryLayout !== undefined && next.libraryLayout === patch.libraryLayout) next.libraryLayout = before.libraryLayout
      if (patch.alwaysTitles !== undefined && next.alwaysTitles === patch.alwaysTitles) next.alwaysTitles = before.alwaysTitles
      if (patch.groupSeries !== undefined && next.groupSeries === patch.groupSeries) next.groupSeries = before.groupSeries
      return next
    })
    void client.invalidateQueries({ queryKey: key })
    throw error
  }
}

export function SettingsPage() {
  const client = useQueryClient()
  const { settings, query } = useSettings()
  const [state, setState] = useState<SaveState>({ kind: 'idle' })
  const loaded = query.isSuccess
  const save = async (patch: SettingsPatch) => {
    setState({ kind: 'busy' })
    try {
      await saveSettings(client, patch)
      setState({ kind: 'idle' })
    } catch {
      setState({ kind: 'failed', patch })
    }
  }
  return <div className="shell library-page settings-page">
    <h1>설정</h1>
    <p className="login-lead">여기서 바꾼 설정은 로그인한 모든 기기에 같이 적용돼요.</p>
    {query.isPending && <p className="form-note settings-status" role="status">설정을 불러오는 중…</p>}
    {query.isError && <div className="settings-status" role="alert">
      <p className="form-error">설정을 불러오지 못했어요.</p>
      <button type="button" className="button" onClick={() => void query.refetch()}>다시 불러오기</button>
    </div>}
    <section className="settings-section" aria-labelledby="settings-library">
      <h2 id="settings-library">보관함</h2>
      <fieldset className="settings-choice" disabled={!loaded}>
        <legend>‘전체’ 탭 보기</legend>
        {layouts.map((layout) => <label key={layout.value}>
          <input type="radio" name="library-layout" value={layout.value} checked={settings.libraryLayout === layout.value}
            onChange={() => void save({ libraryLayout: layout.value })} />
          <span><strong>{layout.title}</strong><small>{layout.note}</small></span>
        </label>)}
      </fieldset>
      <label className="settings-toggle">
        <input type="checkbox" checked={settings.alwaysTitles} disabled={!loaded}
          onChange={(event) => void save({ alwaysTitles: event.currentTarget.checked })} />
        <span><strong>제목 항상 표시</strong><small>포스터 카드 아래에 제목을 늘 보여 줘요.</small></span>
      </label>
      <label className="settings-toggle">
        <input type="checkbox" checked={settings.groupSeries} disabled={!loaded}
          onChange={(event) => void save({ groupSeries: event.currentTarget.checked })} />
        <span><strong>시리즈 묶어 보기</strong><small>같은 시리즈 작품을 보관함과 홈에서 카드 하나로 묶어 보여 줘요.</small></span>
      </label>
      {state.kind === 'busy' && <p className="form-note settings-status" role="status">저장하는 중…</p>}
      {state.kind === 'failed' && <div className="settings-status" role="alert">
        <p className="form-error">설정을 저장하지 못했어요.</p>
        <button type="button" className="button" onClick={() => void save(state.patch)}>다시 시도</button>
      </div>}
    </section>
    <AISettings />
    <section className="settings-section settings-about" aria-labelledby="settings-about">
      <h2 id="settings-about">정보</h2>
      <img className="tmdb-logo" src={tmdbLogo} alt="TMDB" width={164} height={21} />
      <p lang="en">{tmdbNotice}</p>
      <p>영화·TV 정보와 이미지는 TMDB에서 받아요. 볼 수 있는 곳(정액제 제공처) 정보는 JustWatch 제공이에요.</p>
    </section>
  </div>
}
