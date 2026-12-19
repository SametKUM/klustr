import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { RefreshCw } from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { parseDocument } from 'yaml'
import { api, type MutationDiff } from '@/lib/api'
import { deltaTouches, onKubeChange } from '@/lib/events'
import { useUIStore } from '@/store/ui'
import { Spinner } from '@/components/ui/spinner'
import { CopyButton } from './Copyable'
import { GitOpsRevertWarning } from './GitOpsRevertWarning'
import { useManagers } from './useResourceManagers'

const Editor = lazy(() => import('@/lib/monaco').then((m) => ({ default: m.Editor })))
const DiffEditor = lazy(() =>
  import('@/lib/monaco').then((m) => ({ default: m.DiffEditor })),
)

import { useThemeMode } from './useThemeMode'

type Props = {
  contextName: string | null
  kind: string
  namespace: string
  name: string
  gvr?: { group: string; version: string; resource: string }
}

// K8s "invalid"/"immutable" errors echo the entire offending object inline, so
// the operative message ("field is immutable") drowns in a wall of JSON.
// Collapse the dumped object to a placeholder so the summary line stays legible
// — the full server response is still available below it.
function summarizeServerError(raw: string): string {
  return raw
    .replace(/\{.*\}/s, '{…}')
    .replace(/\s+/g, ' ')
    .trim()
}

