import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { PortForwardInfo } from '@/lib/api'
import { usePortForwards } from '@/store/portForwards'
import { PortForwardIndicator } from './PortForwardIndicator'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const mocks = vi.hoisted(() => ({
  stopPortForward: vi.fn(),
  pinPortForward: vi.fn(),
  unpinPortForward: vi.fn(),
  startPinnedForward: vi.fn(),
  nextPortForwardPod: vi.fn(),
}))

vi.mock('@/lib/api', () => ({ api: mocks }))
vi.mock('@/lib/runtime', () => ({ BrowserOpenURL: vi.fn() }))
vi.mock('@/store/ui', () => ({ useActiveContexts: () => ['connected'] }))

function forward(over: Partial<PortForwardInfo>): PortForwardInfo {
  return {
    id: 'pf-1', context: 'connected', namespace: 'apps', podName: 'web-a', localPort: 8080, remotePort: 80,
    status: 'ready', error: '', serviceName: 'web', workloadKind: '', workloadName: '', mode: 'single',
    protocol: 'http', readyPods: 1, nextPod: '', targetPort: 8080, targets: [], pinned: false, ...over,
  }
}

let root: Root
let host: HTMLElement

beforeEach(async () => {
  vi.clearAllMocks()
  host = document.body.appendChild(document.createElement('div'))
  root = createRoot(host)
  await act(async () => root.render(
    <QueryClientProvider client={new QueryClient()}><PortForwardIndicator /></QueryClientProvider>,
  ))
})

afterEach(async () => {
  await act(async () => root.unmount())
  host.remove()
  usePortForwards.setState({ list: [] })
})

function trigger() {
  return host.querySelector<HTMLButtonElement>('button[aria-label="Port-forwards"]')!
}

async function show(...list: PortForwardInfo[]) {
  await act(async () => usePortForwards.setState({ list }))
  if (!document.querySelector('ul')) await act(async () => trigger().click())
}

function button(label: string) {
  return document.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)
}

it('toggles the pin of a running forward and stops it separately', async () => {
  await show(forward({}))
  await act(async () => button('Pin port-forward')!.click())
  expect(mocks.pinPortForward).toHaveBeenCalledWith('pf-1')
  await show(forward({ id: 'pin-1', pinned: true }))
  await act(async () => button('Unpin port-forward')!.click())
  expect(mocks.unpinPortForward).toHaveBeenCalledWith('pin-1')
  await act(async () => button('Stop port-forward')!.click())
  expect(mocks.stopPortForward).toHaveBeenCalledWith('pin-1')
})

it('starts or removes a stopped pin and leaves it out of the running count', async () => {
  await show(forward({}), forward({ id: 'pin-1', pinned: true, status: 'stopped', podName: '' }))
  expect(trigger().textContent).toBe('1 forward')
  expect(document.body.textContent).toContain('Pinned · Stopped')
  expect(document.body.textContent).not.toContain('Disconnect all')
  await act(async () => button('Start port-forward')!.click())
  expect(mocks.startPinnedForward).toHaveBeenCalledWith('pin-1')
  await act(async () => button('Remove pinned port-forward')!.click())
  expect(mocks.unpinPortForward).toHaveBeenCalledWith('pin-1')
  expect(mocks.stopPortForward).not.toHaveBeenCalled()
})

it('waits for the context of a disconnected pin instead of offering a start', async () => {
  await show(forward({ id: 'pin-1', context: 'elsewhere', pinned: true, status: 'stopped' }))
  expect(trigger().textContent).toBe('No forwards')
  expect(document.body.textContent).toContain('Starts when this context connects')
  expect(button('Start port-forward')).toBeNull()
  expect(button('Remove pinned port-forward')).not.toBeNull()
})

it('retries a failed pin but cannot pin a failed forward', async () => {
  await show(forward({ id: 'pin-1', pinned: true, status: 'error', error: 'address already in use' }))
  expect(document.body.textContent).toContain('address already in use')
  await act(async () => button('Retry port-forward')!.click())
  expect(mocks.startPinnedForward).toHaveBeenCalledWith('pin-1')
  await show(forward({ status: 'error', error: 'lost connection to pod' }))
  expect(button('Pin port-forward')).toBeNull()
  expect(button('Retry port-forward')).toBeNull()
})

it('describes a pinned Pod forward by its workload', async () => {
  await show(forward({ id: 'pin-1', serviceName: '', protocol: '', workloadKind: 'Deployment', workloadName: 'web', pinned: true }))
  expect(document.body.textContent).toContain('127.0.0.1:8080 → deployment/web:80')
  expect(document.body.textContent).toContain('web-a:8080')
  expect(document.body.textContent).toContain('Next Pod')
  await show(forward({ id: 'pin-2', serviceName: '', protocol: '', workloadKind: 'Pod', workloadName: 'db-0', podName: 'db-0', pinned: true }))
  expect(document.body.textContent).not.toContain('Next Pod')
})
