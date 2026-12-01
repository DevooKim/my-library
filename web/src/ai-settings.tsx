import { useQuery } from '@tanstack/react-query'
import { Sparkles } from 'lucide-react'
import { useId, useState } from 'react'
import { aiStatusQuery, ApiError, testAIConnection } from './api'
import type { AIStatus, AITestResult } from './api'

type Kind = NonNullable<AITestResult['errorKind']>

const failureText: Record<Kind, string> = {
  auth: '키가 맞지 않아요. LLM_API_KEY를 확인해 주세요.',
  quota: '사용 한도를 넘었어요. 결제·크레딧을 확인해 주세요.',
  rate_limited: '요청이 많아요. 잠시 뒤에 다시 해 주세요.',
  timeout: '응답이 늦어요. 잠시 뒤에 다시 해 주세요.',
  network: 'AI 서버에 닿지 않아요. LLM_BASE_URL을 확인해 주세요.',
  bad_request: '요청을 거절했어요. 모델 이름을 확인해 주세요.',
  refused: '모델이 응답을 거절했어요.',
  invalid_output: '응답 형식이 맞지 않아요.',
  truncated: '응답이 중간에 끊겼어요.',
  provider: 'AI 서버에 문제가 있어요. 잠시 뒤에 다시 해 주세요.',
  canceled: '테스트가 취소됐어요.',
}

type TestState =
  | { kind: 'idle' }
  | { kind: 'busy' }
  | { kind: 'ok'; model: string; ms: number }
  | { kind: 'failed'; text: string }

function seconds(ms: number) {
  return `${(Math.max(ms, 0) / 1000).toFixed(1)}초`
}

function reason(status: AIStatus) {
  if (!status.enabled) return 'AI가 꺼져 있어요. 서버에서 LLM_ENABLED를 켜면 쓸 수 있어요.'
  if (!status.configured) return '서버 설정이 부족해요.'
  return undefined
}

// AI settings: configuration state and an explicit connection test. Records
// never depend on this; a slow or failing AI only shows here.
export function AISettings() {
  const query = useQuery(aiStatusQuery)
  const [test, setTest] = useState<TestState>({ kind: 'idle' })
  const resultId = useId()
  const status = query.data
  const ready = status?.enabled === true && status.configured
  const run = async () => {
    setTest({ kind: 'busy' })
    try {
      const result = await testAIConnection()
      if (result.state === 'ok') setTest({ kind: 'ok', model: result.model ?? '', ms: result.durationMs })
      else if (result.state === 'failed') setTest({ kind: 'failed', text: failureText[result.errorKind ?? 'provider'] ?? failureText.provider })
      else {
        // The server configuration changed since the page loaded.
        setTest({ kind: 'idle' })
        void query.refetch()
      }
    } catch (error) {
      setTest({ kind: 'failed', text: error instanceof ApiError && error.status === 409 ? '이미 확인하는 중이에요.' : '앱 서버에 연결할 수 없어요.' })
    }
  }
  const note = status && reason(status)
  return <section className="settings-section settings-ai" aria-labelledby="settings-ai">
    <h2 id="settings-ai"><Sparkles size={18} aria-hidden="true" /> AI</h2>
    <p className="settings-lead">기록은 AI 없이도 그대로 저장돼요.</p>
    {query.isPending && <p className="form-note settings-status" role="status">AI 상태를 불러오는 중…</p>}
    {query.isError && <div className="settings-status" role="status">
      <p className="form-note">AI 상태를 불러오지 못했어요.</p>
      <button type="button" className="button" onClick={() => void query.refetch()}>다시 불러오기</button>
    </div>}
    {status && <>
      <dl className="ai-status">
        <div><dt>상태</dt><dd data-state={ready ? 'ready' : 'off'}>{!status.enabled ? '꺼짐' : status.configured ? '켜짐' : '설정 부족'}</dd></div>
        <div><dt>빠른 모델</dt><dd>{status.modelFast || '없음'}</dd></div>
        <div><dt>배치 모델</dt><dd>{status.modelBatch || '없음'}</dd></div>
      </dl>
      {note && <div className="form-note settings-status ai-note" role="status">
        <p>{note}</p>
        {status.missing.length > 0 && <p>비어 있거나 잘못된 값: {status.missing.map((name, index) => <span key={name}>{index > 0 && ', '}<code>{name}</code></span>)}</p>}
      </div>}
      <div className="ai-test">
        <button type="button" className="button" disabled={!ready || test.kind === 'busy'} aria-busy={test.kind === 'busy' || undefined}
          aria-describedby={test.kind === 'idle' ? undefined : resultId} onClick={() => void run()}>
          {test.kind === 'busy' ? '확인하는 중…' : '연결 테스트'}
        </button>
        <span className="ai-test-hint">짧은 테스트 문장만 보내요.</span>
      </div>
      {test.kind === 'busy' && <p id={resultId} className="ai-result" role="status">AI에 연결하는 중…</p>}
      {test.kind === 'ok' && <p id={resultId} className="ai-result ok" role="status">연결됐어요. {test.model} · {seconds(test.ms)}</p>}
      {test.kind === 'failed' && <p id={resultId} className="ai-result form-error" role="alert">연결하지 못했어요. {test.text}</p>}
    </>}
  </section>
}
