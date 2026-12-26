import { toast } from 'sonner'
import { api, type PortForwardInfo } from '@/lib/api'

// The forward already runs when pinning fails, so report that on its own
// instead of failing the start.
export async function pinStarted(info: PortForwardInfo): Promise<PortForwardInfo> {
  try {
    return await api.pinPortForward(info.id)
  } catch (error) {
    toast.error('Could not pin the port-forward', { description: String(error) })
    return info
  }
}
