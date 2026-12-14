import { useEffect, useMemo, useState } from 'react'
import { defaultFilter } from 'cmdk'
import { Box } from 'lucide-react'
import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from '@/components/ui/command'
import { api, type PodInfo } from '@/lib/api'
import { onKubeChange } from '@/lib/events'
import { applyDeltaToList } from '@/lib/applyDelta'
import { useContextResourceData } from '@/features/_shared/useContextResourceData'
import { useResources } from '@/store/resources'
import { useActiveContexts, useIsAggregated, useUIStore } from '@/store/ui'

type Hit = { pod: PodInfo; ctx: string }

const MAX_RENDERED_PODS = 100

export function PodSearchPalette() {
  const [open, setOpen] = useState(false)
  const activeContexts = useActiveContexts()
  const isAggregated = useIsAggregated()
  const [query, setQuery] = useState('')
  const close = () => {
    setOpen(false)
    setQuery('')
  }

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'p' && (e.metaKey || e.ctrlKey)) {
        e.preventDefault()
        setQuery('')
        setOpen((o) => !o)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  return (
    <CommandDialog
      open={open}
      onOpenChange={(next) => next ? setOpen(true) : close()}
      title="Pod search"
      description="Jump to any pod across active contexts"
      shouldFilter={false}
    >
      <CommandInput
        value={query}
        onValueChange={setQuery}
        placeholder={
          isAggregated
            ? `Search pods across ${activeContexts.length} contexts…`
            : 'Search pods (namespace, name)…'
        }
      />
      {open && (
        <PodSearchResults
          key={JSON.stringify(activeContexts)}
          activeContexts={activeContexts}
          query={query}
          close={close}
        />
      )}
    </CommandDialog>
  )
}

function useSearchPods(activeContexts: string[]) {
  // Search spans all namespaces. Seed from the table while loading, but never
  // overwrite its scoped rows or apply the same delta twice to a shared list.
  const { data: podsByCtx, setData } = useContextResourceData<PodInfo>(activeContexts)
  const cached = useResources((s) => activeContexts.every((ctx) => podsByCtx[ctx]) ? null : s.pods)

  useEffect(() => {
    let cancelled = false
    const subscriptions = activeContexts.map((ctx) => {
      let pods: PodInfo[] | undefined
      let gen: number | undefined
      let loading = false
      let dirty = false
      const reload = async () => {
        if (loading) {
          dirty = true
          return
        }
        loading = true
        try {
          const list = await api.listPods(ctx, '')
          if (cancelled) return
          pods = list ?? []
          gen = undefined
          setData(ctx, pods)
        } catch {
          // Keep the last display, but require a fresh baseline on the next event.
          pods = undefined
        } finally {
          loading = false
          if (!cancelled && dirty) {
            dirty = false
            void reload()
          }
        }
      }
      const unsubscribe = onKubeChange('Pod', (changed, delta) => {
        if (changed !== ctx) return
        if (loading || !pods || !delta || delta.reset || (gen !== undefined && delta.gen !== gen + 1)) {
          void reload()
          return
        }
        gen = delta.gen
        const next = applyDeltaToList(pods, delta.upserts as PodInfo[], delta.removed)
        if (next !== pods) setData(ctx, next)
        pods = next
      })
      void reload()
      return unsubscribe
    })
    return () => {
      cancelled = true
      subscriptions.forEach((unsubscribe) => unsubscribe())
    }
  }, [activeContexts, setData])

  return useMemo(() => {
    const out: Hit[] = []
    for (const ctx of activeContexts) {
      for (const pod of podsByCtx[ctx] ?? cached?.[ctx] ?? []) out.push({ pod, ctx })
    }
    out.sort((a, b) => a.pod.namespace.localeCompare(b.pod.namespace) || a.pod.name.localeCompare(b.pod.name))
    return out
  }, [podsByCtx, cached, activeContexts])
}

type ResultsProps = { activeContexts: string[]; query: string; close: () => void }

function PodSearchResults({ activeContexts, query, close }: ResultsProps) {
  const hits = useSearchPods(activeContexts)
  const isAggregated = useIsAggregated()
  const openResourceInView = useUIStore((s) => s.openResourceInView)
  const matchingHits = useMemo(() => {
    const search = query.trim()
    if (search.length === 0) return hits

    return hits
      .map((hit) => ({
        hit,
        score: defaultFilter(`${hit.pod.namespace} ${hit.pod.name} ${hit.ctx}`, search),
      }))
      .filter(({ score }) => score > 0)
      .sort((a, b) => b.score - a.score)
      .map(({ hit }) => hit)
  }, [hits, query])

  const visibleHits = matchingHits.slice(0, MAX_RENDERED_PODS)
  const hiddenHitCount = matchingHits.length - visibleHits.length

  return (
    <>
      <CommandList>
        <CommandEmpty>
          {activeContexts.length === 0 ? 'Select a context first.' : 'No matching pods.'}
        </CommandEmpty>
        {visibleHits.length > 0 && (
          <CommandGroup heading={`Pods (${matchingHits.length})`}>
            {visibleHits.map(({ pod: p, ctx }) => (
              <CommandItem
                key={`${ctx}/${p.namespace}/${p.name}`}
                value={`${p.namespace} ${p.name} ${ctx}`}
                onSelect={() => {
                  openResourceInView('pods', {
                    kind: 'Pod',
                    namespace: p.namespace,
                    name: p.name,
                    context: ctx,
                  })
                  close()
                }}
              >
                <Box />
                <div className="min-w-0 flex-1">
                  <div className="truncate text-sm">{p.name}</div>
                  <div className="truncate text-[10px] text-muted-foreground">
                    {p.namespace} · {p.status} · {p.ready}
                  </div>
                </div>
                {isAggregated && (
                  <span className="ml-2 shrink-0 rounded bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground">
                    {ctx}
                  </span>
                )}
              </CommandItem>
            ))}
          </CommandGroup>
        )}
      </CommandList>
      <div
        className={
          hiddenHitCount > 0
            ? 'border-t border-border/50 px-3 py-2 text-center text-xs text-muted-foreground'
            : 'sr-only'
        }
        aria-live="polite"
        aria-atomic="true"
      >
        {hiddenHitCount > 0
          ? `Showing ${MAX_RENDERED_PODS} of ${matchingHits.length} matching pods. Refine your search to narrow the list.`
          : ''}
      </div>
    </>
  )
}
