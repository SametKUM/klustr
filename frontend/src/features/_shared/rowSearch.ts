// Whole-row table search. Every term must match somewhere in the row (AND),
// values are flattened recursively so arrays and nested objects (hostnames,
// ports, subjects, …) are searchable, and a `column:value` term scopes the
// match to columns whose id starts with that prefix.

export type SearchTerm = { raw: string; column?: string; text: string }

export function parseSearch(query: string): SearchTerm[] {
  const terms: SearchTerm[] = []
  for (const token of query.trim().split(/\s+/)) {
    if (!token) continue
    const raw = token.toLowerCase()
    const idx = raw.indexOf(':')
    if (idx > 0 && idx < raw.length - 1) {
      terms.push({ raw, column: raw.slice(0, idx), text: raw.slice(idx + 1) })
    } else {
      terms.push({ raw, text: raw })
    }
  }
  return terms
}

const MAX_DEPTH = 4

function collect(v: unknown, out: string[], depth: number): void {
  if (v == null) return
  switch (typeof v) {
    case 'string':
      if (v) out.push(v.toLowerCase())
      return
    case 'number':
    case 'boolean':
      out.push(String(v))
      return
    case 'object':
      if (depth >= MAX_DEPTH) return
      if (Array.isArray(v)) {
        for (const x of v) collect(x, out, depth + 1)
      } else {
        for (const x of Object.values(v)) collect(x, out, depth + 1)
      }
  }
}

export function searchText(v: unknown): string {
  const out: string[] = []
  collect(v, out, 0)
  return out.join(' ')
}

// Rows are referentially stable across re-merges (stableList + the tagged-twin
// cache), so the flattened haystack is computed once per row object, not once
// per keystroke.
const haystackCache = new WeakMap<object, string>()

function rowHaystack(row: object): string {
  let h = haystackCache.get(row)
  if (h === undefined) {
    h = searchText(row)
    haystackCache.set(row, h)
  }
  return h
}

// Resolve prefixes once per query and column set. A missing prefix leaves
// the full token literal, so times and URLs remain searchable.
export function compileSearch<T extends object>(
  query: string,
  columns: ReadonlyMap<string, (row: T) => unknown>,
): ((row: T) => boolean) | null {
  const terms = parseSearch(query)
  if (!terms.length) return null
  const tests = terms.map(({ column, text, raw }) => {
    if (column) {
      const getters = Array.from(columns)
        .filter(([id]) => id.startsWith(column))
        .map(([, get]) => get)
      if (getters.length) {
        return (row: T) => getters.some((get) => searchText(get(row)).includes(text))
      }
    }
    return (row: T) => rowHaystack(row).includes(raw)
  })
  return (row) => tests.every((match) => match(row))
}
