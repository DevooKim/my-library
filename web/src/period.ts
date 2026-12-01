// Period labels (YYYY-MM or YYYY) and number formatting shared by the stats and report views.

export function parse(period: string) {
  return { year: Number(period.slice(0, 4)), month: period.length > 4 ? Number(period.slice(5, 7)) : undefined }
}

export function periodTitle(period: string) {
  const { year, month } = parse(period)
  return month === undefined ? `${year}년` : `${year}년 ${month}월`
}

export function formatTime(seconds: number) {
  if (seconds <= 0) return '0분'
  const minutes = Math.round(seconds / 60)
  if (minutes === 0) return '1분 미만'
  const hours = Math.floor(minutes / 60)
  return [hours ? `${hours.toLocaleString('ko-KR')}시간` : '', minutes % 60 ? `${minutes % 60}분` : ''].filter(Boolean).join(' ')
}

export const count = (value: number) => value.toLocaleString('ko-KR')