export function ResourceYAMLTab({ contextName, kind, namespace, name, gvr }: Props) {
  const theme = useThemeMode()
  const readOnly = useUIStore((s) => s.globalReadOnly)
  const setDetailDirty = useUIStore((s) => s.setDetailDirty)
  const managers = useManagers()
  const [source, setSource] = useState<string>('')
  const [draft, setDraft] = useState<string>('')
  const [loadError, setLoadError] = useState<string | null>(null)
  const [refreshError, setRefreshError] = useState<string | null>(null)
  const [editing, setEditing] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const [refreshing, setRefreshing] = useState(false)
  const [stale, setStale] = useState(false)
  const [diffOpen, setDiffOpen] = useState(false)
  const [latest, setLatest] = useState<string | null>(null)
  const requestRef = useRef(0)
  const gvrGroup = gvr?.group ?? ''
  const gvrVersion = gvr?.version ?? ''
  const gvrResource = gvr?.resource
  const changeKind = gvrResource ? `cr:${gvrGroup}/${gvrResource}` : kind

  const loadYAML = useCallback(async (mode: 'load' | 'refresh' | 'compare') => {
    if (!contextName) return
    const request = ++requestRef.current
    if (mode !== 'load') {
      setRefreshing(true)
      setRefreshError(null)
    } else {
      setLatest(null)
      setLoaded(false)
      setLoadError(null)
      setRefreshError(null)
      setStale(false)
    }
    const fetcher = gvrResource
      ? api.getCustomResourceYAML(contextName, gvrGroup, gvrVersion, gvrResource, namespace, name)
      : api.getResourceYAML(contextName, kind, namespace, name)

    try {
      const yaml = await fetcher
      if (request !== requestRef.current) return
      if (mode === 'compare') {
        // Changing the baseline alone would turn unrelated live updates into
        // deletions in the old draft. Keep both until the user merges them.
        setLatest(yaml)
        setStale(false)
        return
      }
      setSource(yaml)
      setDraft(yaml)
      setLoaded(true)
      setStale(false)
    } catch (e: unknown) {
      if (request !== requestRef.current) return
      if (mode !== 'load') {
        setRefreshError(String(e))
      } else {
        setLoadError(String(e))
        setLoaded(true)
      }
    } finally {
      if (request === requestRef.current) setRefreshing(false)
    }
  }, [contextName, gvrGroup, gvrVersion, gvrResource, namespace, name, kind])

  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect -- Resource identity starts a fresh remote YAML lifecycle.
    void loadYAML('load')
    return () => {
      requestRef.current += 1
    }
  }, [loadYAML])

  useEffect(() => {
    if (!contextName) return
    return onKubeChange(changeKind, (changedContext, delta) => {
      if (changedContext !== contextName) return
      if (delta && !delta.reset && !deltaTouches(delta, namespace, name)) return
      setStale(true)
    })
  }, [contextName, changeKind, namespace, name])

  const dryRun = useMutation({
    mutationFn: async (): Promise<MutationDiff> => {
      if (!contextName) throw new Error('no context')
      return api.dryRunSaveResourceYAML(contextName, source, draft)
    },
  })

  const apply = useMutation({
    mutationFn: async () => {
      if (!contextName) throw new Error('no context')
      if (!dryRun.data) throw new Error('Review the changes before applying')
      await api.saveResourceYAML(contextName, source, draft, dryRun.data.reviewID)
    },
    onSuccess: () => {
      toast.success(`Applied ${kind.toLowerCase()}/${name}`)
      setSource(draft)
      setEditing(false)
      setDiffOpen(false)
    },
  })

  const openReview = () => {
    apply.reset()
    dryRun.reset()
    setDiffOpen(true)
    dryRun.mutate()
  }

  const compareLatest = () => {
    setDiffOpen(false)
    apply.reset()
    dryRun.reset()
    void loadYAML('compare')
  }

  const discardRequest = useUIStore((s) => s.detailDiscardRequest)
  const [handledDiscard, setHandledDiscard] = useState(discardRequest)
  if (handledDiscard !== discardRequest) {
    setHandledDiscard(discardRequest)
    setLatest(null)
    setDiffOpen(false)
    setDraft(source)
    setEditing(false)
  }

  const dirty = draft !== source
  useEffect(() => {
    setDetailDirty(editing && dirty)
    return () => setDetailDirty(false)
  }, [editing, dirty, setDetailDirty])

  const reviewError = dryRun.error ?? apply.error
  const reviewErrorFull = reviewError != null ? String(reviewError) : ''
  const reviewErrorSummary = summarizeServerError(reviewErrorFull)

  const formatDraft = () => {
    if (!draft.trim()) return
    try {
      const doc = parseDocument(draft)
      if (doc.errors.length > 0) {
        toast.error('Cannot format: invalid YAML')
        return
      }
      const formatted = doc.toString({ indent: 2 })
      if (formatted !== draft) setDraft(formatted)
    } catch {
      toast.error('Cannot format: invalid YAML')
    }
  }

  return (
    <div data-resource-yaml className="flex h-full min-h-0 flex-col">
      <div className="flex items-center gap-2 border-b border-border px-4 py-2 text-xs">
        <span className="text-muted-foreground">YAML</span>
        <Button
          type="button"
          size="xs"
          variant="outline"
          onClick={() => editing && dirty ? compareLatest() : void loadYAML('refresh')}
          disabled={!loaded || !!loadError || refreshing || apply.isPending || dryRun.isPending}
          title={editing && dirty ? 'Compare your draft with the latest YAML' : 'Refresh YAML'}
        >
          <RefreshCw className={`size-3 ${refreshing ? 'animate-spin' : ''}`} />
          {refreshing ? 'Refreshing…' : 'Refresh'}
        </Button>
        {editing ? (
          <>
            <Button
              type="button"
              size="xs"
              variant="outline"
              onClick={() => {
                setDraft(source)
                setEditing(false)
                apply.reset()
              }}
              disabled={apply.isPending || refreshing}
            >
              Cancel
            </Button>
            <Button
              type="button"
              size="xs"
              variant="outline"
              onClick={formatDraft}
              disabled={apply.isPending || refreshing}
            >
              Format
            </Button>
            <Button
              type="button"
              size="xs"
              onClick={openReview}
              disabled={!dirty || apply.isPending || refreshing}
            >
              Review & apply
            </Button>
          </>
        ) : (
          <Button
            type="button"
            size="xs"
            variant="outline"
            onClick={() => {
              setLatest(null)
              setEditing(true)
            }}
            disabled={!loaded || !!loadError || readOnly || stale || refreshing}
            title={
              readOnly
                ? 'Read-only mode — editing is disabled'
                : stale
                  ? 'Refresh the latest YAML before editing'
                  : undefined
            }
          >
            Edit
          </Button>
        )}
        <span className="ml-auto text-muted-foreground">
          {editing && dirty ? '● unsaved changes' : null}
        </span>
        {loaded && !loadError && (
          <CopyButton
            value={editing ? draft : source}
            toastLabel="YAML"
            ariaLabel="Copy YAML"
            iconClassName="size-3.5"
          />
        )}
      </div>
      {stale && (
        <div className="border-b border-amber-500/40 bg-amber-500/10 px-4 py-2 text-xs text-amber-700 dark:text-amber-300">
          Resource changed in the cluster.{' '}
          {editing && dirty
            ? 'Refresh to compare the latest YAML with your draft.'
            : 'Refresh to load the latest YAML.'}
        </div>
      )}
      {editing && <GitOpsRevertWarning managers={managers} className="border-b px-4 py-2" />}
      {loadError && (
        <div className="border-b border-destructive/40 bg-destructive/10 px-4 py-2 text-xs font-mono text-destructive break-words">
          {loadError}
        </div>
      )}
      {refreshError && (
        <div className="border-b border-destructive/40 bg-destructive/10 px-4 py-2 text-xs font-mono text-destructive break-words">
          Refresh failed: {refreshError}
        </div>
      )}
      {apply.error && (
        <div className="border-b border-destructive/40 bg-destructive/10 px-4 py-2 text-xs font-mono text-destructive break-words">
          {String(apply.error)}
        </div>
      )}
      <div className="min-h-0 flex-1">
        <Suspense fallback={<div className="flex h-full items-center justify-center text-xs text-muted-foreground">Loading editor…</div>}>
          {loaded && !loadError && (
            <Editor
              height="100%"
              language="yaml"
              value={editing ? draft : source}
              onChange={(v) => setDraft(v ?? '')}
              theme={theme === 'dark' ? 'vs-dark' : 'vs-light'}
              options={{
                readOnly: !editing || refreshing,
                minimap: { enabled: false },
                lineNumbers: 'on',
                scrollBeyondLastLine: false,
                wordWrap: 'on',
                folding: true,
                fontSize: 12,
                fontFamily:
                  '"JetBrains Mono", "Geist Mono", ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace',
                tabSize: 2,
                automaticLayout: true,
              }}
            />
          )}
        </Suspense>
      </div>
      {editing && latest !== null && (
        <YAMLMergeDialog
          draft={draft}
          latest={latest}
          onCancel={() => {
            if (latest !== source) setStale(true)
            setLatest(null)
          }}
          onMerge={(merged) => {
            setSource(latest)
            setDraft(merged)
            setLatest(null)
          }}
        />
      )}
      <Dialog
        open={diffOpen}
        onOpenChange={(o) => !apply.isPending && !dryRun.isPending && setDiffOpen(o)}
      >
        <DialogContent className="flex h-[80vh] flex-col gap-0 overflow-hidden p-0 sm:max-w-5xl">
          <DialogHeader className="border-b border-border px-6 py-4">
            <DialogTitle className="flex items-center gap-2">
              Apply changes to {kind.toLowerCase()}/{name}
              {dryRun.data && (
                <span className="rounded bg-muted px-1.5 py-0.5 font-mono text-[10px] uppercase tracking-wide text-muted-foreground">
                  {dryRun.data.action}
                </span>
              )}
            </DialogTitle>
            <DialogDescription>
              The live object is on the left and the server preview is on the right.
              Nothing is written until you click Apply.
            </DialogDescription>
          </DialogHeader>
          <GitOpsRevertWarning managers={managers} className="border-b px-6 py-2" />
          <div className="min-h-0 flex-1">
            {dryRun.isPending && (
              <div className="flex h-full items-center justify-center gap-2 text-xs text-muted-foreground">
                <Spinner size="sm" />
                Running server-side dry-run…
              </div>
            )}
            {dryRun.isError && (
              <div className="flex h-full items-center justify-center p-6 text-center text-xs text-muted-foreground">
                Could not preview the changes. See the error below.
              </div>
            )}
            <Suspense fallback={<div className="flex h-full items-center justify-center text-xs text-muted-foreground">Loading diff…</div>}>
              {dryRun.data && (
                <YAMLDiff original={dryRun.data.before} modified={dryRun.data.after} />
              )}
            </Suspense>
          </div>
          {reviewError != null && (
            <div className="border-t border-destructive/40 bg-destructive/10 px-6 py-2 text-xs text-destructive">
              <p className="font-medium break-words">{reviewErrorSummary}</p>
              {reviewErrorSummary !== reviewErrorFull && (
                <details className="mt-1">
                  <summary className="cursor-pointer select-none text-[11px] text-destructive/80 hover:text-destructive">
                    Full server response
                  </summary>
                  <pre className="mt-1 max-h-40 overflow-auto whitespace-pre-wrap break-words font-mono text-[11px] text-destructive/90">
                    {reviewErrorFull}
                  </pre>
                </details>
              )}
            </div>
          )}
          <DialogFooter className="mx-0 mb-0 flex-row items-center justify-end gap-2 border-t border-border bg-transparent px-6 py-3 sm:gap-2">
            <Button
              type="button"
              variant="outline"
              onClick={() => setDiffOpen(false)}
              disabled={apply.isPending || dryRun.isPending}
            >
              Cancel
            </Button>
            {reviewError != null && (
              <Button type="button" variant="outline" onClick={compareLatest}>Compare latest</Button>
            )}
            {reviewError != null ? (
              <Button type="button" onClick={openReview}>Review again</Button>
            ) : (
              <Button
                type="button"
                onClick={() => apply.mutate()}
                disabled={apply.isPending || dryRun.isPending || !dryRun.data}
              >
                {apply.isPending ? 'Applying…' : 'Apply'}
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}

function YAMLMergeDialog({ draft, latest, onCancel, onMerge }: {
  draft: string
  latest: string
  onCancel: () => void
  onMerge: (merged: string) => void
}) {
  const [merged, setMerged] = useState(latest)

  return (
    <Dialog open onOpenChange={(open) => { if (!open) onCancel() }}>
      <DialogContent className="flex h-[80vh] flex-col gap-0 overflow-hidden p-0 sm:max-w-5xl">
        <DialogHeader className="border-b border-border px-6 py-4">
          <DialogTitle>Compare with latest YAML</DialogTitle>
          <DialogDescription>
            Your draft is on the left. Copy the changes you want to keep into the latest YAML
            on the right. You can review the merged draft before applying it.
          </DialogDescription>
        </DialogHeader>
        <div className="min-h-0 flex-1">
          <Suspense fallback={<Spinner />}>
            <YAMLDiff original={draft} modified={latest} onEdit={setMerged} />
          </Suspense>
        </div>
        <DialogFooter className="mx-0 mb-0 border-t border-border px-6 py-3">
          <Button type="button" variant="outline" onClick={onCancel}>Back to draft</Button>
          <Button type="button" disabled={merged === latest} onClick={() => onMerge(merged)}>
            Use merged draft
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function YAMLDiff({ original, modified, onEdit }: {
  original: string
  modified: string
  onEdit?: (value: string) => void
}) {
  const theme = useThemeMode()
  return (
    <DiffEditor
      height="100%"
      language="yaml"
      original={original}
      modified={modified}
      theme={theme === 'dark' ? 'vs-dark' : 'vs-light'}
      options={{
        originalEditable: false,
        readOnly: !onEdit,
        renderSideBySide: true,
        useInlineViewWhenSpaceIsLimited: false,
        minimap: { enabled: false },
        scrollBeyondLastLine: false,
        fontSize: 12,
        fontFamily:
          '"JetBrains Mono", "Geist Mono", ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace',
        automaticLayout: true,
      }}
      keepCurrentOriginalModel
      keepCurrentModifiedModel
      onMount={(editor) => {
        const models = editor.getModel()
        const right = editor.getModifiedEditor()
        const subscription = onEdit && right.onDidChangeModelContent(() => onEdit(right.getValue()))
        // The React wrapper normally disposes both models while they are
        // still attached. Monaco requires the diff editor to detach first.
        editor.onDidDispose(() => {
          subscription?.dispose()
          queueMicrotask(() => {
            models?.original.dispose()
            models?.modified.dispose()
          })
        })
      }}
    />
  )
}
