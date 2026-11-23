/**
 * Common component types
 */

export interface Column {
  key: string
  label: string
  sortable?: boolean
  /** Order applied the first time this column is clicked (default 'asc'). */
  firstSortOrder?: 'asc' | 'desc'
  class?: string
  formatter?: (value: any, row: any) => string
}
