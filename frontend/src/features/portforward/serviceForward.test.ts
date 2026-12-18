import { expect, it } from 'vitest'
import { forwardURL, routingMode, suggestLocalPort } from './serviceForward'

it('allows page rotation only on plain HTTP', () => {
  expect(routingMode('page', 'http')).toBe('page')
  for (const protocol of ['tcp', 'https']) {
    expect(routingMode('page', protocol)).toBe('single')
    expect(routingMode('connection', protocol)).toBe('connection')
    expect(routingMode('single', protocol)).toBe('single')
  }
})

it('opens HTTPS with the correct scheme and does not open arbitrary TCP ports', () => {
  expect(forwardURL({ protocol: 'https', localPort: 8443 })).toBe('https://localhost:8443')
  expect(forwardURL({ protocol: 'tcp', localPort: 5432 })).toBeNull()
  expect(forwardURL({ protocol: '', localPort: 8000 })).toBe('http://localhost:8000')
})

it('suggests an unused unprivileged port', () => {
  expect(suggestLocalPort(80, new Set([8080]))).toBe(10080)
  expect(suggestLocalPort(65535, new Set([65535]))).toBe(30000)
})
