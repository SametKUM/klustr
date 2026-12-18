import type { PortForwardInfo } from '@/lib/api'

export const routes = [
  { id: 'single', name: 'Single Pod', description: 'Keep all connections on one ready Pod.' },
  { id: 'connection', name: 'Round robin · Connection', description: 'Use the next ready Pod for each new TCP connection. Browsers may reuse connections.' },
  { id: 'page', name: 'Round robin · Page load', description: 'Switch on browser navigation or reload. All tabs on this port share the target.' },
] as const

export type Route = (typeof routes)[number]['id']

export function routingMode(mode: Route, protocol: string): Route {
  return mode === 'page' && protocol !== 'http' ? 'single' : mode
}

export function forwardURL(info: Pick<PortForwardInfo, 'protocol' | 'localPort'>) {
  if (info.protocol === 'tcp') return null
  return `${info.protocol === 'https' ? 'https' : 'http'}://localhost:${info.localPort}`
}

export function suggestLocalPort(remote: number, used: Set<number>): number {
  const candidates: number[] = []
  if (remote >= 1024) candidates.push(remote)
  candidates.push(remote + 8000)
  candidates.push(remote + 10000)
  for (const p of candidates) {
    if (p >= 1024 && p <= 65535 && !used.has(p)) return p
  }
  for (let p = 30000; p < 60000; p++) {
    if (!used.has(p)) return p
  }
  return 0
}
