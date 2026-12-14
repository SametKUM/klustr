import { describe, test } from 'vitest'
import { applyDeltaToList, deltaKey } from './applyDelta'

describe('applyDeltaToList with 5,000 sorted rows', () => {
  const base = Array.from({ length: 5000 }, (_, i) => ({
    namespace: `ns-${String(Math.floor(i / 250)).padStart(2, '0')}`,
    name: `pod-${String(i).padStart(5, '0')}`,
    ready: false,
  }))
  // Spread the batch over the whole table in a repeatable, unsorted order.
  const updates = Array.from({ length: 25 }, (_, i) => ({
    ...base[(37 + 733 * i) % base.length],
    ready: true,
  }))
  const removed = [base[0], base[1939], base[4220]].map(deltaKey)

  test.for([
    { label: '25 updates', upserts: updates, removed: [] },
    { label: '25 updates and 3 removals', upserts: updates, removed },
    { label: 'removal outside the selected namespaces', upserts: [], removed: ['ns-21/absent'] },
  ])('$label', async ({ label, upserts, removed }, { bench }) => {
    await bench(label, () => {
      applyDeltaToList(base, upserts, removed)
    }).run()
  })
})
