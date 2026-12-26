import { useMutation } from '@tanstack/react-query'
import { ExternalLink, Network, Pin, Play, Unplug, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { toast } from 'sonner'
import { api, type PortForwardInfo } from '@/lib/api'
import { forwardAddress, forwardTarget, forwardURL, isRunning, routes } from './serviceForward'
import { BrowserOpenURL } from '@/lib/runtime'
import { usePortForwards } from '@/store/portForwards'
import { useActiveContexts } from '@/store/ui'

export function PortForwardIndicator() {
  const list = usePortForwards((s) => s.list)
  const activeContexts = useActiveContexts()
  const run = useMutation({
    mutationFn: (action: () => Promise<unknown>) => action(),
    onError: (error) => toast.error(String(error)),
  })

  const running = list.filter(isRunning)
  const failed = running.some((pf) => pf.status === 'error' || pf.status === 'degraded')
  const waiting = running.some((pf) => pf.status !== 'ready')
  const color = failed
    ? 'text-destructive'
    : waiting
      ? 'text-amber-500'
      : running.length > 0
        ? 'text-emerald-500'
        : 'text-muted-foreground'

  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button variant="ghost" size="sm" aria-label="Port-forwards">
          <Network className={color} />
          <span className="text-xs">
            {running.length > 0
              ? `${running.length} forward${running.length === 1 ? '' : 's'}`
              : 'No forwards'}
          </span>
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-[26rem] max-w-[95vw] p-0">
        <div className="flex items-center justify-between gap-2 border-b border-border px-3 py-2">
          <span className="text-xs font-medium uppercase tracking-wide text-muted-foreground">
            Port-forwards
          </span>
          {running.length > 1 && (
            <Button
              size="xs"
              variant="ghost"
              disabled={run.isPending}
              onClick={() =>
                run.mutate(() => Promise.all(running.map((pf) => api.stopPortForward(pf.id))))
              }
              className="-my-1 h-auto gap-1 py-1 text-destructive hover:text-destructive"
            >
              <Unplug />
              Disconnect all
            </Button>
          )}
        </div>
        {list.length === 0 && (
          <div className="px-3 py-4 text-xs text-muted-foreground">
            No active port-forwards. Start one from a Pod or Service detail panel.
          </div>
        )}
        <ul className="max-h-80 overflow-auto">
          {list.map((pf) => (
            <li key={pf.id} className="flex items-start gap-2 border-b border-border px-3 py-2 text-xs last:border-b-0">
              <ForwardDetails info={pf} connected={activeContexts.includes(pf.context)} />
              <ForwardActions
                info={pf}
                connected={activeContexts.includes(pf.context)}
                disabled={run.isPending}
                run={run.mutate}
              />
            </li>
          ))}
        </ul>
      </PopoverContent>
    </Popover>
  )
}

type ActionsProps = {
  info: PortForwardInfo
  connected: boolean
  disabled: boolean
  run: (action: () => Promise<unknown>) => void
}

function ForwardActions({ info, connected, disabled, run }: ActionsProps) {
  const stopped = !isRunning(info)
  const failed = info.status === 'error'
  const closeLabel = stopped
    ? 'Remove pinned port-forward'
    : failed
      ? 'Dismiss failed port-forward'
      : 'Stop port-forward'
  const pinLabel = info.pinned ? 'Unpin port-forward' : 'Pin port-forward'
  const startLabel = failed ? 'Retry port-forward' : 'Start port-forward'
  return (
    <div className="flex shrink-0 items-center">
      {info.pinned && connected && (stopped || failed) && (
        <Button size="icon-xs" variant="ghost" aria-label={startLabel} title={startLabel}
          disabled={disabled} onClick={() => run(() => api.startPinnedForward(info.id))}>
          <Play />
        </Button>
      )}
      {!stopped && !failed && (
        <Button size="icon-xs" variant="ghost" aria-label={pinLabel} aria-pressed={info.pinned}
          title={info.pinned ? 'Unpin' : 'Pin: start again whenever this context connects'}
          disabled={disabled}
          onClick={() => run(() => info.pinned ? api.unpinPortForward(info.id) : api.pinPortForward(info.id))}>
          <Pin className={info.pinned ? 'fill-current text-primary' : ''} />
        </Button>
      )}
      <Button size="icon-xs" variant="ghost" aria-label={closeLabel} title={closeLabel}
        disabled={disabled}
        onClick={() => run(() => stopped ? api.unpinPortForward(info.id) : api.stopPortForward(info.id))}>
        <X />
      </Button>
    </div>
  )
}

