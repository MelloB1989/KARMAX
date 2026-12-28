import { createContext, useContext, useEffect, useMemo, useRef, useState, type CSSProperties } from 'react';
import { CARD, filesBox, GAP, inOrder, isPicture, sizeText, WIDEST } from '../files';
import type { AgentChatProps, ChatFile, ComposerFile, Words } from '../types';
import { Again, Cross, Sheet } from './icons';
import { useLook } from './look';
import { calm, SPRING } from './motion';

type Shelf = { pictures: Record<string, string>; want: (file: string) => void; onFile?: AgentChatProps['onFile'] };
export const PicturesContext = createContext<Shelf>({ pictures: {}, want: () => {} });

const said = (word: string, { name }: ChatFile) => word.replace('{name}', name);

/** The files of a message. Every frame has its size before its picture is there. */
export function Files({ item, files }: { item: string; files: ChatFile[] }) {
  const { words } = useLook();
  const { onFile } = useContext(PicturesContext);
  const sorted = useMemo(() => inOrder(files), [files]);
  // The page's own units, so that a card grows with the text; `filesBox` gives the shape.
  const { frames } = useMemo(() => filesBox(sorted, WIDEST), [sorted]);
  return (
    <div className="kc-files">
      {sorted.map((file, n) => {
        const picture = isPicture(file);
        const wide = (frames[n]?.width ?? 0) === WIDEST;
        return (
          <button key={file.id} type="button" className={picture ? 'kc-shot' : 'kc-paper'} data-file={file.id} data-wide={wide || undefined}
            aria-label={said(words.openFile, file)} onClick={() => onFile?.({ file: file.id, item })}>
            {picture ? <Picture file={file} /> : <Paper file={file} />}
          </button>
        );
      })}
    </div>
  );
}

function Paper({ file }: { file: ChatFile }) {
  const { words } = useLook();
  return (
    <>
      <Sheet />
      <span>
        <b className="kc-medium">{file.name}</b>
        <small>{sizeText(file.size, words)}</small>
      </span>
    </>
  );
}

/** Asked for when it comes near the screen, and shown once all of it is there. */
function Picture({ file }: { file: ChatFile }) {
  const { pictures, want } = useContext(PicturesContext);
  const uri = file.uri ?? pictures[file.id];
  const box = useRef<HTMLSpanElement>(null);
  const [there, setThere] = useState(false);
  const [broken, setBroken] = useState(false);
  useEffect(() => {
    if (uri !== undefined || !box.current) return;
    const near = new IntersectionObserver((seen) => {
      if (!seen.some(({ isIntersecting }) => isIntersecting)) return;
      near.disconnect();
      want(file.id);
    }, { root: box.current.closest('.kc-scroll'), rootMargin: '600px 0px' });
    near.observe(box.current);
    return () => near.disconnect();
  }, [file.id, uri, want]);
  return (
    <span ref={box} className="kc-picture" data-there={there || undefined}>
      {uri && !broken ? (
        <img src={uri} alt="" draggable={false} decoding="async" onLoad={() => setThere(true)} onError={() => setBroken(true)}
          ref={(img) => { if (img?.complete && img.naturalWidth) setThere(true); }} />
      ) : null}
      {uri === '' || broken ? <span className="kc-lost"><Sheet /><small>{file.name}</small></span> : null}
    </span>
  );
}

