import { onKubeChange } from '@/lib/events'

// Keep all contexts touched in the debounce window. One busy context
// shouldn't trigger fresh reads of every other connected cluster.
export function watchOverviewChanges(
  kinds: string[],
  contexts: string[],
  refresh: (changed: string[]) => void,
) {
  const pending = new Set<string>()
  let timer: number | undefined
  const unsubs = kinds.map((kind) => onKubeChange(kind, (ctx) => {
    if (!contexts.includes(ctx)) return
    pending.add(ctx)
    if (timer !== undefined) return
    timer = window.setTimeout(() => {
      timer = undefined
      const changed = [...pending]
      pending.clear()
      refresh(changed)
    }, 300)
  }))
  return () => {
    window.clearTimeout(timer)
    unsubs.forEach((unsub) => unsub())
  }
}
