import type { ReactNode } from 'react';

export interface TableColumn<T> {
  key: string;
  title: ReactNode;
  /** 数值列使用 right 右对齐。 */
  align?: 'left' | 'right';
  width?: string;
  /** 返回 0 表示该位置已由上方跨行单元格覆盖。 */
  rowSpan?: (row: T, index: number) => number;
  render: (row: T, index: number) => ReactNode;
}

export interface TableProps<T> {
  columns: readonly TableColumn<T>[];
  rows: readonly T[];
  rowKey: (row: T, index: number) => string;
  selectedKey?: string;
  onSelect?: (row: T) => void;
  emptyText?: string;
  className?: string;
}

export function Table<T>({
  columns,
  rows,
  rowKey,
  selectedKey,
  onSelect,
  emptyText = '暂无数据',
  className,
}: TableProps<T>) {
  const wrapClasses = ['ma-table-wrap', className].filter(Boolean).join(' ');

  return (
    <div className={wrapClasses}>
      <table className="ma-table">
        <thead>
          <tr>
            {columns.map((col) => (
              <th
                key={col.key}
                style={col.width ? { width: col.width } : undefined}
                className={col.align === 'right' ? 'ma-table__cell--right' : undefined}
              >
                {col.title}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.length === 0 ? (
            <tr>
              <td colSpan={columns.length} className="ma-table__empty">
                {emptyText}
              </td>
            </tr>
          ) : (
            rows.map((row, idx) => {
              const key = rowKey(row, idx);
              const isSelected = selectedKey !== undefined && key === selectedKey;
              const rowClasses = [
                onSelect ? 'ma-table__row--interactive' : '',
                isSelected ? 'ma-table__row--selected' : '',
              ]
                .filter(Boolean)
                .join(' ');

              return (
                <tr
                  key={key}
                  className={rowClasses || undefined}
                  aria-selected={onSelect ? isSelected : undefined}
                  onClick={onSelect ? () => onSelect(row) : undefined}
                >
                  {columns.map((col) => {
                    const span = col.rowSpan?.(row, idx);
                    if (span === 0) return null;
                    return (
                      <td
                        key={col.key}
                        rowSpan={span}
                        className={col.align === 'right' ? 'ma-table__cell--right' : undefined}
                      >
                        {col.render(row, idx)}
                      </td>
                    );
                  })}
                </tr>
              );
            })
          )}
        </tbody>
      </table>
    </div>
  );
}