function ForwardDetails({ info, connected }: { info: PortForwardInfo; connected: boolean }) {
  const url = forwardURL(info)
  const service = info.serviceName
  const running = isRunning(info)
  // Direct Pod forwards have no route to describe.
  const routed = (service || info.workloadKind) && running && info.status !== 'error'
  const unit = info.mode === 'page' ? 'load' : 'connection'
  const label = `${forwardAddress(info)} → ${forwardTarget(info)}:${info.remotePort}`
  const next = useMutation({
    mutationFn: () => api.nextPortForwardPod(info.id),
    onError: (error) => toast.error(String(error)),
  })
  return (
    <div className="flex min-w-0 flex-1 flex-col items-start gap-1">
      {url && (info.status === 'ready' || info.status === 'degraded') ? (
        <button type="button" onClick={() => BrowserOpenURL(url)} title={`Open ${url}`}
          className="group flex max-w-full items-center gap-1 font-mono hover:text-primary">
          <span className="truncate">{label}</span>
          <ExternalLink className="size-3 shrink-0" />
        </button>
      ) : <span className={`max-w-full truncate font-mono ${running ? '' : 'text-muted-foreground'}`} title={label}>{label}</span>}
      <span className="max-w-full truncate text-muted-foreground">{info.namespace} · {info.context}</span>
      {!running && <span className="text-muted-foreground">
        {connected ? 'Pinned · Stopped' : 'Pinned · Starts when this context connects'}
      </span>}
      {routed && <>
        {service && <span className="text-muted-foreground">{routes.find((route) => route.id === info.mode)?.name} · {info.protocol.toUpperCase()} · {info.readyPods} ready</span>}
        <div className="flex w-full items-center justify-between gap-2">
          <span className="truncate font-mono" title={info.podName}>
            {info.status === 'waiting' || !info.podName ? 'Waiting for a Pod' : `${info.podName}:${info.targetPort}`}
          </span>
          {info.workloadKind !== 'Pod' && <Button size="xs" variant="outline" disabled={!info.nextPod || next.isPending}
            title={info.nextPod ? 'Close current connections and switch to ' + info.nextPod : 'No other ready Pod'}
            onClick={() => next.mutate()}>
            Next Pod
          </Button>}
        </div>
        {info.targets.length > 0 && (
          <details className="w-full text-xs">
            <summary className="cursor-pointer truncate text-muted-foreground" title={info.nextPod}>
              {info.nextPod ? `Next · ${info.nextPod}` : 'Target Pod'} · Show counts
            </summary>
            <ul className="my-1 max-h-40 overflow-y-auto rounded-md border border-border px-2">
              {info.targets.map((pod) => (
                <li className="flex items-center gap-2 py-1" key={pod.name}>
                  <span className="min-w-0 flex-1 truncate font-mono" title={pod.name}>{pod.name}:{pod.port}</span>
                  {pod.error ? <span className="text-destructive">{pod.error}</span>
                    : pod.name === info.podName && info.status !== 'waiting' && <span className="text-emerald-600 dark:text-emerald-400">Selected</span>}
                  <span className="tabular-nums text-muted-foreground">{pod.count} {unit}{pod.count === 1 ? '' : 's'}</span>
                </li>
              ))}
            </ul>
          </details>
        )}
      </>}
      {info.error && <span role="status" className={`max-w-full break-words ${info.status === 'waiting' ? 'text-muted-foreground' : 'text-destructive'}`}>{info.error}</span>}
    </div>
  )
}
