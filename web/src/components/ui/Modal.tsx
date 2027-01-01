import React, { useEffect, useId, useRef } from 'react';
import { X } from 'lucide-react';
import { useDialogFocus } from './useDialogFocus';

/**
 * Modal 打开时把背景（祖先链上的所有兄弟节点）标记 aria-hidden + inert，
 * 关闭时精确还原原值。必须在 useDialogFocus 之前调用，确保 cleanup 先解除 inert、
 * 焦点恢复再回到触发元素。
 */
function useModalBackgroundInert(
  open: boolean,
  modalRef: React.RefObject<HTMLDivElement | null>,
) {
  useEffect(() => {
    if (!open) return;
    const modal = modalRef.current;
    const body = modal?.ownerDocument?.body;
    if (!modal || !body) return;
    const touched: Array<{ el: Element; ariaHidden: string | null; hadInert: boolean }> = [];
    const mark = (el: Element) => {
      if (el === modal || el.contains(modal) || modal.contains(el)) return;
      if (touched.some((t) => t.el === el)) return;
      touched.push({
        el,
        ariaHidden: el.getAttribute('aria-hidden'),
        hadInert: el.hasAttribute('inert'),
      });
      el.setAttribute('aria-hidden', 'true');
      el.setAttribute('inert', '');
      if ('inert' in el) (el as HTMLElement).inert = true;
    };
    let node: Element | null = modal;
    while (node && node !== body) {
      const parent: Element | null = node.parentElement;
      if (!parent) break;
      for (const sibling of Array.from(parent.children) as Element[]) {
        if (sibling !== node) mark(sibling);
      }
      node = parent;
    }
    return () => {
      for (const t of touched) {
        if (t.ariaHidden == null) t.el.removeAttribute('aria-hidden');
        else t.el.setAttribute('aria-hidden', t.ariaHidden);
        if (!t.hadInert) {
          t.el.removeAttribute('inert');
          if ('inert' in t.el) (t.el as HTMLElement).inert = false;
        }
      }
    };
  }, [open, modalRef]);
}

interface ModalProps {
  open: boolean;
  onClose: () => void;
  title: string;
  subtitle?: string;
  id?: string;
  titleId?: string;
  maxWidth?: string;
  children: React.ReactNode;
}

export function Modal({
  open,
  onClose,
  title,
  subtitle,
  id,
  titleId,
  maxWidth = 'max-w-xl',
  children,
}: ModalProps) {
  const autoTitleId = useId();
  const resolvedTitleId = titleId || `modal-title-${autoTitleId}`;
  const resolvedDescId = subtitle ? `modal-subtitle-${autoTitleId}` : undefined;
  const rootRef = useRef<HTMLDivElement>(null);
  useModalBackgroundInert(open, rootRef);
  const dialogRef = useDialogFocus(open, onClose);

  if (!open) return null;

  return (
    <div
      id={id}
      ref={rootRef}
      className="fixed inset-0 z-50 flex items-center justify-center p-4 bg-black/45 backdrop-blur-[2px]"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby={resolvedTitleId}
        aria-describedby={resolvedDescId}
        className={`w-full ${maxWidth} max-h-[calc(88vh/var(--ui-zoom,1))] flex flex-col bg-[var(--surface)] border border-[var(--border-strong)] rounded-[var(--radius)] shadow-[var(--shadow-lg)] overflow-hidden ds-page-enter focus:outline-none`}
      >
        <div className="px-5 py-4 border-b border-[var(--border)] flex items-start justify-between gap-4">
          <div className="min-w-0">
            <h3 id={resolvedTitleId} className="ds-heading text-lg text-[var(--fg)] m-0 break-words">
              {title}
            </h3>
            {subtitle && (
              <p id={resolvedDescId} className="text-xs text-[var(--fg-3)] mt-1 leading-relaxed">{subtitle}</p>
            )}
          </div>
          <button
            type="button"
            aria-label="关闭"
            onClick={onClose}
            className="p-1.5 rounded-[var(--radius-sm)] text-[var(--fg-3)] hover:text-[var(--fg)] hover:bg-[var(--surface-hover)] transition cursor-pointer shrink-0"
          >
            <X className="w-4 h-4" />
          </button>
        </div>
        <div className="p-5 overflow-y-auto flex-1">{children}</div>
      </div>
    </div>
  );
}
