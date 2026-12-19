import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

type ChangeHandler = (
  contextName: string,
  delta?: {
    upserts: unknown[]
    removed: string[]
    gen: number
    reset?: boolean
  },
) => void

const mocks = vi.hoisted(() => {
  const eventState: { handler: ChangeHandler | null } = { handler: null }
  return {
    setDetailDirty: vi.fn(),
    storeState: { detailDiscardRequest: 0 },
    eventState,
    getResourceYAML: vi.fn(),
    getCustomResourceYAML: vi.fn(),
    dryRunSaveResourceYAML: vi.fn(),
    saveResourceYAML: vi.fn(),
    onKubeChange: vi.fn((_kind: string, handler: ChangeHandler) => {
      eventState.handler = handler
      return vi.fn()
    }),
  }
})

vi.mock('@/lib/api', () => ({
  api: {
    getResourceYAML: mocks.getResourceYAML,
    getCustomResourceYAML: mocks.getCustomResourceYAML,
    dryRunSaveResourceYAML: mocks.dryRunSaveResourceYAML,
    saveResourceYAML: mocks.saveResourceYAML,
  },
}))

vi.mock('@/lib/events', () => ({
  deltaTouches: vi.fn(() => true),
  onKubeChange: mocks.onKubeChange,
}))

vi.mock('@/store/ui', () => ({
  useUIStore: (selector: (state: object) => unknown) =>
    selector({ globalReadOnly: false, setDetailDirty: mocks.setDetailDirty, ...mocks.storeState }),
}))

vi.mock('@/lib/monaco', () => ({
  Editor: ({ value, onChange }: { value: string; onChange: (value: string) => void }) =>
    <button data-testid="editor" onClick={() => onChange(`${value}# edited\n`)}>{value}</button>,
  DiffEditor: ({ original, modified, onMount, options }: {
    original: string
    modified: string
    options: { readOnly: boolean }
    onMount?: (editor: object) => void
  }) => (
    <div>
      <output data-testid="left">{original}</output>
      <output data-testid="right">{modified}</output>
      {!options.readOnly && onMount && <button onClick={() => onMount({
        getModel: () => null,
        getModifiedEditor: () => ({
          getValue: () => `${modified}# merged\n`,
          onDidChangeModelContent: (changed: () => void) => changed(),
        }),
        onDidDispose: vi.fn(),
      })}>Edit latest</button>}
    </div>
  ),
}))

vi.mock('./Copyable', () => ({
  CopyButton: ({ value }: { value: string }) => <output data-testid="copy-value">{value}</output>,
}))

vi.mock('./useThemeMode', () => ({
  useThemeMode: () => 'light',
}))

vi.mock('sonner', () => ({
  toast: {
    error: vi.fn(),
    success: vi.fn(),
  },
}))

import { ResourceYAMLTab } from './ResourceYAMLTab'

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function button(container: HTMLElement, label: string): HTMLButtonElement {
  const match = [...container.querySelectorAll('button')].find((candidate) =>
    candidate.textContent?.includes(label),
  )
  if (!(match instanceof HTMLButtonElement)) throw new Error(`Button not found: ${label}`)
  return match
}