/** What goes with the next message: small, above the text. */
export function Tray({ files, onFile, onRemove, onRetry }: {
  files: ComposerFile[];
  onFile?: AgentChatProps['onFile'];
  onRemove?: AgentChatProps['onFileRemove'];
  onRetry?: AgentChatProps['onFileRetry'];
}) {
  const { words } = useLook();
  if (files.length === 0) return null;
  return (
    <ul className="kc-tray">
      {files.map((file) => (
        <li key={file.id} className="kc-in" data-state={file.state} data-picture={isPicture(file) || undefined}>
          <button type="button" className={isPicture(file) ? 'kc-shot' : 'kc-paper'} data-file={file.id}
            aria-label={file.state === 'failed' ? said(words.retryFile, file) : said(words.openFile, file)}
            aria-description={[file.state === 'failed' ? file.note : stateText(file, words), sizeText(file.size, words)].filter(Boolean).join(', ')}
            onClick={() => (file.state === 'failed' ? onRetry : onFile)?.({ file: file.id })}>
            {isPicture(file) ? <Picture file={file} /> : <Paper file={file} />}
            {file.state === 'failed' ? <span className="kc-veil"><Again /></span>
              : file.state === 'ready' ? null : <span className="kc-veil"><Ring part={file.state === 'uploading' ? file.progress : undefined} /></span>}
          </button>
          <button type="button" className="kc-away" aria-label={said(words.removeFile, file)} onClick={() => onRemove?.({ file: file.id })}>
            <i><Cross /></i>
          </button>
          {file.state === 'failed' && file.note ? <small className="kc-why">{file.note}</small> : null}
        </li>
      ))}
    </ul>
  );
}

const stateText = ({ state, progress = 0 }: ComposerFile, words: Words) =>
  state === 'ready' ? words.uploaded : words.uploading.replace('{n}', String(Math.round(progress * 100)));

const ROUND = 2 * Math.PI * 9;
/** Without a part it only turns: nobody knows yet how much there is. */
export function Ring({ part }: { part?: number }) {
  const shown = Math.max(0.04, Math.min(1, part ?? 0.22));
  return (
    <svg className="kc-ring" data-turns={part === undefined || undefined} width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.25" strokeLinecap="round" aria-hidden>
      <circle cx="12" cy="12" r="9" opacity=".3" />
      <circle cx="12" cy="12" r="9" transform="rotate(-90 12 12)" style={{ strokeDasharray: ROUND, strokeDashoffset: ROUND * (1 - shown) }} />
    </svg>
  );
}

export type Shown = { uri: string; name: string; type?: string; from?: DOMRect };

/** One picture, large. A second finger or the wheel brings it nearer, a tap beside it or Escape closes it. */
export function Viewer({ uri, name, from, close }: Shown & { close: () => void }) {
  const { words } = useLook();
  const box = useRef<HTMLDivElement>(null);
  const img = useRef<HTMLImageElement>(null);
  const [zoom, setZoom] = useState(1);
  useEffect(() => {
    const last = document.activeElement as HTMLElement | null;
    box.current?.focus();
    return () => last?.focus?.();
  }, []);
  const grow = () => {
    const now = img.current?.getBoundingClientRect();
    if (!now || !from || calm()) return;
    img.current?.animate(
      [{ transform: `translate(${from.x + from.width / 2 - now.x - now.width / 2}px,${from.y + from.height / 2 - now.y - now.height / 2}px) scale(${from.width / now.width})`, opacity: 0.4 }, { transform: 'none', opacity: 1 }],
      { duration: 420, easing: SPRING },
    );
  };
  return (
    <div ref={box} className="kc-viewer" role="dialog" aria-modal aria-label={name} tabIndex={-1}
      onKeyDown={({ key }) => key === 'Escape' && close()}
      onClick={({ target }) => (target === box.current || target === box.current?.firstElementChild) && close()}>
      <div>
        <img ref={img} src={uri} alt={name} onLoad={grow} style={{ '--zoom': zoom } as CSSProperties}
          onDoubleClick={() => setZoom(zoom > 1 ? 1 : 2.5)} />
      </div>
      <div className="kc-bar">
        <a className="kc-medium" href={uri} download={name}>{words.share}</a>
        <button type="button" aria-label={words.close} onClick={close}><Cross /></button>
      </div>
    </div>
  );
}

