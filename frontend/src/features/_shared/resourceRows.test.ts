import { describe, expect, it } from 'vitest'
import {
  createTable,
  getCoreRowModel,
  getSortedRowModel,
  getPaginationRowModel,
  type ColumnDef,
} from '@tanstack/react-table'
import { resourceRows, sortedResourceRows } from './resourceRows'

type Item = { name: string; state: string; rank: number }
const columns: ColumnDef<Item>[] = [
  { accessorKey: 'name' },
  { accessorKey: 'state' },
  { id: 'position', accessorFn: (_, i) => i },
  { id: 'custom', accessorKey: 'state', sortingFn: (a, b) => a.original.rank - b.original.rank },
]

function makeTable(data: Item[], optimized: boolean) {
  return createTable<Item>({
    data,
    columns,
    state: { sorting: [{ id: 'name', desc: false }], pagination: { pageIndex: 0, pageSize: 5 } },
    getRowId: (r) => r.name,
    onStateChange: () => {},
    renderFallbackValue: null,
    autoResetPageIndex: false,
    getCoreRowModel: optimized ? resourceRows : getCoreRowModel(),
    getSortedRowModel: optimized ? sortedResourceRows : getSortedRowModel(),
    getPaginationRowModel: getPaginationRowModel(),
  })
}

const items = Array.from({ length: 24 }, (_, i) => ({
  name: `pod-${23 - i}`, state: i % 3 ? 'ready' : 'pending', rank: i,
}))

describe('resource row models', () => {
  it('reuses unchanged rows without retaining stale values, positions or columns', () => {
    const table = makeTable(items, true)
    const first = table.getCoreRowModel()
    expect(table.getRowModel().rows[0].original.name).toBe('pod-0')
    expect(first.rows[1].getValue('position')).toBe(1)
    const data = items.map((r, i) => i === 23 ? { ...r, state: 'new' } : r)
    table.setOptions((o) => ({ ...o, data }))
    expect(table.getCoreRowModel().rows[1]).toBe(first.rows[1])
    expect(table.getRowModel().rows[0].getValue('state')).toBe('new')
    expect(table.getRow('pod-0').original).toBe(data[23])
    table.setOptions((o) => ({ ...o, data: data.slice(1) }))
    expect(table.getCoreRowModel().rows[0].getValue('position')).toBe(0)
    table.setOptions((o) => ({
      ...o, columns: [{ accessorKey: 'name' }, { id: 'position', accessorFn: (_, i) => i + 10 }],
    }))
    expect(table.getCoreRowModel().rows[0].getValue('position')).toBe(10)
  })

  it('matches TanStack through edits, insertions, removals, page changes and custom comparators', () => {
    const tables = [makeTable(items, false), makeTable(items, true)]
    const snapshot = (table: typeof tables[number]) => ({
      all: table.getPrePaginationRowModel().rows.map((row) => row.original),
      page: table.getRowModel().rows.map((row) => row.id),
    })
    for (const sorting of [
      [{ id: 'name', desc: true }],
      [{ id: 'state', desc: false }, { id: 'name', desc: true }],
      [{ id: 'custom', desc: false }],
      [],
    ]) {
      for (const data of [
        items,
        items.map((row, i) => i === 0 ? { ...row, rank: 50 } : row),
        items.map((row, i) => i === 1 ? { ...row, state: 'absent', name: 'pod-120' } : row),
        items.slice(8),
        items.slice(9),
        [],
      ]) {
        for (const table of tables) {
          table.setOptions((o) => ({
            ...o, data, state: { ...o.state, sorting, pagination: { pageIndex: 1, pageSize: 5 } },
          }))
        }
        expect(snapshot(tables[1])).toEqual(snapshot(tables[0]))
      }
    }
  })
})
