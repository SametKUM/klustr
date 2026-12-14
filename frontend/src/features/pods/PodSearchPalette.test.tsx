import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { PodInfo } from '@/lib/api'
import type { KubeDelta } from '@/lib/events'
import { useResources } from '@/store/resources'
import { PodSearchPalette } from './PodSearchPalette'

const mocks = vi.hoisted(() => ({
  contexts: ['a', 'b'],
  handlers: new Set<(ctx: string, delta?: KubeDelta) => void>(),
  listPods: vi.fn<(ctx: string, ns: string) => Promise<PodInfo[]>>(),
  open: vi.fn(),
}))
vi.mock('@/lib/api', () => ({ api: { listPods: mocks.listPods } }))
vi.mock('@/lib/events', () => ({
  onKubeChange: (_kind: string, handler: (ctx: string, delta?: KubeDelta) => void) => {
    mocks.handlers.add(handler)
    return () => mocks.handlers.delete(handler)
  },
}))
vi.mock('@/store/ui', () => ({
  useActiveContexts: () => mocks.contexts,
  useIsAggregated: () => mocks.contexts.length > 1,
  useUIStore: (select: (s: object) => unknown) => select({ openResourceInView: mocks.open }),
}))
vi.mock('@/components/ui/command', () => {
  const wrap = ({ children }: { children: ReactNode }) => <div>{children}</div>
  return {
    CommandDialog: wrap, CommandList: wrap, CommandGroup: wrap,
    CommandInput: () => null, CommandEmpty: () => null,
    CommandItem: ({ value, onSelect }: { value: string; onSelect: () => void }) =>
      <button onClick={onSelect}>{value}</button>,
  }
})

const pod = (name: string) => ({ namespace: 'ns', name } as PodInfo)
let container: HTMLDivElement
let root: Root
beforeEach(() => {
  container = document.createElement('div')
  root = createRoot(container)
  mocks.listPods.mockReset().mockImplementation(async (ctx) => [pod(ctx)])
  mocks.open.mockReset()
  act(() => root.render(<PodSearchPalette />))
})
afterEach(() => {
  act(() => root.unmount())
  useResources.getState().reset()
})

async function toggle() {
  await act(async () => {
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'p', ctrlKey: true }))
  })
}
async function change(gen: number) {
  await act(async () => {
    mocks.handlers.forEach((fn) => fn('a', { gen, upserts: [pod('new')], removed: ['ns/a'] }))
  })
}

it('does no work while closed and applies ordered deltas without touching the scoped table', async () => {
  const scoped = [pod('scoped')]
  act(() => useResources.getState().setPods('a', scoped))
  expect(container.textContent).toBe('')
  expect(mocks.handlers.size).toBe(0)
  expect(mocks.listPods).not.toHaveBeenCalled()
  await toggle()
  expect(mocks.listPods).toHaveBeenCalledWith('a', '')
  expect(container.textContent).toContain('ns a a')
  await change(5)
  await change(6)
  expect(mocks.listPods).toHaveBeenCalledTimes(2)
  expect(container.textContent).not.toContain('ns a a')
  expect(container.textContent).toContain('ns new a')
  expect(container.textContent).toContain('ns b b')
  expect(useResources.getState().pods.a).toBe(scoped)
  await change(8)
  expect(mocks.listPods).toHaveBeenCalledTimes(3)
  expect(mocks.listPods).toHaveBeenLastCalledWith('a', '')
  act(() => container.querySelector('button')!.click())
  expect(mocks.open).toHaveBeenCalledWith('pods', { kind: 'Pod', namespace: 'ns', name: 'a', context: 'a' })
  expect(mocks.handlers.size).toBe(0)
})

function pendingPods() {
  let resolve!: (pods: PodInfo[]) => void
  const promise = new Promise<PodInfo[]>((done) => { resolve = done })
  return { promise, resolve }
}

it('coalesces changes during a load and ignores late responses after close', async () => {
  const first = pendingPods()
  const trailing = pendingPods()
  mocks.listPods.mockReturnValueOnce(first.promise).mockResolvedValueOnce([]).mockReturnValueOnce(trailing.promise)
  await toggle()
  await change(1)
  await change(2)
  expect(mocks.listPods).toHaveBeenCalledTimes(2)
  await act(async () => first.resolve([pod('initial')]))
  expect(mocks.listPods).toHaveBeenCalledTimes(3)
  await toggle()
  await toggle()
  await act(async () => trailing.resolve([pod('late')]))
  expect(container.textContent).not.toContain('ns late a')
  expect(container.textContent).toContain('ns a a')
})