export const filesCss = `
.kc-files{position:relative;z-index:1;display:flex;flex-wrap:wrap;gap:${GAP}px;width:${WIDEST}px;max-width:calc(100% + 1.25rem);margin:-.25rem -.625rem;box-sizing:content-box}
.kc-files:not(:last-child){margin-bottom:.625rem}
.kc-shot{position:relative;display:block;width:calc(50% - ${GAP / 2}px);aspect-ratio:1;border-radius:calc(var(--r-bubble) - .375rem);overflow:hidden;padding:0}
.kc-files .kc-shot[data-wide]{width:100%;aspect-ratio:1/.72}
.kc-picture{position:absolute;inset:0;background:color-mix(in srgb,currentColor 12%,transparent)}
.kc-picture img{width:100%;height:100%;object-fit:cover;display:block;opacity:0;transition:opacity .22s}
.kc-picture[data-there] img{opacity:1}
.kc-lost{position:absolute;inset:0;display:grid;place-content:center;justify-items:center;gap:.25rem;padding:.5rem;text-align:center;overflow:hidden}
.kc-lost small{max-width:100%;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.kc-paper{position:relative;display:flex;align-items:center;gap:.625rem;width:100%;min-height:${CARD}px;padding:.5rem .75rem;border-radius:calc(var(--r-bubble) - .375rem);background:color-mix(in srgb,currentColor 12%,transparent);text-align:left;color:inherit;overflow:hidden}
.kc-paper>svg{flex:none}
.kc-paper>span:not(.kc-veil){min-width:0;display:block;line-height:1.3}
.kc-paper b,.kc-paper small{display:block;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.kc-paper b{font-size:var(--fact);font-weight:var(--w-medium)}
.kc-paper small,.kc-lost small,.kc-why{font-size:.75rem;opacity:.8}
.kc-tray{flex:1 0 100%;order:-2;min-width:0;display:flex;gap:.625rem;margin:0;padding:.75rem .875rem 0;list-style:none;overflow-x:auto;scrollbar-width:none}
.kc-tray>li{position:relative;flex:none;width:4.5rem}
.kc-tray>li:not([data-picture]){width:11rem}
.kc-tray .kc-shot,.kc-tray .kc-paper{width:100%;height:4.5rem;aspect-ratio:auto;border-radius:.875rem;background:var(--surface);color:var(--text)}
.kc-tray .kc-paper{padding-right:2rem}
.kc-veil{position:absolute;inset:0;display:grid;place-items:center;background:color-mix(in srgb,var(--raised) 62%,transparent);color:var(--text)}
.kc-tray .kc-paper .kc-veil{inset:0 auto 0 0;width:2.5rem;padding-left:.375rem;background:var(--surface)}
.kc-tray [data-state=failed] .kc-veil{color:var(--broken)}
.kc-tray [data-state=failed] .kc-shot::after,.kc-tray [data-state=failed] .kc-paper::after{content:"";position:absolute;inset:0;border-radius:inherit;box-shadow:inset 0 0 0 1.5px var(--broken)}
.kc-ring circle{transition:stroke-dashoffset .3s}
.kc-ring[data-turns]{animation:kc-turn 1.1s linear infinite}
@keyframes kc-turn{to{transform:rotate(1turn)}}
.kc-away{position:absolute;top:-.5rem;right:-.5rem;width:2.75rem;height:2.75rem;display:grid;place-items:start end;padding:.625rem}
.kc-away i{width:1.25rem;height:1.25rem;border-radius:50%;display:grid;place-items:center;background:var(--text);color:var(--background)}
.kc-away svg{width:.625rem;height:.625rem}
.kc-why{display:block;margin-top:.25rem;color:var(--text);opacity:1;line-height:1.25}
.kc-go[data-waits]>span{background:var(--surface);color:var(--text)}
.kc-go[data-waits]>span>.kc-ring{opacity:1;transform:none}
.kc-viewer{position:absolute;inset:0;z-index:20;background:#000;color:#fff;outline:none;animation:kc-w .2s}
.kc-viewer>div:first-child{position:absolute;inset:0;overflow:auto;display:grid;place-items:center}
.kc-viewer img{max-width:calc(100% * var(--zoom));width:calc(100% * var(--zoom));max-height:calc(100% * var(--zoom));object-fit:contain;touch-action:pinch-zoom}
.kc-bar{position:absolute;top:0;left:0;right:0;display:flex;justify-content:space-between;align-items:center;padding:.5rem .75rem}
.kc-bar>*{min-width:2.75rem;min-height:2.75rem;display:grid;place-items:center;color:#fff;text-decoration:none;padding:0 .75rem;border-radius:1.375rem;background:rgba(0,0,0,.45)}
@media (prefers-reduced-motion:reduce){.kc-ring[data-turns]{animation-duration:4s}}
`;
