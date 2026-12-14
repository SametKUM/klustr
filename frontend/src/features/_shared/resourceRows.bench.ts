import { createTable, getCoreRowModel, getPaginationRowModel, getSortedRowModel } from '@tanstack/react-table'
import { test } from 'vitest'
import { applyDeltaToList } from '@/lib/applyDelta'
import { resourceRows, sortedResourceRows } from './resourceRows'

const data = Array.from({ length: 5000 }, (_, i) => ({
  name: `pod-${String(i).padStart(5, '0')}`,
  namespace: `ns-${String(Math.floor(i / 250)).padStart(2, '0')}`,
  restarts: 0,
}))

test.for(['TanStack', 'ResourceTable'])('25 updates in 5,000 rows with %s', async (mode, { bench }) => {
  const table = createTable({
    data,
    columns: [{ accessorKey: 'name' }, { accessorKey: 'namespace' }, { accessorKey: 'restarts' }],
    getRowId: (row) => `test/${row.namespace}/${row.name}`,
    state: { sorting: [{ id: 'name', desc: false }], pagination: { pageIndex: 0, pageSize: 100 } },
    onStateChange: () => {},
    renderFallbackValue: null,
    autoResetPageIndex: false,
    getCoreRowModel: mode === 'TanStack' ? getCoreRowModel() : resourceRows,
    getSortedRowModel: mode === 'TanStack' ? getSortedRowModel() : sortedResourceRows,
    getPaginationRowModel: getPaginationRowModel(),
  })
  let batch = 0
  await bench(mode, () => {
    batch++
    const updates = Array.from({ length: 25 }, (_, i) => ({
      ...data[(batch + i * 733) % data.length], restarts: batch,
    }))
    table.setOptions((o) => ({ ...o, data: applyDeltaToList(o.data, updates, []) }))
    table.getRowModel()
  }).run()
})
