import { useCallback, useEffect, useState } from 'react'
import { Check, Copy, Eye, EyeOff, Pencil } from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Spinner } from '@/components/ui/spinner'
import { Textarea } from '@/components/ui/textarea'
import { api, type SecretDetail } from '@/lib/api'
import { formatAge } from '@/lib/time'
import { Chips, ErrorBox, Field, MaybeSection, Section, Td, Th } from '@/features/_shared/DetailPrimitives'
import { GitOpsRevertWarning } from '@/features/_shared/GitOpsRevertWarning'
import { useResourceDetail } from '@/features/_shared/useResourceDetail'
import { useManagers } from '@/features/_shared/useResourceManagers'
import { useUIStore } from '@/store/ui'

function shortenSecretType(t: string): string {
  const slash = t.indexOf('/')
  return slash >= 0 ? t.slice(slash + 1) : t
}

type RevealState =
  | { status: 'hidden' }
  | { status: 'loading' }
  | { status: 'shown'; value: string; binary: boolean }
  | { status: 'error'; message: string }

function SecretValueRow({
  contextName,
  namespace,
  name,
  secretKey,
  size,
  readOnly,
}: {
  contextName: string
  namespace: string
  name: string
  secretKey: string
  size: number
  readOnly: boolean
}) {
  const [state, setState] = useState<RevealState>({ status: 'hidden' })
  const [justCopied, setJustCopied] = useState(false)
  const [draft, setDraft] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const managers = useManagers()
  const binary = state.status === 'shown' && state.binary
  const canEdit = !!contextName && !readOnly && state.status !== 'loading' && !binary

  // Re-mask a revealed value after a short window so decoded secret material
  // doesn't sit on screen indefinitely (shoulder-surfing). Resets on each
  // reveal, cleared on hide/unmount.
  useEffect(() => {
    if (state.status !== 'shown') return
    const t = setTimeout(() => setState({ status: 'hidden' }), 30_000)
    return () => clearTimeout(t)
  }, [state])

  const reveal = async () => {
    setState({ status: 'loading' })
    try {
      const res = await api.revealSecretValue(contextName, namespace, name, secretKey)
      setState({ status: 'shown', value: res.value, binary: res.binary })
      return res
    } catch (e) {
      setState({ status: 'error', message: String(e) })
      return null
    }
  }

  // Edit reads the value itself; a binary one stays revealed with its label
  // instead of opening the editor.
  const startEditing = async () => {
    const res = state.status === 'shown' ? state : await reveal()
    if (res && !res.binary) setDraft(res.value)
  }

  const hide = () => setState({ status: 'hidden' })

  const closeEditor = () => {
    setDraft(null)
    hide()
  }

  const save = async () => {
    if (draft === null || saving || readOnly) return
    setSaving(true)
    try {
      // Keep the replacement out of the shared mutation cache.
      await api.patchSecretValue(contextName, namespace, name, secretKey, draft)
      closeEditor()
      toast.success('Secret value saved')
    } catch (err) {
      toast.error(String(err))
    } finally {
      setSaving(false)
    }
  }

  const copy = async () => {
    if (state.status !== 'shown') return
    try {
      await navigator.clipboard.writeText(state.value)
      setJustCopied(true)
      setTimeout(() => setJustCopied(false), 1200)
    } catch (e) {
      toast.error(`Copy failed: ${String(e)}`)
    }
  }

  return (
    <tr className="border-t border-border">
      <Td className="font-mono align-top">{secretKey}</Td>
      <Td className="align-top whitespace-nowrap text-muted-foreground">{`${size} bytes`}</Td>
      <Td className="align-top">
        {draft !== null && (
          <form
            className="min-w-36 space-y-2"
            onSubmit={(event) => {
              event.preventDefault()
              void save()
            }}
          >
            <GitOpsRevertWarning managers={managers} field={`/data/${secretKey}`} className="rounded border p-2" />
            <Textarea
              aria-label={`New value for ${secretKey}`}
              autoComplete="off"
              autoFocus
              // A content-sized textarea grows as wide as an unbroken value
              // and pushes the table past the panel; keep it to the cell.
              className="allow-select field-sizing-fixed break-all font-mono text-xs"
              disabled={saving || readOnly}
              rows={4}
              value={draft}
              onChange={(event) => setDraft(event.target.value)}
            />
            <div className="flex items-center gap-1">
              <Button type="submit" size="xs" disabled={saving || readOnly}>
                {saving && <Spinner size="sm" />}
                Save
              </Button>
              <Button type="button" size="xs" variant="ghost" onClick={closeEditor} disabled={saving}>
                Cancel
              </Button>
            </div>
          </form>
        )}
        {draft === null && state.status === 'hidden' && (
          <span className="select-none font-mono tracking-widest text-muted-foreground">••••••••</span>
        )}
        {state.status === 'loading' && (
          <span className="inline-flex items-center gap-1 text-muted-foreground">
            <Spinner size="sm" />
            Reading…
          </span>
        )}
        {draft === null && state.status === 'shown' && (
          <div className="space-y-1">
            {state.binary && (
              <span className="inline-block rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
                binary — shown as base64
              </span>
            )}
            <pre className="allow-select max-h-48 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/30 px-2 py-1 font-mono text-[11px]">
              {state.value}
            </pre>
          </div>
        )}
        {state.status === 'error' && (
          <span className="text-destructive">{state.message}</span>
        )}
      </Td>
      <Td className="align-top whitespace-nowrap text-right">
        {draft === null && (
          <div className="flex flex-wrap items-center justify-end gap-1">
            {state.status === 'shown' && (
              <Button
                type="button"
                size="icon-xs"
                variant="ghost"
                aria-label="Copy value"
                onClick={copy}
              >
                {justCopied ? <Check className="text-emerald-500" /> : <Copy />}
              </Button>
            )}
            {state.status === 'shown' ? (
              <Button type="button" size="xs" variant="ghost" onClick={hide}>
                <EyeOff />
                Hide
              </Button>
            ) : (
              <Button
                type="button"
                size="xs"
                variant="ghost"
                onClick={reveal}
                disabled={state.status === 'loading'}
              >
                <Eye />
                Reveal
              </Button>
            )}
            <Button
              type="button"
              size="xs"
              variant="ghost"
              aria-label={`Edit ${secretKey}`}
              disabled={!canEdit}
              title={
                readOnly
                  ? 'Read-only mode — editing is disabled'
                  : binary
                    ? 'Binary values can only be edited in YAML'
                    : undefined
              }
              onClick={() => void startEditing()}
            >
              <Pencil />
              Edit
            </Button>
          </div>
        )}
      </Td>
    </tr>
  )
}

