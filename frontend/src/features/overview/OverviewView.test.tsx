import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { OverviewView } from './OverviewView'

const mocks = vi.hoisted(() => ({
  contexts: ['a', 'b'],
  handlers: new Map<string, (ctx: string) => void>(),
  overview: vi.fn(async () => null),
  warnings: vi.fn(async () => []),
}))

vi.mock('@/lib/api', () => ({
  api: {
    getClusterOverview: mocks.overview,
    listClusterWarningEvents: mocks.warnings,
    listContexts: async () => ({ contexts: [] }),
    pingContext: async () => null,
    isMetricsServerKlustrManaged: async () => false,
  },
}))
vi.mock('@/store/ui', () => ({
  useActiveContexts: () => mocks.contexts,
  useIsAggregated: () => true,
  useUIStore: () => undefined,
}))
vi.mock('@/lib/events', () => ({
  onKubeChange: (kind: string, handler: (ctx: string) => void) => {
    mocks.handlers.set(kind, handler)
    return () => mocks.handlers.delete(kind)
  },
}))
vi.mock('@/lib/nowTick', () => ({ useNowTick: () => 0 }))
vi.mock('@/features/_shared/MetricsServerInstaller', () => ({ MetricsServerInstaller: () => null }))
vi.mock('@/features/_shared/MetricsServerUninstaller', () => ({ MetricsServerUninstaller: () => null }))

it('limits change bursts to the affected cluster and retains the periodic refresh', async () => {
  vi.useFakeTimers()
  const root = createRoot(document.createElement('div'))
  try {
    await act(async () => root.render(<OverviewView />))
    expect(mocks.overview).toHaveBeenCalledTimes(2)
    mocks.overview.mockClear()
    mocks.warnings.mockClear()
    mocks.handlers.get('Pod')?.('b')
    mocks.handlers.get('Namespace')?.('b')
    await act(async () => { vi.advanceTimersByTime(300) })
    expect(mocks.overview.mock.calls).toEqual([['b']])
    expect(mocks.warnings.mock.calls).toEqual([['b', 50]])
    await act(async () => { vi.advanceTimersByTime(14_700) })
    expect(mocks.overview.mock.calls).toEqual([['b'], ['a'], ['b']])
    expect(mocks.warnings).toHaveBeenCalledTimes(3)
    mocks.handlers.get('Node')?.('a')
  } finally {
    act(() => root.unmount())
    vi.useRealTimers()
  }
  expect(mocks.handlers.size).toBe(0)
})
