import { useCallback, useEffect, useState } from 'react';

const STORAGE_KEY = 'cbp-console-scale';

export const UI_SCALE_OPTIONS: Array<{ value: string; scale: number; label: string }> = [
  { value: '0.9', scale: 0.9, label: '90%' },
  { value: '1', scale: 1, label: '100%' },
  { value: '1.1', scale: 1.1, label: '110%' },
  { value: '1.25', scale: 1.25, label: '125%' },
  { value: '1.4', scale: 1.4, label: '140%' },
];

function resolveInitialScale(): number {
  try {
    const saved = window.localStorage.getItem(STORAGE_KEY);
    const parsed = saved === null ? NaN : Number(saved);
    if (UI_SCALE_OPTIONS.some((o) => o.scale === parsed)) return parsed;
  } catch {
    // ignore storage errors
  }
  return 1;
}

export function useUiScale() {
  const [scale, setScaleState] = useState<number>(resolveInitialScale);

  useEffect(() => {
    document.documentElement.style.zoom = String(scale);
    document.documentElement.style.setProperty('--ui-zoom', String(scale));
    try {
      window.localStorage.setItem(STORAGE_KEY, String(scale));
    } catch {
      // ignore
    }
  }, [scale]);

  const setScale = useCallback((next: number) => {
    if (!UI_SCALE_OPTIONS.some((o) => o.scale === next)) return;
    setScaleState(next);
  }, []);

  return { scale, setScale };
}
