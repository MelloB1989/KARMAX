/** Everything the web version looks like. The values come in as variables (see vars.ts). */
export const css = `
.kc{--spring:linear(0,0.063,0.203,0.366,0.524,0.66,0.77,0.854,0.914,0.955,0.982,0.998,1.007,1.01,1.011,1.01,1.009,1.007,1.005,1.004,1.002,1.002,1.001,1,1);position:relative;flex:1;min-height:0;display:flex;overflow:hidden;background:var(--background);color:var(--text);
  font:var(--w-regular) var(--body)/var(--lead) var(--f-regular);-webkit-font-smoothing:antialiased;text-rendering:optimizeLegibility;
  -webkit-tap-highlight-color:transparent;overflow-wrap:anywhere}
:where(.kc) *{box-sizing:border-box}
:where(.kc) button{font:inherit;color:inherit;background:none;border:0;margin:0;padding:0;text-align:inherit;cursor:pointer;touch-action:manipulation}
.kc :focus-visible{outline:2px solid var(--accent);outline-offset:2px}
.kc textarea:focus-visible{outline:none}
.kc-own:focus-visible{box-shadow:inset 0 0 0 1px color-mix(in srgb,var(--accent) 45%,transparent)}
.kc-scroll{position:absolute;inset:0;overflow-y:auto;overflow-x:hidden;overscroll-behavior:contain;scrollbar-width:none;overflow-anchor:none}
.kc-scroll::-webkit-scrollbar{display:none}
.kc-list{max-width:44rem;margin:0 auto;min-height:100%;display:flex;flex-direction:column;justify-content:flex-start;padding:0 var(--gutter)}
.kc-item{margin-top:var(--item)}
.kc-item[data-kind=mine]{position:relative;z-index:1}
.kc-item[data-old]{content-visibility:auto;contain-intrinsic-size:auto 12rem}
.kc-item[data-kind=work]{margin-top:calc(var(--item)*.75)}
.kc-item[data-kind=work]+.kc-item[data-kind=answer]{margin-top:calc(var(--item)*.5)}
.kc-item[data-kind=mine]+.kc-item[data-kind=mine]{margin-top:.375rem}
.kc-in{animation:kc-in .36s var(--spring) both}
@keyframes kc-in{from{opacity:0;transform:translateY(10px)}}
.kc-fact{font-size:var(--fact);line-height:1.4;color:var(--muted);font-variant-numeric:tabular-nums}
.kc-strong{font-family:var(--f-semibold);font-weight:var(--w-semibold)}
.kc-medium{font-family:var(--f-medium);font-weight:var(--w-medium)}

.kc-mine{display:flex;flex-direction:column;align-items:flex-end;padding-left:18%}
.kc-bubble{position:relative;max-width:100%;padding:.625rem 1rem;color:var(--onMine);white-space:pre-wrap;line-height:1.4}
.kc-bubble::before{content:"";position:absolute;inset:0;border-radius:var(--r-bubble);background:var(--mine);z-index:0}
.kc-mine[data-theirs]{align-items:flex-start;padding:0 18% 0 0}
.kc-mine[data-theirs] .kc-bubble{color:var(--text)}
.kc-mine[data-theirs] .kc-bubble::before{background:var(--surface)}
.kc-bubble::after{content:"";position:absolute;inset:0;border-radius:var(--r-bubble);opacity:0;pointer-events:none;background:radial-gradient(120% 160% at 0 0,color-mix(in srgb,var(--aurora3) 55%,transparent),transparent 75%)}
.kc-prompt{position:relative;z-index:1}
.kc-prompt>span{display:block}
.kc-all{display:none;position:relative;z-index:1;align-items:center;gap:.375rem;width:calc(100% + 2rem);min-height:2.75rem;margin:0 -1rem -.625rem;padding:0 1rem;color:inherit;font-size:var(--fact);text-align:left}
.kc-all svg{transform:rotate(90deg);transition:transform .3s cubic-bezier(.22,1,.36,1)}
.kc-all[aria-expanded=true] svg{transform:rotate(270deg)}
.kc-bubble[data-cut]{width:100%}
.kc-bubble[data-cut]>.kc-all{display:flex}
.kc-bubble[data-cut]>.kc-prompt{overflow:hidden}
.kc-bubble[data-cut]:not([data-open])>.kc-prompt{height:calc(var(--lines)*1lh);mask-image:linear-gradient(to top,transparent,#000 2.5lh)}
.kc-below{display:flex;gap:.5rem;align-items:center;padding:.375rem .375rem 0;min-height:1.5rem}
.kc-below button{min-height:2.75rem;margin:-.75rem -.5rem;padding:0 .5rem;color:var(--text)}

.kc-page>*+*{margin-top:var(--block)}
:where(.kc-page>h2,.kc-page>h3,.kc-page>h4){margin:0}
.kc-page>h2,.kc-page>h3,.kc-page>h4{font-family:var(--f-semibold);font-weight:var(--w-semibold);line-height:1.3;letter-spacing:-.012em;text-wrap:balance}
.kc-page>h2{font-size:var(--title);letter-spacing:-.02em}
.kc-page>h3{font-size:var(--heading)}
.kc-page>h4{font-size:var(--body)}
.kc-page>*+h2,.kc-page>*+h3,.kc-page>*+h4{margin-top:calc(var(--block)*2)}
.kc-page>h2+*,.kc-page>h3+*,.kc-page>h4+*{margin-top:calc(var(--block)*.6)}
:where(.kc-page p){margin:0;white-space:pre-wrap}
:where(.kc-page ul){list-style:none;margin:0;padding:0;display:grid;gap:.5rem}
.kc-page li{display:grid;grid-template-columns:1.375rem minmax(0,1fr);padding-left:calc(var(--depth)*1.375rem)}
.kc-page li>i{font-style:normal;color:var(--muted);font-variant-numeric:tabular-nums}
.kc-box{width:1rem;height:1rem;margin-top:.25rem;border-radius:.3125rem;box-shadow:inset 0 0 0 1.5px var(--muted);display:grid;place-items:center}
.kc-box[data-on]{background:var(--accent);box-shadow:none;color:var(--onAccent)}
.kc-page a{color:inherit;text-decoration:underline;text-decoration-color:color-mix(in srgb,var(--muted) 60%,transparent);text-decoration-thickness:1px;text-underline-offset:.2em}
.kc-page a:hover{text-decoration-color:currentColor}
.kc-page code{font-family:var(--f-mono);font-size:.875em;background:var(--surface);border-radius:.375rem;padding:.125em .3em}
:where(.kc-page blockquote){margin:0;padding-left:1rem;border-left:2px solid var(--line);color:var(--muted)}
.kc-page blockquote>*+*{margin-top:var(--block)}
.kc-page hr{border:0;height:1px;background:var(--line);margin:calc(var(--block)*1.6) 0}
.kc-code{position:relative;background:var(--surface);border-radius:var(--r-code);overflow:hidden}
.kc-code pre{margin:0;padding:.875rem 1rem 1rem;overflow-x:auto;scrollbar-width:none;font:400 var(--mono)/1.55 var(--f-mono);tab-size:2}
.kc-code[data-more]::after{content:"";position:absolute;right:0;top:2.5rem;bottom:0;width:2.75rem;pointer-events:none;background:linear-gradient(to left,var(--surface),color-mix(in srgb,var(--surface) 0%,transparent))}
.kc-code header{display:flex;align-items:center;justify-content:space-between;height:2.5rem;padding:0 .25rem 0 1rem;margin-bottom:-.875rem}
.kc-code header button{min-width:2.75rem;min-height:2.75rem;padding:0 .75rem;color:var(--muted);font-size:var(--fact)}
.kc-code header button:hover{color:var(--text)}
.kc-table{margin-inline:calc(var(--gutter)*-1);padding-inline:var(--gutter);overflow-x:auto;scrollbar-width:none}
.kc-table table{border-collapse:collapse;min-width:100%;font-variant-numeric:tabular-nums;line-height:1.4;overflow-wrap:normal}
.kc-table th{font-weight:var(--w-regular);font-size:var(--fact);color:var(--muted);padding:0 1.25rem .5rem 0;white-space:nowrap}
.kc-table td{padding:.625rem 1.25rem .625rem 0;border-top:1px solid var(--line);vertical-align:top;max-width:18rem}
.kc-table th:last-child,.kc-table td:last-child{padding-right:0}
.kc .kc-chip{display:inline-flex;align-items:center;gap:.4375rem;max-width:100%;vertical-align:bottom;height:1.625rem;padding:0 .6875rem 0 .375rem;border-radius:1rem;background:var(--raised);
  font-family:var(--f-medium);font-weight:var(--w-medium);font-size:.9375em;line-height:1.625rem;transition:transform .16s cubic-bezier(.22,1,.36,1)}
.kc-chip:active{transform:scale(.97)}
.kc-chip svg{flex:none;border-radius:50%;box-shadow:0 0 0 1px color-mix(in srgb,var(--muted) 45%,transparent)}
.kc-chip>span{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.kc-w{animation:kc-word .24s ease-out both}
@keyframes kc-word{from{opacity:0;color:var(--accent)}}
@keyframes kc-w{from{opacity:0}}

.kc-line{display:flex;align-items:center;gap:.75rem;min-height:1.75rem}
.kc-now{display:flex;gap:.625rem;align-items:baseline;min-width:0;color:var(--muted)}
.kc-since{color:var(--live);white-space:nowrap;animation:kc-w .3s ease-out both}
.kc-roll{display:inline-grid;min-width:0;max-width:100%;overflow:clip;overflow-clip-margin:.125rem}
.kc-roll>span{grid-area:1/1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.kc-roll-in{animation:kc-roll-in .34s var(--spring) both}
.kc-roll-out{animation:kc-roll-out .2s cubic-bezier(.4,0,1,1) both}
@keyframes kc-roll-in{from{opacity:0;transform:translateY(80%)}}
@keyframes kc-roll-out{to{opacity:0;transform:translateY(-70%)}}
.kc-folds{animation:kc-folds .42s var(--spring) both}
@keyframes kc-folds{from{opacity:0;transform:translate(2.5rem,.75rem)}}
.kc-orbit{position:absolute;inset:-5px;border-radius:50%;opacity:0;pointer-events:none;animation:kc-orbit .5s cubic-bezier(.35,0,.35,1);
  background:conic-gradient(transparent 30%,var(--aurora1) 60%,var(--aurora2) 80%,var(--aurora3) 98%,transparent);
  mask:radial-gradient(closest-side,transparent calc(100% - 2px),#000 calc(100% - 1.5px));-webkit-mask:radial-gradient(closest-side,transparent calc(100% - 2px),#000 calc(100% - 1.5px))}
@keyframes kc-orbit{0%{opacity:0;transform:rotate(-40deg)}25%,65%{opacity:1}to{opacity:0;transform:rotate(330deg)}}
.kc-worked{display:inline-flex;align-items:center;gap:.375rem;min-height:2.75rem;margin:-.625rem 0;color:var(--muted)}
.kc-worked svg{transition:transform .24s cubic-bezier(.22,1,.36,1)}
.kc-worked[aria-expanded=true] svg{transform:rotate(90deg)}
.kc-fold{display:grid;grid-template-rows:0fr;opacity:0;visibility:hidden;transition:grid-template-rows .28s cubic-bezier(.32,.72,0,1),opacity .2s,visibility 0s .28s}
.kc-fold[data-on]{grid-template-rows:1fr;opacity:1;visibility:visible;transition-delay:0s}
.kc-fold>div{overflow:hidden}
.kc-steps{list-style:none;margin:0;padding:.75rem 0 .25rem;display:grid;gap:.75rem}
.kc-steps li{display:grid;grid-template-columns:1rem minmax(0,1fr);gap:.125rem .625rem;align-items:center;line-height:1.35}
.kc-steps code{grid-column:2;font:400 var(--fact)/1.4 var(--f-mono);color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}

.kc-card{background:var(--raised);border-radius:var(--r-card);padding:1.25rem}
.kc-card h4{margin:0;font:var(--w-semibold) var(--body)/1.35 var(--f-semibold)}
.kc-card>*+*{margin-top:1rem}
.kc-before{color:var(--muted);line-height:1.45}
.kc-before del{text-decoration:none;background:linear-gradient(currentColor,currentColor) 0 58%/100% 1px no-repeat}
.kc-after ins{text-decoration:none}
.kc-card[data-fresh] del{animation:kc-strike .4s cubic-bezier(.45,0,.3,1) .36s backwards}
@keyframes kc-strike{from{background-size:0 1px}}
.kc-card[data-fresh] .kc-after{animation:kc-uncover .44s cubic-bezier(.3,0,.2,1) .72s backwards}
@keyframes kc-uncover{from{clip-path:inset(0 100% 0 0 round 1rem)}to{clip-path:inset(0 0 0 0 round 1rem)}}
.kc-card[data-fresh]{animation:kc-rises .42s var(--spring) both}
@keyframes kc-rises{from{opacity:0;transform:translateY(28px) scale(.97)}}
.kc-card[data-fresh] .kc-after{background:var(--added);color:var(--onAdded);border-radius:calc(var(--r-card) - .625rem);padding:.75rem .875rem;margin-inline:-.25rem;line-height:1.45}
.kc-card>.kc-before+.kc-after{margin-top:.625rem}
.kc-facts{display:grid;grid-template-columns:auto minmax(0,1fr);gap:.375rem 1.25rem;margin-bottom:0}
.kc-facts dt{color:var(--muted)}.kc-facts dd{margin:0;font-variant-numeric:tabular-nums}
.kc-actions{display:flex;flex-wrap:wrap;gap:.25rem;margin-inline:-.25rem;margin-bottom:-.25rem}
.kc-actions .kc-action{flex:1 1 auto;text-align:center}
.kc-action{min-height:2.75rem;padding:.5rem 1.125rem;line-height:1.25;border-radius:1.375rem;font-family:var(--f-medium);font-weight:var(--w-medium);transition:transform .16s cubic-bezier(.22,1,.36,1),opacity .2s}
.kc-action:active{transform:scale(.97)}
.kc-action[data-main]{background:var(--accent);color:var(--onAccent)}
.kc-action[data-busy]{opacity:.6}
.kc-options{display:grid;gap:.375rem;margin-inline:-.5rem}
.kc-option{position:relative;isolation:isolate;overflow:hidden;display:grid;grid-template-columns:1.25rem minmax(0,1fr);gap:0 .875rem;align-items:center;width:100%;min-height:3.25rem;padding:.625rem .875rem;border-radius:calc(var(--r-card) - .5rem);
  transition:color .18s,transform .16s cubic-bezier(.22,1,.36,1)}
.kc-option::before{content:"";position:absolute;z-index:-1;left:var(--x,1.5rem);top:var(--y,50%);width:44rem;height:44rem;margin:-22rem;border-radius:50%;background:var(--added);transform:scale(0);opacity:0;transition:transform .2s,opacity .2s}
.kc-option[aria-checked=true]{color:var(--onAdded)}
.kc-option[aria-checked=true]::before{transform:none;opacity:1;transition:transform .48s cubic-bezier(.25,.6,.3,1),opacity .08s}
.kc-option:active{transform:scale(.985)}
.kc-option small{grid-column:2;font-size:var(--fact);line-height:1.4;color:var(--muted)}
.kc-option[aria-checked=true] small{color:inherit;opacity:.8}
.kc-mark{width:1.25rem;height:1.25rem;border-radius:50%;box-shadow:inset 0 0 0 1.5px var(--muted);display:grid;place-items:center;color:var(--onAccent);transition:background .18s,box-shadow .18s}
.kc-mark[data-multi]{border-radius:.375rem}
.kc-mark svg{transform:scale(0);transition:transform .26s cubic-bezier(.34,1.4,.64,1)}
[aria-checked=true]>.kc-mark{background:var(--accent);box-shadow:none}
[aria-checked=true]>.kc-mark svg{transform:none}
.kc-own{width:100%;min-height:2.75rem;padding:.625rem .875rem;border:0;border-radius:calc(var(--r-card) - .5rem);background:var(--surface);color:var(--text);font:inherit;line-height:1.4;resize:none;outline:none;display:block}
.kc-own::placeholder,.kc-field textarea::placeholder{color:var(--muted);opacity:1}
.kc-chosen{display:flex;gap:.625rem;align-items:flex-start}
.kc-chosen svg{flex:none;margin-top:.25rem;color:var(--muted);animation:kc-done 1.6s ease-out both}
@keyframes kc-done{0%,55%{color:var(--done)}}
.kc-answered{position:relative;isolation:isolate;display:grid;gap:.5rem}
.kc-ghost{position:absolute;z-index:-1;inset:0 0 auto;border-radius:var(--r-card);background:var(--raised);transform-origin:top;opacity:0;pointer-events:none}
.kc-draws path{stroke-dasharray:12;animation:kc-draw .32s cubic-bezier(.3,0,.2,1) .06s backwards}
@keyframes kc-draw{from{stroke-dashoffset:12}}
.kc-sent{position:relative;display:flex;align-items:center;min-height:2.75rem;padding-left:2.5rem}
.kc-sent>i{position:absolute;left:0;right:0;top:0;height:2.75rem;color:var(--onAdded);display:block}
.kc-sent>i::before{content:"";position:absolute;inset:0;background:var(--added);clip-path:inset(.5rem calc(100% - 1.75rem) .5rem 0 round .875rem)}
.kc-sent>i>b{position:absolute;inset:0;padding-left:.4375rem;display:flex;align-items:center}
.kc-sends>i{animation:kc-tick 1.7s ease-out both}
.kc-sends>i::before{animation:kc-pill .42s var(--spring) .52s backwards,kc-green 1.7s ease-out both}
.kc-sends>i>b{animation:kc-left .42s var(--spring) .52s backwards}
.kc-sends>span{animation:kc-in .32s var(--spring) .74s both}
@keyframes kc-pill{from{clip-path:inset(0 0 0 0 round 1.375rem)}}
@keyframes kc-left{from{transform:translateX(calc(50% - .875rem))}}
@keyframes kc-green{0%{background:var(--accent)}14%,70%{background:var(--done)}}
@keyframes kc-tick{0%,70%{color:var(--onAccent)}}
.kc-notice{display:flex;align-items:baseline;gap:.625rem;color:var(--muted);line-height:1.45}
.kc-notice .kc-action{display:block;padding:0;border-radius:.5rem;color:var(--text)}
.kc-day{text-align:center}

.kc-end{display:flex;align-items:center;gap:.875rem;min-height:1.75rem;margin-top:var(--item);padding-left:.125rem;transition:opacity .9s ease}
.kc-end[data-off]{opacity:0}
.kc-empty{position:relative;flex:1;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:2.75rem;text-align:center;padding:4rem 0 2rem}
.kc-empty>*{position:relative}
.kc-moonrise{animation:kc-moonrise .7s var(--spring) both}
@keyframes kc-moonrise{from{opacity:0;transform:translateY(9rem) scale(.72)}}
.kc-empty>h1{animation:kc-in .42s var(--spring) .3s both}
.kc-starters>.kc-starter{animation:kc-in .42s var(--spring) calc(.4s + var(--nth)*50ms) both}
.kc-empty>.kc-aurora{position:absolute;inset:0 calc(var(--gutter)*-1);pointer-events:none;animation:kc-w .7s ease-out both}
.kc-aurora{background:radial-gradient(52% 38% at 24% 46%,color-mix(in srgb,var(--aurora1) 14.50%,transparent) 0%,color-mix(in srgb,var(--aurora1) 14.05%,transparent) 12%,color-mix(in srgb,var(--aurora1) 12.74%,transparent) 25%,color-mix(in srgb,var(--aurora1) 10.71%,transparent) 38%,color-mix(in srgb,var(--aurora1) 8.16%,transparent) 50%,color-mix(in srgb,var(--aurora1) 5.38%,transparent) 62%,color-mix(in srgb,var(--aurora1) 2.78%,transparent) 75%,color-mix(in srgb,var(--aurora1) 0.80%,transparent) 88%,color-mix(in srgb,var(--aurora1) 0.00%,transparent) 100%),radial-gradient(56% 32% at 56% 34%,color-mix(in srgb,var(--aurora2) 14.50%,transparent) 0%,color-mix(in srgb,var(--aurora2) 14.05%,transparent) 12%,color-mix(in srgb,var(--aurora2) 12.74%,transparent) 25%,color-mix(in srgb,var(--aurora2) 10.71%,transparent) 38%,color-mix(in srgb,var(--aurora2) 8.16%,transparent) 50%,color-mix(in srgb,var(--aurora2) 5.38%,transparent) 62%,color-mix(in srgb,var(--aurora2) 2.78%,transparent) 75%,color-mix(in srgb,var(--aurora2) 0.80%,transparent) 88%,color-mix(in srgb,var(--aurora2) 0.00%,transparent) 100%),radial-gradient(46% 36% at 80% 54%,color-mix(in srgb,var(--aurora3) 14.50%,transparent) 0%,color-mix(in srgb,var(--aurora3) 14.05%,transparent) 12%,color-mix(in srgb,var(--aurora3) 12.74%,transparent) 25%,color-mix(in srgb,var(--aurora3) 10.71%,transparent) 38%,color-mix(in srgb,var(--aurora3) 8.16%,transparent) 50%,color-mix(in srgb,var(--aurora3) 5.38%,transparent) 62%,color-mix(in srgb,var(--aurora3) 2.78%,transparent) 75%,color-mix(in srgb,var(--aurora3) 0.80%,transparent) 88%,color-mix(in srgb,var(--aurora3) 0.00%,transparent) 100%)}
.kc-empty h1{margin:0;font:var(--w-medium) var(--display)/var(--tight) var(--f-display);letter-spacing:-.04em;text-wrap:balance;max-width:20rem}
.kc-starters{display:grid;gap:.5rem;padding-bottom:1.25rem}
.kc-starter{min-height:3.25rem;padding:.875rem 1.125rem;border-radius:var(--r-bubble);background:var(--surface);line-height:1.4;transition:transform .16s cubic-bezier(.22,1,.36,1)}
.kc-starter:active{transform:scale(.985)}

.kc-head{position:absolute;left:0;right:0;top:0;z-index:1;pointer-events:none;background:linear-gradient(to bottom,var(--background) 45%,color-mix(in srgb,var(--background) 0%,transparent))}
.kc-foot{position:absolute;z-index:2;left:0;right:0;bottom:0;pointer-events:none;padding:2.5rem max(.75rem,calc(50% - 22rem)) 0;background:linear-gradient(to top,var(--background) 35%,color-mix(in srgb,var(--background) 0%,transparent))}
.kc-field{position:relative;pointer-events:auto;display:flex;align-items:flex-end;border-radius:var(--r-field);background:var(--glass);backdrop-filter:blur(28px) saturate(1.6);-webkit-backdrop-filter:blur(28px) saturate(1.6);
  box-shadow:inset 0 0 0 .5px color-mix(in srgb,var(--text) 14%,transparent),0 8px 28px -12px rgba(5,8,16,.28)}
.kc-field textarea{flex:1;min-width:0;border:0;outline:none;background:none;color:inherit;font:inherit;line-height:1.4;resize:none;padding:.9375rem 0 .9375rem 1.25rem;max-height:calc(1.4em*6 + 1.875rem);scrollbar-width:none;display:block}
.kc-field:focus-within{box-shadow:inset 0 0 0 1px color-mix(in srgb,var(--accent) 45%,transparent),0 8px 28px -12px rgba(5,8,16,.28)}
.kc-plus{flex:none;width:3rem;height:3.25rem;display:grid;place-items:center;color:var(--muted)}
.kc-plus:hover{color:var(--text)}
.kc-attach{flex:none;position:relative}
.kc-attach .kc-menu{bottom:calc(100% + .375rem);left:.375rem;transform-origin:0 100%;backdrop-filter:none}
.kc-field[data-files]{flex-wrap:wrap}
.kc-field .kc-attach+textarea{padding-left:0}
.kc-go{flex:none;width:3.25rem;height:3.25rem;display:grid;place-items:center;transition:transform .28s cubic-bezier(.34,1.3,.64,1),opacity .18s}
.kc-go>span{width:2.25rem;height:2.25rem;border-radius:50%;display:grid;place-items:center;background:var(--accent);color:var(--onAccent)}
.kc-go[data-off]{transform:scale(.5);opacity:0;pointer-events:none}
.kc-go:active>span{transform:scale(.94)}
.kc-go>span>svg{grid-area:1/1;transition:transform .3s var(--spring),opacity .16s}
.kc-go>span>svg:last-child,.kc-go[data-stops]>span>svg:first-child{opacity:0;transform:scale(.3) rotate(90deg)}
.kc-go[data-stops]>span>svg:first-child{transform:translateY(-10px) scale(.5)}
.kc-go[data-stops]>span>svg:last-child{opacity:1;transform:none}
.kc-field[data-choices]{flex-wrap:wrap}
.kc-field[data-choices] textarea{order:-1;flex:1 0 100%;padding:.9375rem 1.25rem .125rem}
.kc-choices{position:relative;flex:1;min-width:0;align-self:center;padding-left:.5rem}
.kc-attach+textarea+.kc-choices{padding-left:0}
.kc-choice{display:inline-flex;align-items:center;max-width:100%;min-height:2.75rem;padding:0 .75rem;border-radius:1.375rem;color:var(--muted);font-size:var(--fact);transition:color .16s}
.kc-choice:hover,.kc-choice[aria-expanded=true]{color:var(--text)}
.kc-choices .kc-menu{bottom:calc(100% + .375rem);left:0;min-width:0;width:min(17rem,100vw - 48px);max-height:min(26rem,60vh);overflow-y:auto;transform-origin:0 100%;backdrop-filter:none}
.kc-choices .kc-menu>div>.kc-fact:first-child{padding:.625rem .875rem .25rem}
.kc-choices .kc-menu button{display:flex;align-items:center;justify-content:space-between;gap:.75rem;padding-block:.375rem}
.kc-choices .kc-menu small{display:block}
.kc-choices .kc-menu svg{flex:none;opacity:0}
.kc-choices .kc-menu [aria-checked=true] svg{opacity:1;color:var(--accent)}
.kc-later{padding:.625rem .875rem;margin-top:.375rem;border-top:1px solid var(--line)}
.kc-note{pointer-events:auto;text-align:center;padding:0 1rem .625rem}
.kc-new{position:absolute;left:50%;bottom:calc(100% - 1.75rem);pointer-events:auto;min-height:2.75rem;display:inline-flex;align-items:center;gap:.5rem;padding:0 1rem 0 .875rem;border-radius:1.375rem;font-size:var(--fact);
  background:var(--glass);backdrop-filter:blur(28px) saturate(1.6);-webkit-backdrop-filter:blur(28px) saturate(1.6);box-shadow:inset 0 0 0 .5px color-mix(in srgb,var(--text) 14%,transparent),0 8px 24px -12px rgba(5,8,16,.4);
  transform:translateX(-50%);transition:transform .28s cubic-bezier(.22,1,.36,1),opacity .18s,visibility 0s}
.kc-new[data-off]{transform:translateX(-50%) translateY(12px) scale(.9);opacity:0;visibility:hidden;transition-delay:0s,0s,.28s}
.kc-new>i{display:grid;transition:transform .28s var(--spring),opacity .16s}
.kc-new[data-off]>i{transform:translateY(14px) scaleY(.4);opacity:0}
.kc-new[data-bare]{padding:0;width:2.75rem;justify-content:center}
.kc-menu{position:absolute;z-index:3;min-width:11rem;padding:.375rem;border-radius:1.125rem;background:var(--raised);box-shadow:0 16px 48px -12px rgba(5,8,16,.5),inset 0 0 0 .5px color-mix(in srgb,var(--text) 14%,transparent);animation:kc-menu .2s cubic-bezier(.22,1,.36,1) both}
@keyframes kc-menu{from{opacity:0;transform:scale(.94)}}
.kc-menu button{display:block;width:100%;min-height:2.75rem;padding:0 .875rem;border-radius:.75rem}
.kc-menu button:hover,.kc-menu button:focus-visible{background:var(--surface);outline:none}
.kc-said{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%)}
@media (prefers-reduced-motion:reduce){.kc *,.kc *::before,.kc *::after{animation-delay:0s!important;animation-name:none!important;transition-property:opacity,visibility!important}
  .kc-in,.kc-w,.kc-roll-in,.kc-menu,.kc-card[data-fresh],.kc-moonrise,.kc-aurora{animation-name:kc-w!important}.kc-roll-out{display:none}}
@media (prefers-reduced-transparency:reduce){.kc .kc-field,.kc .kc-new{background:var(--raised);backdrop-filter:none}}
`;
