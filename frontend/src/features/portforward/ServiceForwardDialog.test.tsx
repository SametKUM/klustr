import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { KubeDelta } from '@/lib/events'
import { ServiceForwardDialog } from './ServiceForwardDialog'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const mocks = vi.hoisted(() => ({
  getServiceForwardPorts: vi.fn(),
  startServicePortForward: vi.fn(),
  pinPortForward: vi.fn(),
  open: vi.fn(),
  events: new Map<string, (ctx: string, delta?: KubeDelta) => void>(),
}))

vi.mock('@/lib/api', () => ({ api: mocks }))
vi.mock('@/lib/runtime', () => ({ BrowserOpenURL: mocks.open }))
vi.mock('@/lib/events', async (importOriginal) => ({
  ...await importOriginal<typeof import('@/lib/events')>(),
  onKubeChange: (kind: string, cb: (ctx: string) => void) => {
    mocks.events.set(kind, cb)
    return () => mocks.events.delete(kind)
  },
}))

let root: Root
const ports = [
  { name: 'http', port: 80, target: 'web', protocol: 'http', ready: 2 },
  { name: 'https', port: 443, target: '8443', protocol: 'https', tlsRequired: true, ready: 2 },
  { name: 'web', port: 8443, target: '8080', protocol: 'https', tlsRequired: false, ready: 2 },
]

beforeEach(async () => {
  vi.clearAllMocks()
  mocks.getServiceForwardPorts.mockResolvedValue(ports)
  root = createRoot(document.createElement('div'))
  await act(async () => root.render(
    <QueryClientProvider client={new QueryClient()}>
      <ServiceForwardDialog
        contextName="ctx-b"
        resource={{ kind: 'Service', namespace: 'apps', name: 'web' }}
        onOpenChange={vi.fn()}
      />
    </QueryClientProvider>,
  ))
})

afterEach(() => act(() => root.unmount()))

function startButton() {
  return [...document.querySelectorAll('button')].find((b) => b.textContent === 'Start forwarding')!
}

function checkbox(text: string) {
  const label = [...document.querySelectorAll('label')].find((l) => l.textContent?.includes(text))
  return label?.querySelector<HTMLInputElement>('input[type="checkbox"]') ?? null
}

async function choose(label: string, option: string) {
  const trigger = document.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!
  await act(async () => {
    trigger.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
  })
  const items = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')]
  const item = items.find((el) => el.textContent === option)
  if (!item) throw new Error(`Missing ${option} in ${label}`)
  await act(async () => item.click())
}

it('uses the shared protocol menu and disables page routing for TCP', async () => {
  const page = document.querySelectorAll<HTMLInputElement>('input[name="routing"]')[2]
  await choose('Protocol', 'TCP')
  expect(page.disabled).toBe(true)
  expect(checkbox('Open in browser')).toBeNull()
  await choose('Protocol', 'HTTP')
  expect(checkbox('Open in browser')).not.toBeNull()
  expect(page.disabled).toBe(false)
})

it('pins the started forward only when asked, and keeps it running if pinning fails', async () => {
  const info = { id: 'pf-1', serviceName: 'web', protocol: 'http', localPort: 8080, remotePort: 80 }
  mocks.startServicePortForward.mockResolvedValue(info)
  await act(async () => startButton().click())
  expect(mocks.pinPortForward).not.toHaveBeenCalled()

  mocks.pinPortForward.mockRejectedValue('disk full')
  mocks.open.mockClear()
  await act(async () => checkbox('Pin this forward')!.click())
  await act(async () => startButton().click())
  expect(mocks.pinPortForward).toHaveBeenCalledWith('pf-1')
  expect(mocks.open).toHaveBeenCalledWith('http://127.0.0.1:8080')
  expect(document.querySelector('[role=alert]')).toBeNull()
})

it('resets page routing when switching to TLS and opens the assigned HTTPS port', async () => {
  const routes = document.querySelectorAll<HTMLInputElement>('input[name="routing"]')
  await act(async () => routes[2].click())
  expect(routes[2].checked).toBe(true)
  await choose('Service port', '443 · https')
  expect(document.querySelector<HTMLButtonElement>('button[aria-label="Protocol"]')!.disabled).toBe(true)
  expect(routes[2].disabled).toBe(true)
  expect(routes[0].checked).toBe(true)
  mocks.startServicePortForward.mockResolvedValue({ serviceName: 'web', protocol: 'https', localPort: 38443, remotePort: 443 })
  await act(async () => startButton().click())
  expect(mocks.startServicePortForward).toHaveBeenCalledWith('ctx-b', 'apps', 'web', 8443, 443, 'single', 'https')
  expect(mocks.open).toHaveBeenCalledWith('https://127.0.0.1:38443')
})

it('follows readiness for the selected context while the dialog is open', async () => {
  mocks.getServiceForwardPorts.mockResolvedValue([{ ...ports[0], ready: 0 }])
  await act(async () => mocks.events.get('Pod')?.('ctx-a'))
  expect(startButton().disabled).toBe(false)
  await act(async () => mocks.events.get('Pod')?.('ctx-b'))
  expect(startButton().disabled).toBe(true)
  mocks.getServiceForwardPorts.mockResolvedValue(ports)
  await act(async () => mocks.events.get('Service')?.('ctx-b'))
  expect(startButton().disabled).toBe(false)
})

it('lets users override an inferred HTTPS protocol on a plain HTTP target', async () => {
  await choose('Service port', '8443 · web')
  await choose('Protocol', 'HTTP')
  const page = document.querySelectorAll<HTMLInputElement>('input[name="routing"]')[2]
  await act(async () => page.click())
  mocks.startServicePortForward.mockResolvedValue({ serviceName: 'web', protocol: 'http', localPort: 8443, remotePort: 8443 })
  await act(async () => startButton().click())
  expect(mocks.startServicePortForward).toHaveBeenCalledWith('ctx-b', 'apps', 'web', 8443, 8443, 'page', 'http')
  expect(mocks.open).toHaveBeenCalledWith('http://127.0.0.1:8443')
})

it('ignores unrelated events and keeps the selected port across failed refreshes', async () => {
  const delta = { upserts: [{ namespace: 'other', name: 'web' }], removed: ['other/pod'], gen: 1 }
  await act(async () => mocks.events.get('Pod')?.('ctx-b', delta))
  await act(async () => mocks.events.get('Service')?.('ctx-b', delta))
  expect(mocks.getServiceForwardPorts).toHaveBeenCalledTimes(1)
  await choose('Service port', '8443 · web')
  mocks.getServiceForwardPorts.mockRejectedValueOnce(new Error('Watch unavailable'))
  await act(async () => mocks.events.get('Service')?.('ctx-b'))
  expect(document.querySelector('[role=alert]')?.textContent).toContain('Watch unavailable')
  expect(document.querySelector('button[aria-label="Service port"]')?.textContent).toContain('8443')
  expect(startButton().disabled).toBe(true)
  const retry = [...document.querySelectorAll('button')].find((b) => b.textContent === 'Retry')!
  await act(async () => retry.click())
  expect(startButton().disabled).toBe(false)
  mocks.getServiceForwardPorts.mockResolvedValue(ports.slice(0, 1))
  await act(async () => mocks.events.get('Service')?.('ctx-b'))
  expect(document.querySelector('[role=alert]')?.textContent).toContain('8443 is no longer available')
  expect(startButton().disabled).toBe(true)
})
