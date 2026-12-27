import { useRef, type ReactNode } from 'react';

/** Words that change: the old ones roll out at the top, the new ones in from below. */
export function Roll({ id, children, className = '' }: { id: string; children: ReactNode; className?: string }) {
  const now = useRef({ id, children });
  const was = useRef<{ id: string; children: ReactNode }>(undefined);
  if (now.current.id !== id) was.current = now.current;
  now.current = { id, children };
  const old = was.current?.id === id ? undefined : was.current;
  return (
    <span className={`kc-roll ${className}`}>
      {old ? <span key={`${old.id} out`} className="kc-roll-out" aria-hidden>{old.children}</span> : null}
      <span key={id} className={old ? 'kc-roll-in' : undefined}>{children}</span>
    </span>
  );
}
