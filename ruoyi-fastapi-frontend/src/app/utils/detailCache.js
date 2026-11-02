/** Hand-off cache for list → full-page detail (row data without a by-id API). */
const store = new Map()
export function putDetail(kind, id, row) { store.set(kind + ':' + id, row) }
export function getDetail(kind, id) { return store.get(kind + ':' + id) }
