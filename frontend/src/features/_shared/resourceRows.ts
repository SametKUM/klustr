import {
  createRow,
  getSortedRowModel,
  type Row,
  type RowModel,
  type SortingState,
  type Table,
} from '@tanstack/react-table'

// ResourceTable is flat and controls pagination itself. A row caches accessor
// results by column id and its accessors capture the original input index.
export function resourceRows<T>(table: Table<T>) {
  let data: T[] | undefined
  let columns = table.options.columns
  let model: RowModel<T> | undefined
  return (): RowModel<T> => {
    const options = table.options
    if (data === options.data && columns === options.columns && model) return model
    const previous = columns === options.columns ? model?.rows : undefined
    const rowsById: Record<string, Row<T>> = {}
    const rows = options.data.map((item, i) => {
      const old = previous?.[i]
      const row = old && old.original === item
        ? old
        : createRow(table, options.getRowId?.(item, i) ?? String(i), item, i, 0)
      rowsById[row.id] = row
      return row
    })
    data = options.data
    columns = options.columns
    model = { rows, flatRows: rows, rowsById }
    return model
  }
}

// A status-only delta shouldn't sort thousands of names again. Keep the
// previous permutation only if every sort value still matches at its input
// index. A custom comparator can inspect other fields, so defer to TanStack.
export function sortedResourceRows<T>(table: Table<T>) {
  let input: RowModel<T> | undefined
  let sorting: SortingState | undefined
  let columns = table.options.columns
  let result: RowModel<T> | undefined
  return (): RowModel<T> => {
    const next = table.getPreSortedRowModel()
    const previous = input?.rows
    const order = table.getState().sorting
    const sameSort = order === sorting && columns === table.options.columns
    if (input === next && sameSort && result) return result
    if (!order.length) {
      result = next
    } else if (
      sameSort && previous && result && previous.length === next.rows.length &&
      !table.options.sortingFns &&
      order.every(({ id }) => typeof table.getColumn(id)?.columnDef.sortingFn !== 'function') &&
      next.rows.every((row, i) => {
        const old = previous[i]
        return row === old || order.every(({ id }) => Object.is(row.getValue(id), old.getValue(id)))
      })
    ) {
      const rows = result.rows.map((row) => next.rows[row.index])
      result = { rows, flatRows: rows, rowsById: next.rowsById }
    } else {
      result = getSortedRowModel<T>()(table)()
    }
    input = next
    sorting = order
    columns = table.options.columns
    return result
  }
}
