import { useEffect, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { InlinePicker } from '@/features/_shared/InlinePicker'
import { api, type ServiceForwardPort } from '@/lib/api'
import { deltaTouches, onKubeChange } from '@/lib/events'
import { BrowserOpenURL } from '@/lib/runtime'
import { usePortForwards } from '@/store/portForwards'
import type { SelectedResource } from '@/store/ui'
import { PinOption } from './PinOption'
import { pinStarted } from './pinForward'
import { forwardAddress, forwardURL, routes, routingMode, suggestLocalPort, type Route } from './serviceForward'

type Props = {
  contextName: string | null
  resource: SelectedResource
  onOpenChange: (open: boolean) => void
}

const field = 'h-8 w-full min-w-0 rounded-md border border-input bg-background px-2 font-mono text-xs'
const protocols = ['tcp', 'http', 'https'].map((value) => ({ value, label: value.toUpperCase() }))

export function ServiceForwardDialog({ contextName, resource, onOpenChange }: Props) {
  const { namespace, name } = resource
  const active = usePortForwards((s) => s.list)
  const [ports, setPorts] = useState<ServiceForwardPort[]>([])
  const [error, setError] = useState('')
  const [retry, setRetry] = useState(0)
  const [selected, setSelected] = useState<number>()
  const [override, setOverride] = useState<string>()
  const [local, setLocal] = useState<string>()
  const [mode, setMode] = useState<Route>('single')
  const [browse, setBrowse] = useState(true)
  const [pin, setPin] = useState(false)

  useEffect(() => {
    if (!contextName) return
    let closed = false
    let pending = false
    let refresh = false
    const load = () => {
      if (pending) {
        refresh = true
        return
      }
      pending = true
      api.getServiceForwardPorts(contextName, namespace, name).then((options) => {
        if (closed) return
        setError('')
        setSelected((current) => current ?? options[0]?.port)
        setPorts(options)
      }).catch((e) => {
        if (!closed) setError(String(e))
      }).finally(() => {
        pending = false
        if (!closed && refresh) {
          refresh = false
          load()
        }
      })
    }
    const offService = onKubeChange('Service', (ctx, delta) => {
      if (ctx === contextName && (!delta || delta.reset || deltaTouches(delta, namespace, name))) load()
    })
    const offPods = onKubeChange('Pod', (ctx, delta) => {
      if (ctx !== contextName) return
      if (!delta || delta.reset ||
          delta.removed.some((key) => key.startsWith(namespace + '/')) ||
          delta.upserts.some((pod) => (pod as { namespace?: string })?.namespace === namespace)) load()
    })
    load()
    return () => {
      closed = true
      offService()
      offPods()
    }
  }, [contextName, namespace, name, retry])

  const port = selected === undefined ? ports[0] : ports.find((p) => p.port === selected)
  const protocol = port?.tlsRequired ? 'https' : override ?? port?.protocol ?? 'tcp'
  const route = routingMode(mode, protocol)
  const localPort = local ?? String(suggestLocalPort(port?.port ?? 80, new Set(active.map((f) => f.localPort))))
  const valid = /^\d+$/.test(localPort) && Number(localPort) <= 65535
  const start = useMutation({
    mutationFn: async () => {
      if (!contextName || error || !port?.ready || !valid) throw new Error('Select an available Service port.')
      const info = await api.startServicePortForward(contextName, namespace, name, Number(localPort), port.port, route, protocol)
      return pin ? pinStarted(info) : info
    },
    onSuccess: (info) => {
      toast.success(`Forwarding ${forwardAddress(info)} → service/${name}:${info.remotePort}`)
      const url = forwardURL(info)
      if (browse && url) BrowserOpenURL(url)
      onOpenChange(false)
    },
  })

  const missing = selected !== undefined && !port
  const message = error || (missing ? `Port ${selected} is no longer available. Select another port.`
    : !contextName ? 'Connect to a context first.' : start.error ? String(start.error) : '')
  return (
    <Dialog open onOpenChange={(open) => { if (!start.isPending) onOpenChange(open) }}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-md" showCloseButton={!start.isPending}>
        <DialogHeader>
          <DialogTitle>Forward a Service port</DialogTitle>
          <DialogDescription className="break-all font-mono text-xs">service/{name} · {namespace} · {contextName}</DialogDescription>
        </DialogHeader>
        {!message && !ports.length && <p className="text-muted-foreground">Loading Service ports…</p>}
        {ports.length > 0 && (
          <fieldset disabled={start.isPending} className="grid min-w-0 gap-4">
            <div className="grid grid-cols-[minmax(0,1.6fr)_minmax(5.5rem,1fr)_minmax(0,1fr)] gap-3 text-xs font-medium">
              <div className="grid min-w-0 gap-1.5">
                Service port
                <InlinePicker
                  ariaLabel="Service port"
                  className={field}
                  minWidth={0}
                  placeholder="Select a port"
                  value={port ? String(port.port) : ''}
                  options={ports.map((p) => ({
                    value: String(p.port),
                    label: p.name ? `${p.port} · ${p.name}` : String(p.port),
                  }))}
                  disabled={start.isPending}
                  onChange={(value) => {
                    if (Number(value) === port?.port) return
                    setSelected(Number(value))
                    setOverride(undefined)
                    setMode('single')
                    start.reset()
                  }}
                />
              </div>
              <div className="grid min-w-0 gap-1.5">
                Protocol
                <InlinePicker
                  ariaLabel="Protocol"
                  className={field}
                  minWidth={0}
                  value={protocol}
                  options={protocols}
                  disabled={start.isPending || !port || port.tlsRequired}
                  onChange={(value) => {
                    setOverride(value)
                    setMode(routingMode(mode, value))
                    start.reset()
                  }}
                />
              </div>
              <label className="grid min-w-0 gap-1.5">
                Local port
                <input type="number" min={0} max={65535} className={field} value={localPort} onChange={(e) => {
                  setLocal(e.target.value)
                  start.reset()
                }} />
              </label>
            </div>
            <div className="-mt-2 flex flex-wrap justify-between gap-1 text-xs text-muted-foreground">
              <span>Target <code>{port?.target ?? '—'}</code> · {port?.ready ?? 0} ready {port?.ready === 1 ? 'Pod' : 'Pods'}</span>
              <span className={valid ? '' : 'text-destructive'}>{valid ? 'Use 0 for a free port.' : 'Enter 0–65535.'}</span>
            </div>
            {port?.tlsRequired && <p className="-mt-2 text-xs text-muted-foreground">This Service declares TLS. Use connection routing to rotate Pods.</p>}
            <fieldset className="grid gap-2">
              <legend className="mb-2 text-xs font-medium">Routing</legend>
              {routes.map((item) => {
                const disabled = item.id === 'page' && protocol !== 'http'
                return (
                  <label key={item.id} className={`flex items-start gap-2.5 rounded-lg border px-3 py-2.5 ${route === item.id ? 'border-primary bg-muted/50' : 'border-border'} ${disabled ? 'cursor-not-allowed text-muted-foreground' : 'cursor-pointer'}`}>
                    <input type="radio" name="routing" checked={route === item.id} disabled={disabled}
                      className="mt-1 size-3.5 shrink-0 accent-primary" onChange={() => { setMode(item.id); start.reset() }} />
                    <span><span className="font-medium">{item.name}</span>
                      <span className="mt-0.5 block text-xs text-muted-foreground">{disabled ? 'Available for plain HTTP only.' : item.description}</span>
                    </span>
                  </label>
                )
              })}
            </fieldset>
            {port && !port.ready && <p className="text-xs text-muted-foreground" role="status">Waiting for a ready Pod with this target port.</p>}
            {port?.ready === 1 && route !== 'single' && <p className="text-xs text-muted-foreground">Rotation starts when a second Pod is ready.</p>}
            {protocol !== 'tcp' && <label className="flex items-center gap-2">
              <Checkbox checked={browse} onChange={(e) => setBrowse(e.target.checked)} />
              Open in browser after starting
            </label>}
            <PinOption checked={pin} onChange={setPin} />
          </fieldset>
        )}
        {message && <div className="flex items-center justify-between gap-2">
          <p role="alert" className="min-w-0 break-words text-xs text-destructive">{message}</p>
          {error && <Button size="xs" variant="outline" onClick={() => setRetry((n) => n + 1)}>Retry</Button>}
        </div>}
        <DialogFooter>
          <Button variant="outline" disabled={start.isPending} onClick={() => onOpenChange(false)}>Cancel</Button>
          <Button disabled={!!error || !port?.ready || !valid || start.isPending} onClick={() => start.mutate()}>
            {start.isPending ? 'Starting…' : 'Start forwarding'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
