// Applies an incremental delta (upserts + removed keys) to a resource list while
// preserving the object identity of untouched items — only changed keys get a
// new object — so memoized rows and the virtualizer bail out of re-rendering,
// the same identity guarantee stableList provides on the full-refetch path.
// Items are kept sorted by (namespace, name) to match the backend lister order.

type Identified = { namespace?: string; name?: string }

export function deltaKey(it: Identified): string {
  return `${it.namespace ?? ''}/${it.name ?? ''}`
}

function byNamespaceName(a: Identified, b: Identified): number {
  const an = a.namespace ?? ''
  const bn = b.namespace ?? ''
  if (an !== bn) return an < bn ? -1 : 1
  const am = a.name ?? ''
  const bm = b.name ?? ''
  if (am === bm) return 0
  return am < bm ? -1 : 1
}

export function applyDeltaToList<T extends Identified>(
  prev: readonly T[] | undefined,
  upserts: readonly T[],
  removed: readonly string[],
): T[] {
  const base = prev ?? []
  if (upserts.length === 0 && removed.length === 0) {
    return base as T[]
  }
  // Only the changes need sorting. Decode removal keys once so comparisons
  // never build or hash a namespace/name string for every row in the list.
  const changes: { key: Identified; item?: T }[] = upserts.map((item) => ({ key: item, item }))
  for (const key of removed) {
    const slash = key.indexOf('/')
    if (slash < 0) continue
    changes.push({ key: { namespace: key.slice(0, slash), name: key.slice(slash + 1) } })
  }
  changes.sort((a, b) => byNamespaceName(a.key, b.key))

  // Only consume matches from base. A removal can never erase an upsert
  // from the same batch, and missing removals can reuse the original array.
  let out: T[] | undefined
  let i = 0
  for (const { key, item } of changes) {
    while (i < base.length && byNamespaceName(base[i], key) < 0) {
      out?.push(base[i])
      i++
    }
    const start = i
    while (i < base.length && byNamespaceName(base[i], key) === 0) i++
    if (!item && i === start) continue
    out ??= base.slice(0, start)
    if (item) out.push(item)
  }
  if (!out) return base as T[]
  for (; i < base.length; i++) out.push(base[i])
  return out
}
