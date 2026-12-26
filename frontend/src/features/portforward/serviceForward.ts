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

type Address = Pick<PortForwardInfo, 'serviceName' | 'workloadKind' | 'localPort'>

// Service and pinned Pod forwards bind only IPv4. localhost may reach another
// app on ::1.
export function forwardAddress(info: Address) {
  return `${info.serviceName || info.workloadKind ? '127.0.0.1' : 'localhost'}:${info.localPort}`
}

export function forwardTarget(info: Pick<PortForwardInfo, 'serviceName' | 'workloadKind' | 'workloadName' | 'podName'>) {
  if (info.serviceName) return `service/${info.serviceName}`
  if (info.workloadKind && info.workloadKind !== 'Pod') {
    return `${info.workloadKind.toLowerCase()}/${info.workloadName}`
  }
  return info.workloadName || info.podName
}

// A pinned forward stays listed while it is stopped or its context is away.
export function isRunning(info: Pick<PortForwardInfo, 'status'>) {
  return info.status !== 'stopped'
}

export function forwardURL(info: Address & Pick<PortForwardInfo, 'protocol'>) {
  if (info.protocol === 'tcp') return null
  return `${info.protocol === 'https' ? 'https' : 'http'}://${forwardAddress(info)}`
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
