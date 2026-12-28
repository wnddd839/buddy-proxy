export const DIALOG_FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not([disabled])',
  'textarea:not([disabled])',
  'input:not([disabled])',
  'select:not([disabled])',
  '[tabindex]',
].join(',');

/** 收集弹框内真正可聚焦的元素：排除 tabindex=-1、禁用、hidden/inert/aria-hidden 与不可见元素。 */
export function collectFocusable(root: ParentNode | null | undefined): HTMLElement[] {
  if (!root || typeof (root as ParentNode).querySelectorAll !== 'function') return [];
  const nodes = Array.from(root.querySelectorAll<HTMLElement>(DIALOG_FOCUSABLE_SELECTOR));
  return nodes.filter((el) => {
    if (!el) return false;
    if (el.tabIndex < 0) return false;
    if (
      el.hidden ||
      el.hasAttribute('hidden') ||
      el.hasAttribute('disabled') ||
      el.getAttribute('aria-hidden') === 'true'
    ) {
      return false;
    }
    if (typeof el.matches === 'function' && el.matches(':disabled')) return false;
    if (typeof el.closest === 'function' && el.closest('[hidden], [inert], [aria-hidden="true"]')) {
      return false;
    }
    if (typeof el.getClientRects === 'function' && el.getClientRects().length === 0) return false;
    return true;
  });
}

export type TabTrapAction = 'focus-dialog' | 'focus-first' | 'focus-last' | 'native';

/**
 * 计算 Tab 键应该把焦点送到哪里：
 * - 列表为空：聚焦 dialog 本身
 * - 焦点不在列表内（在 dialog 容器/外部）：正向拉回 first，反向拉回 last
 * - 在列表首/尾继续反向/正向：循环到 last/first
 * - 其余情况保持浏览器原生顺序（native）
 */
export function resolveTabTrapAction(args: {
  itemCount: number;
  activeIndex: number;
  shiftKey: boolean;
}): TabTrapAction {
  const { itemCount, activeIndex, shiftKey } = args;
  if (itemCount <= 0) return 'focus-dialog';
  const inList = activeIndex >= 0 && activeIndex < itemCount;
  if (shiftKey) {
    if (!inList || activeIndex === 0) return 'focus-last';
    return 'native';
  }
  if (!inList || activeIndex === itemCount - 1) return 'focus-first';
  return 'native';
}
