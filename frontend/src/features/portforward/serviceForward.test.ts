import { expect, it } from 'vitest'
import { forwardAddress, forwardTarget, forwardURL, routingMode, suggestLocalPort } from './serviceForward'

it('allows page rotation only on plain HTTP', () => {
  expect(routingMode('page', 'http')).toBe('page')
  for (const protocol of ['tcp', 'https']) {
    expect(routingMode('page', protocol)).toBe('single')
    expect(routingMode('connection', protocol)).toBe('connection')
    expect(routingMode('single', protocol)).toBe('single')
  }
})

it('uses the bound IPv4 address for Services even when localhost resolves to IPv6', () => {
  const service = { serviceName: 'web', workloadKind: '', localPort: 8443 }
  expect(forwardAddress(service)).toBe('127.0.0.1:8443')
  expect(forwardURL({ ...service, protocol: 'https' })).toBe('https://127.0.0.1:8443')
  expect(forwardURL({ ...service, protocol: 'http' })).toBe('http://127.0.0.1:8443')
  expect(forwardURL({ ...service, protocol: 'tcp' })).toBeNull()
})

it('keeps the localhost address for direct Pod forwards', () => {
  expect(forwardURL({ serviceName: '', workloadKind: '', protocol: '', localPort: 8000 })).toBe('http://localhost:8000')
})

it('uses the bound IPv4 address and the workload name for pinned Pod forwards', () => {
  const pinned = { serviceName: '', workloadKind: 'Deployment', workloadName: 'web', podName: 'web-7d9f-x', localPort: 8000 }
  expect(forwardURL({ ...pinned, protocol: '' })).toBe('http://127.0.0.1:8000')
  expect(forwardTarget(pinned)).toBe('deployment/web')
  expect(forwardTarget({ ...pinned, workloadKind: 'Pod', workloadName: 'db-0', podName: '' })).toBe('db-0')
  expect(forwardTarget({ ...pinned, workloadKind: '', workloadName: '' })).toBe('web-7d9f-x')
})

it('suggests an unused unprivileged port', () => {
  expect(suggestLocalPort(80, new Set([8080]))).toBe(10080)
  expect(suggestLocalPort(65535, new Set([65535]))).toBe(30000)
})
