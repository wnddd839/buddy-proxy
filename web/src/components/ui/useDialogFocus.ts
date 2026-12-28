import { useEffect, useRef, type RefObject } from 'react';
import { collectFocusable, resolveTabTrapAction } from './dialogFocus';

/**
 * 弹框/抽屉的键盘可访问性：打开时聚焦首个可操作元素，Tab 在内部循环，
 * Escape 关闭，关闭后恢复原焦点。返回挂到 dialog 元素上的 ref。
 */
export function useDialogFocus(open: boolean, onClose: () => void): RefObject<HTMLDivElement | null> {
  const dialogRef = useRef<HTMLDivElement>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    if (!open) return;
    const dialog = dialogRef.current;
    const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const first = collectFocusable(dialog)[0] ?? dialog;
    first?.focus({ preventScroll: true });
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        onCloseRef.current();
        return;
      }
      if (e.key !== 'Tab') return;
      const items = collectFocusable(dialog);
      const active = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      const activeIndex = active ? items.indexOf(active) : -1;
      const action = resolveTabTrapAction({
        itemCount: items.length,
        activeIndex,
        shiftKey: e.shiftKey,
      });
      if (action === 'focus-dialog') {
        e.preventDefault();
        dialog?.focus();
      } else if (action === 'focus-first') {
        e.preventDefault();
        items[0]?.focus();
      } else if (action === 'focus-last') {
        e.preventDefault();
        items[items.length - 1]?.focus();
      }
    };
    document.addEventListener('keydown', onKey, true);
    return () => {
      document.removeEventListener('keydown', onKey, true);
      previous?.focus?.({ preventScroll: true });
    };
  }, [open]);

  return dialogRef;
}
