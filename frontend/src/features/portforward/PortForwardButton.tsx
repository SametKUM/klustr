import { useEffect, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { Network } from 'lucide-react'
import { toast } from 'sonner'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { servicePorts, serviceTarget } from './serviceForward'
import { api, type ContainerPort } from '@/lib/api'
import { usePortForwards } from '@/store/portForwards'
import type { SelectedResource } from '@/store/ui'
import { BrowserOpenURL } from '@/lib/runtime'

type PortOption = ContainerPort & { containerName: string }

function suggestLocalPort(remote: number, used: Set<number>): number {
  const candidates: number[] = []
  if (remote >= 1024) candidates.push(remote)
  candidates.push(remote + 8000)
  candidates.push(remote + 10000)
  for (const p of candidates) {
    if (p >= 1024 && p <= 65535 && !used.has(p)) return p
  }
  for (let p = 30000; p < 60000; p++) {
    if (!used.has(p)) return p
  }
  return 0
}

type DialogProps = {
  contextName: string | null
  resource: SelectedResource
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function PortForwardDialog({ contextName, resource, open, onOpenChange }: DialogProps) {
  const activeForwards = usePortForwards((s) => s.list)
  const [remotePort, setRemotePort] = useState<number>(80)
  const [localPort, setLocalPort] = useState<number>(0)
  const [localPortTouched, setLocalPortTouched] = useState(false)
  const [openInBrowser, setOpenInBrowser] = useState(true)
  const { namespace, name } = resource
  const isService = resource.kind === 'Service'
  const [suggestions, setSuggestions] = useState<PortOption[]>([])
  const [loadError, setLoadError] = useState('')

  useEffect(() => {
    if (!open || !contextName) return
    let cancelled = false
    const ports = isService
      ? servicePorts(contextName, namespace, name).then((list) =>
          list.map((p) => ({
            name: p.name,
            protocol: p.protocol,
            containerPort: p.port,
            containerName: `→ ${p.targetPort}`,
          })),
        )
      : api.getPod(contextName, namespace, name).then((pod) =>
          pod?.containers.flatMap((c) =>
            (c.ports ?? []).map((p) => ({ ...p, containerName: c.name })),
          ) ?? [],
        )
    ports.then((list) => {
      if (!cancelled) setSuggestions(list)
    }).catch((err) => {
      // Pod forwards still allow manual entry if the lookup fails.
      if (!cancelled && isService) setLoadError(String(err))
    })
    return () => {
      cancelled = true
    }
  }, [open, contextName, isService, namespace, name])

  useEffect(() => {
    if (suggestions.length > 0) {
      // eslint-disable-next-line react-hooks/set-state-in-effect -- Suggestions seed the editable port field.
      setRemotePort(suggestions[0].containerPort)
    }
  }, [suggestions])

  useEffect(() => {
    if (localPortTouched) return
    const used = new Set(activeForwards.map((f) => f.localPort))
    // eslint-disable-next-line react-hooks/set-state-in-effect -- Untouched local ports track the remote-port suggestion.
    setLocalPort(suggestLocalPort(remotePort, used))
  }, [remotePort, activeForwards, localPortTouched])

  const start = useMutation({
    mutationFn: async () => {
      if (!contextName) throw new Error('no context')
      const target = isService
        ? await serviceTarget(contextName, resource.namespace, resource.name, remotePort)
        : { podName: resource.name, remotePort }
      return api.startPortForward(contextName, resource.namespace, target.podName, localPort, target.remotePort)
    },
    onSuccess: (info) => {
      toast.success(`Forwarding localhost:${info.localPort} → ${info.podName}:${info.remotePort}`)
      if (openInBrowser) {
        BrowserOpenURL(`http://localhost:${info.localPort}`)
      }
      onOpenChange(false)
    },
  })

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (next) {
          start.reset()
          setLocalPortTouched(false)
          setOpenInBrowser(true)
        } else {
          setSuggestions([])
          setLoadError('')
        }
        onOpenChange(next)
      }}
    >
      <DialogContent className="sm:max-w-md" onOpenAutoFocus={(e) => e.preventDefault()}>
        <DialogHeader>
          <DialogTitle>Port-forward</DialogTitle>
          <DialogDescription asChild>
            <div className="space-y-2">
              <p>
                Forward a {isService ? 'Service' : 'container'} port from{' '}
                <span className="font-mono text-xs">{isService ? 'service' : 'pod'}/{resource.name}</span> in{' '}
                <span className="font-mono text-xs">{resource.namespace}</span> to your machine.
                A free local port is suggested; set it to{' '}
                <span className="font-mono text-xs">0</span> to let the OS pick one.
              </p>
              {(loadError || start.error) && (
                <p className="rounded border border-destructive/40 bg-destructive/10 p-2 font-mono text-xs text-destructive break-words">
                  {loadError || String(start.error)}
                </p>
              )}
            </div>
          </DialogDescription>
        </DialogHeader>

        {suggestions.length > 0 && (
          <div className="space-y-1">
            <div className="text-xs text-muted-foreground">{isService ? 'Service ports' : 'Container ports'}</div>
            <div className="flex flex-wrap gap-1.5">
              {suggestions.map((p, i) => {
                const active = remotePort === p.containerPort
                return (
                  <button
                    key={`${p.containerName}-${p.containerPort}-${i}`}
                    type="button"
                    onClick={() => setRemotePort(p.containerPort)}
                    className={[
                      'rounded border px-2 py-0.5 font-mono text-xs',
                      active
                        ? 'border-primary bg-primary text-primary-foreground'
                        : 'border-border bg-background text-foreground hover:bg-muted',
                    ].join(' ')}
                  >
                    {p.name ? `${p.name} ` : ''}
                    {p.containerPort}/{p.protocol}
                    <span className="ml-1 text-[10px] opacity-70">{p.containerName}</span>
                  </button>
                )
              })}
            </div>
          </div>
        )}

        <div className="flex items-center gap-3">
          <label className="w-28 text-sm text-muted-foreground">Local port</label>
          <input
            type="number"
            spellCheck={false}
            autoCorrect="off"
            autoCapitalize="off"
            min={0}
            max={65535}
            value={localPort}
            onChange={(e) => {
              setLocalPortTouched(true)
              setLocalPort(Math.max(0, Number.parseInt(e.target.value, 10) || 0))
            }}
            className="w-28 rounded border border-border bg-background px-2 py-1 text-sm"
          />
        </div>
        <div className="flex items-center gap-3">
          <label className="w-28 text-sm text-muted-foreground">{isService ? 'Service port' : 'Remote port'}</label>
          <input
            type="number"
            spellCheck={false}
            autoCorrect="off"
            autoCapitalize="off"
            min={1}
            max={65535}
            value={remotePort}
            onChange={(e) => setRemotePort(Math.max(1, Number.parseInt(e.target.value, 10) || 1))}
            className="w-28 rounded border border-border bg-background px-2 py-1 text-sm"
          />
        </div>
        <label className="flex cursor-pointer items-center gap-2 text-sm text-foreground">
          <Checkbox
            checked={openInBrowser}
            onChange={(e) => setOpenInBrowser(e.target.checked)}
          />
          Open in browser after starting
        </label>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)} disabled={start.isPending}>
            Cancel
          </Button>
          <Button onClick={() => start.mutate()} disabled={start.isPending || (isService && !suggestions.length)}>
            {start.isPending ? 'Starting…' : 'Start'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

type ButtonProps = {
  contextName: string | null
  resource: SelectedResource
}

export function PortForwardButton({ contextName, resource }: ButtonProps) {
  const [open, setOpen] = useState(false)

  return (
    <>
      <Tooltip>
        <TooltipTrigger asChild>
          <Button size="xs" variant="outline" onClick={() => setOpen(true)}>
            <Network />
            Forward
          </Button>
        </TooltipTrigger>
        <TooltipContent>Forward a port to your machine</TooltipContent>
      </Tooltip>
      <PortForwardDialog
        contextName={contextName}
        resource={resource}
        open={open}
        onOpenChange={setOpen}
      />
    </>
  )
}
