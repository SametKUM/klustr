import { beforeEach, expect, it, vi } from 'vitest'
import { serviceTarget } from './serviceForward'

const api = vi.hoisted(() => ({
  getService: vi.fn(),
  podsForOwner: vi.fn(),
  getPod: vi.fn(),
}))
vi.mock('@/lib/api', () => ({ api }))

beforeEach(() => {
  api.getService.mockResolvedValue({
    selector: { app: 'web' },
    ports: [
      { port: 80, protocol: 'UDP', targetPort: '9999' },
      { port: 80, protocol: 'TCP', targetPort: 'http' },
      { port: 443, protocol: 'TCP', targetPort: '8443' },
    ],
  })
  api.podsForOwner.mockResolvedValue([
    { name: 'starting', status: 'Running', ready: '0/1' },
    { name: 'web-1', status: 'Running', ready: '1/1' },
  ])
})

it('resolves a named TCP port on a ready Pod', async () => {
  api.getPod.mockResolvedValue({
    containers: [{ ports: [{ name: 'http', protocol: 'TCP', containerPort: 8080 }] }],
  })
  expect(await serviceTarget('dev', 'ns', 'web', 80)).toEqual({ podName: 'web-1', remotePort: 8080 })
})

it('uses a numeric target even if the Pod declares no ports', async () => {
  api.getPod.mockResolvedValue({ containers: [] })
  expect(await serviceTarget('dev', 'ns', 'web', 443)).toEqual({ podName: 'web-1', remotePort: 8443 })
})

it('rejects Services without selectors', async () => {
  api.getService.mockResolvedValue({ selector: {} })
  await expect(serviceTarget('dev', 'ns', 'web', 80)).rejects.toThrow('selector')
})

it('does not forward an arbitrary port on a matching Pod', async () => {
  await expect(serviceTarget('dev', 'ns', 'web', 22)).rejects.toThrow('does not expose')
})
