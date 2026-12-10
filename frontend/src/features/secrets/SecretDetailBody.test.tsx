import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ResourceManager } from '@/lib/api'
import { ResourceManagersContext } from '@/features/_shared/useResourceManagers'
import { SecretDetailBody } from './SecretDetailBody'

const { revealSecretValue, patchSecretValue, settings } = vi.hoisted(() => ({
  revealSecretValue: vi.fn(),
  patchSecretValue: vi.fn(),
  settings: { globalReadOnly: false },
}))

vi.mock('@/lib/api', () => ({ api: { revealSecretValue, patchSecretValue } }))
vi.mock('@/store/ui', () => ({ useUIStore: (select: (state: typeof settings) => unknown) => select(settings) }))
vi.mock('@/features/_shared/useResourceDetail', () => ({
  useResourceDetail: () => ({
    detail: { uid: 'example-id', type: 'Opaque', keys: [{ key: 'config.txt', size: 6 }] },
    error: null,
  }),
}))

describe('Secret Overview value editing', () => {
  let container: HTMLDivElement
  let root: Root

  const render = (managers: ResourceManager[] = []) => act(() => root.render(
    <ResourceManagersContext.Provider value={managers}>
      <SecretDetailBody contextName="test-context" namespace="example" name="sample" />
    </ResourceManagersContext.Provider>,
  ))
  const edit = () => container.querySelector<HTMLButtonElement>('button[aria-label="Edit config.txt"]')!

  const reveal = async () => {
    const button = [...container.querySelectorAll('button')].find((candidate) => candidate.textContent === 'Reveal')!
    await act(async () => button.click())
  }

  beforeEach(() => {
    vi.useFakeTimers()
    settings.globalReadOnly = false
    revealSecretValue.mockReset().mockResolvedValue({ value: 'before', binary: false })
    patchSecretValue.mockReset().mockResolvedValue(undefined)
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => root.unmount())
    container.remove()
    vi.useRealTimers()
  })

  it('keeps a multiline draft through re-masking and clears it after saving', async () => {
    render()
    expect(edit().disabled).toBe(false)
    await act(async () => edit().click())
    expect(revealSecretValue).toHaveBeenCalledOnce()
    const textarea = container.querySelector('textarea')!
    expect(textarea.value).toBe('before')
    const replacement = ' first\nsecond \n'
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(textarea, replacement)
      textarea.dispatchEvent(new Event('input', { bubbles: true }))
    })
    act(() => { vi.advanceTimersByTime(30_000) })
    expect(container.querySelector('textarea')?.value).toBe(replacement)
    const save = container.querySelector<HTMLButtonElement>('button[type="submit"]')!
    await act(async () => save.click())
    expect(patchSecretValue).toHaveBeenCalledExactlyOnceWith('test-context', 'example', 'sample', 'config.txt', replacement)
    expect(container.querySelector('textarea')).toBeNull()
    expect(container.textContent).not.toContain('before')
    expect(edit().disabled).toBe(false)
  })

  it('reveals a binary value instead of editing it, and disables editing in read-only mode', async () => {
    revealSecretValue.mockResolvedValueOnce({ value: '/w==', binary: true })
    render()
    await act(async () => edit().click())
    expect(container.querySelector('textarea')).toBeNull()
    expect(container.textContent).toContain('binary — shown as base64')
    expect(edit().disabled).toBe(true)
    expect(edit().title).toBe('Binary values can only be edited in YAML')
    const hide = [...container.querySelectorAll('button')].find((candidate) => candidate.textContent === 'Hide')!
    act(() => hide.click())
    settings.globalReadOnly = true
    render()
    expect(edit().disabled).toBe(true)
    expect(edit().title).toBe('Read-only mode — editing is disabled')
    expect(patchSecretValue).not.toHaveBeenCalled()
  })

  it('warns in the editor when an owner will revert the value', async () => {
    const argo = {
      tool: 'argocd',
      kind: 'Application',
      context: 'test-context',
      namespace: 'argocd',
      name: 'example-app',
      revertsDrift: true,
      revertReason: 'self-heal is on',
      ignoredFields: [],
    } as unknown as ResourceManager
    const warning = () => container.querySelector('[role="note"]')
    render([argo])
    await reveal()
    await act(async () => edit().click())
    expect(revealSecretValue).toHaveBeenCalledOnce()
    expect(warning()?.textContent).toContain('will revert this change because self-heal is on')
    render([{ ...argo, ignoredFields: ['/data'] }])
    expect(warning()).toBeNull()
  })
})
