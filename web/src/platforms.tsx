import { useQuery } from '@tanstack/react-query'
import { Clapperboard } from 'lucide-react'
import { platformsQuery } from './api'
import type { Platform } from './api'

// Fallback while /api/platforms loads or fails: the same names, without logos.
// name is the stored value, so it must match the server list exactly.
export const fixedPlatforms: Platform[] = [
  { key: 'netflix', name: '넷플릭스' }, { key: 'tving', name: '티빙' }, { key: 'coupangplay', name: '쿠팡플레이' },
  { key: 'wavve', name: '웨이브' }, { key: 'disneyplus', name: '디즈니+' }, { key: 'watcha', name: '왓챠' },
  { key: 'appletvplus', name: 'Apple TV+' }, { key: 'theater', name: '극장', theater: true },
]
export const platformNames = fixedPlatforms.map((platform) => platform.name)

export function usePlatforms() {
  const query = useQuery(platformsQuery)
  return query.data?.length ? query.data : fixedPlatforms
}

// Logo next to a visible name, so the logo itself stays decorative.
export function PlatformMark({ logoUrl, theater, size = 20 }: { logoUrl?: string | null; theater?: boolean; size?: number }) {
  if (theater) return <Clapperboard className="platform-mark" size={size - 4} aria-hidden="true" />
  return logoUrl ? <img className="platform-mark" src={logoUrl} alt="" width={size} height={size} loading="lazy" decoding="async" /> : null
}

// The card's type slot for a recorded platform: logo (or the theater icon) and the stored name.
// A value typed in before the list was fixed, or a service without a stored logo, shows its name only.
export function PlatformName({ platform }: { platform: string }) {
  const match = usePlatforms().find((choice) => choice.name === platform)
  return <><PlatformMark logoUrl={match?.logoUrl} theater={match?.theater} size={16} /><span className="platform-name">{platform}</span></>
}
