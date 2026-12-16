import { api } from '@/lib/api'

export async function servicePorts(context: string, namespace: string, name: string) {
  const service = await api.getService(context, namespace, name)
  if (!service || !Object.keys(service.selector ?? {}).length) {
    throw new Error('Cannot forward a Service without a Pod selector.')
  }
  const ports = service.ports.filter((p) => p.protocol === 'TCP')
  if (!ports.length) throw new Error('This Service has no TCP ports.')
  return ports
}

export async function serviceTarget(context: string, namespace: string, name: string, port: number) {
  const ports = await servicePorts(context, namespace, name)
  const selected = ports.find((p) => p.port === port)
  if (!selected) throw new Error(`This Service does not expose TCP port ${port}.`)

  const pods = await api.podsForOwner(context, 'Service', namespace, name)
  const pod = pods?.find((p) => {
    const [ready, total] = p.ready.split('/')
    return p.status === 'Running' && ready === total && Number(total) > 0
  })
  if (!pod) throw new Error('No ready Pod matches this Service.')

  const target = selected.targetPort
  if (/^\d+$/.test(target)) return { podName: pod.name, remotePort: Number(target) }

  const detail = await api.getPod(context, namespace, pod.name)
  const match = detail?.containers.flatMap((c) => c.ports ?? [])
    .find((p) => p.name === target && p.protocol === 'TCP')
  if (!match) throw new Error(`Pod ${pod.name} has no TCP port named ${target}.`)
  return { podName: pod.name, remotePort: match.containerPort }
}