describe('ResourceYAMLTab', () => {
  let container: HTMLDivElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    mocks.eventState.handler = null
    mocks.getResourceYAML.mockReset()
    mocks.getCustomResourceYAML.mockReset()
    mocks.dryRunSaveResourceYAML.mockReset()
    mocks.saveResourceYAML.mockReset()
    mocks.onKubeChange.mockClear()
    mocks.setDetailDirty.mockClear()
    mocks.storeState.detailDiscardRequest = 0
  })

  afterEach(() => {
    act(() => root.unmount())
    container.remove()
    vi.restoreAllMocks()
  })

  async function editPod() {
    await act(async () => root.render(<QueryClientProvider client={new QueryClient()}>
      <ResourceYAMLTab contextName="test-context" kind="Pod" namespace="default" name="api" />
    </QueryClientProvider>))
    await act(async () => button(container, 'Edit').click())
    await act(async () => container.querySelector<HTMLButtonElement>('[data-testid="editor"]')!.click())
  }

  async function clickAndFlush(label: string) {
    await act(async () => {
      button(document.body, label).click()
      await new Promise((resolve) => setTimeout(resolve, 0))
    })
  }

  it('warns about a live change and refreshes the displayed YAML on demand', async () => {
    const refresh = deferred<string>()
    mocks.getResourceYAML
      .mockResolvedValueOnce('metadata:\n  resourceVersion: "1"\n')
      .mockReturnValueOnce(refresh.promise)

    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false } },
    })
    await act(async () => {
      root.render(
        <QueryClientProvider client={queryClient}>
          <ResourceYAMLTab
            contextName="test-context"
            kind="Pod"
            namespace="default"
            name="api-pod"
          />
        </QueryClientProvider>,
      )
    })

    expect(container.querySelector('[data-testid="copy-value"]')?.textContent).toContain(
      'resourceVersion: "1"',
    )
    expect(mocks.onKubeChange).toHaveBeenCalledWith('Pod', expect.any(Function))

    act(() => {
      mocks.eventState.handler?.('test-context', {
        upserts: [{ namespace: 'default', name: 'api-pod' }],
        removed: [],
        gen: 2,
      })
    })

    expect(container.textContent).toContain('Resource changed in the cluster.')
    expect(button(container, 'Edit').disabled).toBe(true)

    act(() => button(container, 'Refresh').click())
    expect(container.textContent).toContain('Refreshing…')

    await act(async () => {
      refresh.resolve('metadata:\n  resourceVersion: "2"\n')
      await refresh.promise
    })

    expect(container.querySelector('[data-testid="copy-value"]')?.textContent).toContain(
      'resourceVersion: "2"',
    )
    expect(container.textContent).not.toContain('Resource changed in the cluster.')
    expect(button(container, 'Edit').disabled).toBe(false)
  })

  it('keeps the loaded YAML visible when a refresh fails', async () => {
    mocks.getResourceYAML
      .mockResolvedValueOnce('metadata:\n  resourceVersion: "1"\n')
      .mockRejectedValueOnce(new Error('temporary failure'))

    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false } },
    })
    await act(async () => {
      root.render(
        <QueryClientProvider client={queryClient}>
          <ResourceYAMLTab
            contextName="test-context"
            kind="Pod"
            namespace="default"
            name="api-pod"
          />
        </QueryClientProvider>,
      )
    })

    await act(async () => {
      button(container, 'Refresh').click()
    })

    expect(container.textContent).toContain('Refresh failed: Error: temporary failure')
    expect(container.querySelector('[data-testid="copy-value"]')?.textContent).toContain(
      'resourceVersion: "1"',
    )
  })

  it('guards edited drafts and clears the guard when editing is cancelled', async () => {
    mocks.getResourceYAML.mockResolvedValue('kind: Pod\n')
    const queryClient = new QueryClient()
    await act(async () => root.render(<QueryClientProvider client={queryClient}>
      <ResourceYAMLTab contextName="test-context" kind="Pod" namespace="default" name="api" />
    </QueryClientProvider>))
    await act(async () => button(container, 'Edit').click())
    await act(async () => container.querySelector<HTMLButtonElement>('[data-testid="editor"]')!.click())
    expect(mocks.setDetailDirty).toHaveBeenLastCalledWith(true)
    await act(async () => button(container, 'Cancel').click())
    expect(mocks.setDetailDirty).toHaveBeenLastCalledWith(false)
  })

  it('saves the reviewed draft with the review ID returned by the dry run', async () => {
    const original = 'kind: Pod\n'
    const edited = `${original}# edited\n`
    mocks.getResourceYAML.mockResolvedValue(original)
    mocks.dryRunSaveResourceYAML.mockResolvedValue({
      action: 'update', before: original, after: edited, reviewID: '42',
    })
    mocks.saveResourceYAML.mockResolvedValue(undefined)
    await editPod()
    await clickAndFlush('Review & apply')
    expect(mocks.dryRunSaveResourceYAML).toHaveBeenCalledWith('test-context', original, edited)
    expect(mocks.saveResourceYAML).not.toHaveBeenCalled()
    await act(async () => button(document.body, 'Apply').click())
    expect(mocks.saveResourceYAML).toHaveBeenCalledWith('test-context', original, edited, '42')
  })

  it('requires a new preview after a stale save and keeps the draft', async () => {
    const original = 'kind: Pod\n'
    const edited = `${original}# edited\n`
    mocks.getResourceYAML.mockResolvedValue(original)
    mocks.dryRunSaveResourceYAML
      .mockResolvedValueOnce({ action: 'update', before: original, after: edited, reviewID: 'first' })
      .mockResolvedValueOnce({ action: 'update', before: original, after: edited, reviewID: 'second' })
    mocks.saveResourceYAML.mockRejectedValueOnce('resource changed since preview').mockResolvedValueOnce(undefined)
    await editPod()
    await clickAndFlush('Review & apply')
    await clickAndFlush('Apply')
    expect(document.body.textContent).toContain('resource changed since preview')
    expect(() => button(document.body, 'Apply')).toThrow()
    await clickAndFlush('Review again')
    expect(mocks.dryRunSaveResourceYAML).toHaveBeenCalledTimes(2)
    expect(mocks.saveResourceYAML).toHaveBeenCalledTimes(1)
    await clickAndFlush('Apply')
    expect(mocks.saveResourceYAML).toHaveBeenLastCalledWith('test-context', original, edited, 'second')
  })

  it('preserves a dirty draft on refresh and reviews a manual merge against the latest YAML', async () => {
    const original = 'kind: Pod\n'
    const latest = 'kind: Pod\nmetadata: {name: api}\n'
    mocks.getResourceYAML.mockResolvedValueOnce(original).mockResolvedValue(latest)
    mocks.dryRunSaveResourceYAML.mockRejectedValueOnce('resource changed at /spec/containers')
      .mockResolvedValueOnce({ action: 'update', before: latest, after: latest, reviewID: 'new' })
    await editPod()
    await clickAndFlush('Refresh')
    expect(document.querySelector('[data-testid="left"]')?.textContent).toBe(`${original}# edited\n`)
    expect(document.querySelector('[data-testid="right"]')?.textContent).toBe(latest)
    expect(button(document.body, 'Use merged draft').disabled).toBe(true)
    await clickAndFlush('Back to draft')
    await clickAndFlush('Review & apply')
    expect(mocks.dryRunSaveResourceYAML).toHaveBeenCalledWith('test-context', original, `${original}# edited\n`)
    await clickAndFlush('Compare latest')
    await clickAndFlush('Edit latest')
    await clickAndFlush('Use merged draft')
    expect(mocks.setDetailDirty).toHaveBeenLastCalledWith(true)
    await clickAndFlush('Review & apply')
    expect(mocks.dryRunSaveResourceYAML).toHaveBeenLastCalledWith('test-context', latest, `${latest}# merged\n`)
    expect(mocks.saveResourceYAML).not.toHaveBeenCalled()
  })

  it('keeps the draft and its baseline when loading the latest YAML fails', async () => {
    const original = 'kind: Pod\n'
    mocks.getResourceYAML.mockResolvedValueOnce(original).mockRejectedValueOnce('offline')
    mocks.dryRunSaveResourceYAML.mockRejectedValueOnce('offline')
    await editPod()
    await clickAndFlush('Refresh')
    expect(container.textContent).toContain('Refresh failed: offline')
    await clickAndFlush('Review & apply')
    expect(mocks.dryRunSaveResourceYAML).toHaveBeenCalledWith('test-context', original, `${original}# edited\n`)
  })

  it('drops the draft on a confirmed discard even when it stays mounted', async () => {
    mocks.getResourceYAML.mockResolvedValue('kind: Pod\n')
    const queryClient = new QueryClient()
    const tab = () => <QueryClientProvider client={queryClient}>
      <ResourceYAMLTab contextName="test-context" kind="Pod" namespace="default" name="api" />
    </QueryClientProvider>
    await act(async () => root.render(tab()))
    await act(async () => button(container, 'Edit').click())
    await act(async () => container.querySelector<HTMLButtonElement>('[data-testid="editor"]')!.click())
    expect(mocks.setDetailDirty).toHaveBeenLastCalledWith(true)
    mocks.storeState.detailDiscardRequest = 1
    await act(async () => root.render(tab()))
    expect(mocks.setDetailDirty).toHaveBeenLastCalledWith(false)
    expect(container.textContent).not.toContain('# edited')
    expect(button(container, 'Edit')).toBeTruthy()
  })
})
