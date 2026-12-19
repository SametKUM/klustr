import { useMutation } from '@tanstack/react-query'
import { ExternalLink, Network, Unplug, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { toast } from 'sonner'
import { api, type PortForwardInfo } from '@/lib/api'
import { forwardAddress, forwardURL, routes } from './serviceForward'
import { BrowserOpenURL } from '@/lib/runtime'
import { usePortForwards } from '@/store/portForwards'

export function PortForwardIndicator() {
  const list = usePortForwards((s) => s.list)
  const stop = useMutation({
    mutationFn: async (id: string) => {
      await api.stopPortForward(id)
    },
  })
  const stopAll = useMutation({
    mutationFn: async (ids: string[]) => {
      await Promise.all(ids.map((id) => api.stopPortForward(id)))
    },
  })

  const active = list.length > 0
  const hasError = list.some((pf) => pf.status !== 'ready')
  const busy = stop.isPending || stopAll.isPending

  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button variant="ghost" size="sm" aria-label="Port-forwards">
          <Network
            className={
              hasError ? 'text-destructive' : active ? 'text-emerald-500' : 'text-muted-foreground'
            }
          />
          <span className="text-xs">
            {active ? `${list.length} forward${list.length === 1 ? '' : 's'}` : 'No forwards'}
          </span>
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-[26rem] max-w-[95vw] p-0">
        <div className="flex items-center justify-between gap-2 border-b border-border px-3 py-2">
          <span className="text-xs font-medium uppercase tracking-wide text-muted-foreground">
            Active port-forwards
          </span>
          {list.length > 1 && (
            <Button
              size="xs"
              variant="ghost"
              disabled={busy}
              onClick={() => stopAll.mutate(list.map((pf) => pf.id))}
              className="-my-1 h-auto gap-1 py-1 text-destructive hover:text-destructive"
            >
              <Unplug />
              Disconnect all
            </Button>
          )}
        </div>
        {!active && (
          <div className="px-3 py-4 text-xs text-muted-foreground">
            No active port-forwards. Start one from a Pod or Service detail panel.
          </div>
        )}
        <ul className="max-h-80 overflow-auto">
          {list.map((pf) => (
            <li key={pf.id} className="flex items-start gap-2 border-b border-border px-3 py-2 text-xs last:border-b-0">
              <ForwardDetails info={pf} />
              <Button
                size="icon-xs"
                variant="ghost"
                aria-label={pf.status === 'error' ? 'Dismiss failed port-forward' : 'Stop port-forward'}
                disabled={busy}
                onClick={() => stop.mutate(pf.id)}
                className="shrink-0"
              >
                <X />
              </Button>
            </li>
          ))}
        </ul>
      </PopoverContent>
    </Popover>
  )
}

function ForwardDetails({ info }: { info: PortForwardInfo }) {
  const url = forwardURL(info)
  const service = info.serviceName
  const unit = info.mode === 'page' ? 'load' : 'connection'
  const target = service ? 'service/' + service : info.podName
  const label = `${forwardAddress(info)} → ${target}:${info.remotePort}`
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
      ) : <span className="max-w-full truncate font-mono" title={label}>{label}</span>}
      <span className="max-w-full truncate text-muted-foreground">{info.namespace} · {info.context}</span>
      {service && info.status !== 'error' && <>
        <span className="text-muted-foreground">{routes.find((route) => route.id === info.mode)?.name} · {info.protocol.toUpperCase()} · {info.readyPods} ready</span>
        <div className="flex w-full items-center justify-between gap-2">
          <span className="truncate font-mono" title={info.podName}>
            {info.status === 'waiting' ? 'Waiting for a Pod' : `${info.podName}:${info.targetPort}`}
          </span>
          <Button size="xs" variant="outline" disabled={!info.nextPod || next.isPending}
            title={info.nextPod ? 'Close current connections and switch to ' + info.nextPod : 'No other ready Pod'}
            onClick={() => next.mutate()}>
            Next Pod
          </Button>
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
      {info.error && <span role="status" className="max-w-full break-words text-destructive">{info.error}</span>}
    </div>
  )
}