export function SecretDetailBody({
  contextName,
  namespace,
  name,
}: {
  contextName: string | null
  namespace: string
  name: string
}) {
  const readOnly = useUIStore((state) => state.globalReadOnly)
  const load = useCallback((ctx: string) => api.getSecret(ctx, namespace, name), [namespace, name])
  const { detail, error } = useResourceDetail<SecretDetail>(contextName, 'Secret', namespace, name, load)
  if (error) return <ErrorBox>{error}</ErrorBox>
  if (!detail) return null
  return (
    <div className="space-y-6">
      <Section title="Metadata">
        <Field label="Type" mono>{shortenSecretType(detail.type)}</Field>
        <Field label="Keys">{detail.keys.length}</Field>
        <Field label="Age">{formatAge(detail.createdAt)}</Field>
      </Section>
      {detail.keys.length > 0 && (
        <Section title="Data">
          <div className="overflow-hidden rounded border border-border">
            <table className="w-full text-xs">
              <thead className="bg-muted/40 text-muted-foreground">
                <tr>
                  <Th>Key</Th>
                  <Th>Size</Th>
                  <Th>Value</Th>
                  <Th>Actions</Th>
                </tr>
              </thead>
              <tbody>
                {detail.keys.map((k) => (
                  <SecretValueRow
                    key={JSON.stringify([contextName, namespace, name, detail.uid, k.key])}
                    contextName={contextName ?? ''}
                    namespace={namespace}
                    name={name}
                    secretKey={k.key}
                    size={k.size}
                    readOnly={readOnly}
                  />
                ))}
              </tbody>
            </table>
          </div>
          <div className="mt-2 text-[10px] text-muted-foreground">
            Values are fetched from the cluster only when you click Reveal.
          </div>
        </Section>
      )}
      <MaybeSection title="Labels" items={detail.labels} render={() => <Chips items={detail.labels} />} />
      <MaybeSection title="Annotations" items={detail.annotations} render={() => <Chips items={detail.annotations} />} />
    </div>
  )
}
