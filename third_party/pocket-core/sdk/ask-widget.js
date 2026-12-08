// Shared Ask panel. Shadow DOM keeps host application styles and layout intact.
// Apps open it from their own header button (pocket-ask event); the old floating
// launcher pill is never shown, so it cannot cover full-screen views.
// Pocket Hub (the native app that shows Pocket apps) puts window.pocketHub in an
// app's page. Every Pocket app gets the hub's two shortcuts from the shared
// conventions here, and one call to say what needs the person:
//   pocketApp.report({ count, status, items, open })  - Activity, the badge (no-op outside the hub)
//   pocketApp.handle({ navigate, toggleSidebar })      - the app's own ways, when the defaults don't fit
//   pocketApp.onEvent(fn) → unsubscribe                 - the web Hub says one of this app's events happened:
//                                                         a cue to refresh from your own API, never data
//   pocketApp.pick({ accept, multiple }) → Promise       - Core's "Attach from Pocket" picker (docs/attach.md)
if (!window.pocketApp) {
 const hub = window.pocketHub;
 const sidebarButton = () => [...document.querySelectorAll('[aria-label="Hide the sidebar"],[aria-label="Show the sidebar"]')].find(b => b.getClientRects().length);
 const defaults = {
  // A link from another app: the router (React Router, like every Pocket app) follows a history entry
  // written its way; false when the page didn't take it (the hub then loads the page).
  navigate: async url => {
   const u = new URL(url, location.href);
   if (u.origin !== location.origin) return false;
   const to = u.pathname + u.search + u.hash;
   if (location.pathname + location.search + location.hash === to) return true;
   const st = history.state || {};
   const next = { usr: null, key: Math.random().toString(36).slice(2, 10), idx: (typeof st.idx === 'number' ? st.idx : 0) + 1 };
   history.pushState(next, '', to);
   dispatchEvent(new PopStateEvent('popstate', { state: next }));
   await new Promise(r => setTimeout(r, 120));
   const main = document.getElementById('root') || document.body;
   return location.pathname + location.search === u.pathname + u.search && main.childElementCount > 0 && document.body.innerText.trim().length > 0;
  },
  // The "Hide the sidebar" / "Show the sidebar" button every Pocket app has.
  toggleSidebar: () => { const b = sidebarButton(); if (!b) return false; b.click(); return true },
 };
 let own = {};
 // The web Hub shows apps in frames and talks with postMessage (Hub docs/widgets.md "Live events").
 const framed = !hub && window.parent !== window;
 const listeners = new Set();
 if (framed) addEventListener('message', e => {
  if (e.source !== window.parent || e.data?.type !== 'pocket-hub:event' || !e.data.event) return;
  const ev = e.data.event;
  const safe = Object.freeze({ id: ev.id, topic: String(ev.topic || ''), subject: String(ev.subject || ''), created_at: String(ev.created_at || '') });
  for (const fn of listeners) { try { fn(safe) } catch {} }
 });
 const register = () => hub?.handle?.({ navigate: u => (own.navigate || defaults.navigate)(u), toggleSidebar: () => (own.toggleSidebar || defaults.toggleSidebar)() });
 register();
 let picking = null;
 function pickFromPocket(o) {
  if (picking) return picking;
  const core = new URL(config.core);
  const dark = document.documentElement.dataset.theme === 'dark' || document.documentElement.classList.contains('dark');
  const wrap = document.createElement('div');
  wrap.setAttribute('role', 'dialog');
  wrap.setAttribute('aria-label', 'Attach from Pocket');
  wrap.style.cssText = 'position:fixed;inset:0;z-index:2147483001;background:#0006;display:flex;align-items:center;justify-content:center';
  const frame = document.createElement('iframe');
  frame.title = 'Attach from Pocket';
  frame.referrerPolicy = 'no-referrer';
  const small = matchMedia('(max-width:650px)').matches;
  frame.style.cssText = small ? 'position:fixed;left:0;right:0;bottom:0;width:100vw;height:min(88dvh,820px);border:0;border-radius:18px 18px 0 0;background:#fff'
                              : 'width:min(560px,calc(100vw - 32px));height:min(640px,calc(100dvh - 48px));border:0;border-radius:18px;box-shadow:0 12px 64px #0005;background:#fff';
  const accept = Array.isArray(o.accept) ? o.accept.map(String).slice(0, 20) : [];
  frame.src = core.origin + core.pathname.replace(/\/$/, '') + '/pick#' + encodeURIComponent(JSON.stringify({ app: config.app, origin: location.origin, accept, multiple: !!o.multiple, title: o.title ? String(o.title) : '', dark }));
  wrap.append(frame);
  const before = document.activeElement;
  picking = new Promise(resolve => {
   const done = items => {
    removeEventListener('message', onMsg);
    removeEventListener('keydown', onKey, true);
    wrap.remove();
    picking = null;
    try { before?.focus?.() } catch {}
    resolve(items);
   };
   const onMsg = e => {
    if (e.origin !== core.origin || e.source !== frame.contentWindow) return;
    if (e.data?.type === 'pocket-pick-close') done([]);
    if (e.data?.type === 'pocket-pick' && Array.isArray(e.data.items)) done(e.data.items.slice(0, 50).filter(i => i && typeof i.uri === 'string' && i.uri.startsWith('pocket://')).map(i => Object.freeze({
     uri: i.uri, app: String(i.app || ''), app_name: String(i.app_name || ''), kind: String(i.kind || ''), id: String(i.id || ''),
     title: String(i.title || ''), mime: String(i.mime || ''), size: Number(i.size) || 0, url: /^https?:\/\//.test(i.url || '') ? i.url : '' })));
   };
   const onKey = e => { if (e.key === 'Escape') { e.stopPropagation(); done([]) } };
   wrap.addEventListener('click', e => { if (e.target === wrap) done([]) });
   addEventListener('message', onMsg);
   addEventListener('keydown', onKey, true);
  });
  document.body.append(wrap);
  frame.focus();
  return picking;
 }
 window.pocketApp = Object.freeze({
  inHub: !!hub,
  handle(h) { own = h && typeof h === 'object' ? h : {}; register() },
  // count: the badge (also an installed web app's); status: what's busy ("2 working");
  // items: [{ id, title, detail, state: 'needs-you'|'working'|'failed'|'unread'|'done'|'info', url, at }];
  // open(id): show that item without a reload.
  report({ count, status, items, open } = {}) {
   if (count !== undefined) {
    const n = Number(count) || 0;
    try { n ? navigator.setAppBadge?.(n) : navigator.clearAppBadge?.() } catch {}
    // a number only: the web Hub checks the sender (its tab's frame and the app's origin)
    if (framed) try { window.parent.postMessage({ type: 'pocket-app:report', count: n }, '*') } catch {}
   }
   if (!hub) return;
   if (status !== undefined) hub.setStatus?.(status || null);
   if (items !== undefined) hub.setItems?.(Array.isArray(items) ? items : [], typeof open === 'function' ? open : undefined);
  },
  onEvent(fn) {
   if (typeof fn !== 'function') return () => {};
   listeners.add(fn);
   return () => listeners.delete(fn);
  },
  // "Attach from Pocket": Core's picker over the page. Resolves to the picked files
  // ([{ uri, app, app_name, kind, id, title, mime, size, url }]) or [] when closed.
  // accept: ['image/*', 'application/pdf']; multiple: several at once; title: the heading.
  pick({ accept, multiple, title } = {}) { return pickFromPocket({ accept, multiple, title }) },
 });
 window.dispatchEvent(new Event('pocket-app-ready'));
}
// "A new version is out": Core tells admins (only them: only they can update apps) when
// this app has a newer release. A small card bottom-left links to the app's page in Core,
// where Update moves it (backup first, rollback if it doesn't start). "Later" hides it for
// that version for 3 days. Apps that show their version can listen for pocket-update-available
// (detail: { name, current, latest, can_update, note, url }) or read window.pocketUpdate.
if (!window.__pocketUpdateLoaded && config.core) {
 window.__pocketUpdateLoaded = true;
 const CACHE = 'pocket-update-notice', LATER = 'pocket-update-later', EVERY = 3600e3, SNOOZE = 3 * 86400e3;
 const store = (k, v) => { try { v === undefined ? localStorage.removeItem(k) : localStorage.setItem(k, JSON.stringify(v)) } catch {} };
 const load = k => { try { return JSON.parse(localStorage.getItem(k) || 'null') } catch { return null } };
 let card = null;
 const hideCard = () => { card?.remove(); card = null };
 const showCard = u => {
  const later = load(LATER);
  if (later && later.v === u.latest && Date.now() - later.at < SNOOZE) return;
  if (card) return;
  card = document.createElement('pocket-update-notice');
  const r = card.attachShadow({ mode: 'open' });
  const dark = document.documentElement.dataset.theme === 'dark' || document.documentElement.classList.contains('dark');
  const esc = t => String(t).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]);
  r.innerHTML = `<style>:host{position:fixed;left:16px;bottom:16px;z-index:2147482999;font:13px/1.4 system-ui,sans-serif}*{box-sizing:border-box}
.c{display:flex;gap:10px;align-items:flex-start;max-width:min(360px,calc(100vw - 32px));padding:12px 12px 12px 14px;border-radius:14px;border:1px solid ${dark ? '#ffffff22' : '#0000001a'};background:${dark ? '#1f2522' : '#fff'};color:${dark ? '#e8ece9' : '#1d2420'};box-shadow:0 8px 32px #0003;animation:in .25s ease-out}
@keyframes in{from{opacity:0;transform:translateY(8px)}}@media(prefers-reduced-motion:reduce){.c{animation:none}}
.i{flex:none;width:28px;height:28px;border-radius:50%;display:grid;place-items:center;background:${dark ? '#2e6b52' : '#e3f1ea'};color:${dark ? '#d7f5e6' : '#1e6b4a'}}
.t{flex:1;min-width:0}b{display:block;font-weight:600}.m{opacity:.75}.a{display:flex;gap:8px;margin-top:8px}
a,button{font:inherit;cursor:pointer;border-radius:8px;padding:5px 11px;border:1px solid transparent;text-decoration:none}
a{background:${dark ? '#3c9a73' : '#1e6b4a'};color:#fff}button{background:none;color:inherit;border-color:${dark ? '#ffffff2a' : '#00000022'}}
a:focus-visible,button:focus-visible{outline:2px solid #3c9a73;outline-offset:2px}
@media(max-width:650px){:host{left:12px;right:12px;bottom:calc(76px + env(safe-area-inset-bottom))}.c{max-width:none}}</style>
<div class="c" role="status"><span class="i" aria-hidden="true"><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 19V5M5 12l7-7 7 7"/></svg></span>
<div class="t"><b>${esc(u.name)} ${esc(u.latest)} is available</b><span class="m">You have ${esc(u.current)}.${u.can_update ? '' : ' ' + esc(/by hand/i.test(u.note) ? u.note.charAt(0).toUpperCase() + u.note.slice(1) : 'Update it by hand' + (u.note ? ': ' + u.note : '')) + '.'}</span>
<div class="a"><a href="${esc(u.url)}" target="_blank" rel="noopener">${u.can_update ? 'Update' : 'Details'}</a><button type="button">Later</button></div></div></div>`;
  r.querySelector('a').addEventListener('click', () => { store(LATER, { v: u.latest, at: Date.now() - SNOOZE + 600e3 }); hideCard(); store(CACHE) });
  r.querySelector('button').addEventListener('click', () => { store(LATER, { v: u.latest, at: Date.now() }); hideCard() });
  document.body.append(card);
 };
 const apply = d => {
  const u = d && d.shown && d.update ? Object.freeze({ name: String(d.update.name || ''), current: String(d.update.current || ''), latest: String(d.update.latest || ''),
   can_update: !!d.update.can_update, note: String(d.update.note || ''), url: config.core + (String(d.path || '').startsWith('/') ? d.path : '/apps/' + config.app) }) : null;
  window.pocketUpdate = u;
  window.dispatchEvent(new CustomEvent('pocket-update-available', { detail: u }));
  u ? showCard(u) : hideCard();
 };
 const check = force => {
  const c = load(CACHE);
  if (!force && c && Date.now() - c.at < EVERY) { apply(c.d); return }
  fetch(config.core + '/api/v1/update-notice/' + encodeURIComponent(config.app), { credentials: 'include', cache: 'no-store' })
   .then(r => r.ok ? r.json() : null).then(d => { if (!d) return; store(CACHE, { at: Date.now(), d }); apply(d) }).catch(() => {});
 };
 const start = () => check(false);
 document.body ? start() : addEventListener('DOMContentLoaded', start);
 document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') check(false) });
 window.addEventListener('pocket-update-refresh', () => check(true));
}
if (window.__pocketAskLoaded || document.querySelector('pocket-ask-launcher')) return;
window.__pocketAskLoaded = true;
const host = document.createElement('pocket-ask-launcher');
const root = host.attachShadow({mode:'open'});
const style = document.createElement('style');
style.textContent = `:host{position:fixed;right:20px;bottom:24px;z-index:2147483000;font:14px system-ui;color:#202821}*{box-sizing:border-box}[hidden]{display:none!important}button{font:inherit;cursor:pointer;border:0;color:inherit;background:none}button:focus-visible{outline:3px solid #72af91;outline-offset:3px}.launch{display:none;align-items:center;background:#183e31;color:#fff;border:1px solid #ffffff35;border-radius:30px;box-shadow:0 4px 20px #0002}.launch button{min-height:44px;padding:0 17px}.launch .pick{border-left:1px solid #ffffff35;padding:0 13px}svg{vertical-align:middle}.panel{position:fixed;right:18px;top:20px;bottom:20px;width:min(460px,calc(100vw - 28px));background:#fff;border:1px solid #84968a55;border-radius:20px;box-shadow:0 12px 64px #0004;overflow:hidden}.panel[hidden]{display:none}.panel iframe{width:100%;height:100%;border:0}.close{position:absolute;right:12px;top:12px;width:36px;height:36px;border-radius:50%;background:#e9eee9;color:#253d30;display:grid;place-items:center;padding:0}.hint{position:fixed;top:16px;left:50%;transform:translateX(-50%);background:#183e31;color:white;padding:12px 18px;border-radius:12px;box-shadow:0 4px 24px #0003;width:max-content;max-width:90vw}.hint[hidden]{display:none}@media(max-width:650px){:host{right:14px;bottom:calc(80px + env(safe-area-inset-bottom))}.panel{top:auto;bottom:0;right:0;width:100vw;height:min(85dvh,850px);border-radius:20px 20px 0 0}.launch button{min-height:42px}}`;
root.append(style);
const launch = document.createElement('div'); launch.className='launch';
launch.innerHTML='<button class="open" type="button" aria-label="Ask AI about this page"><svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" aria-hidden="true"><path d="m12 3 2.5 6.5L21 12l-6.5 2.5L12 21l-2.5-6.5L3 12l6.5-2.5Z"/></svg> Ask</button><button class="pick" type="button" aria-label="Choose an item to ask about" title="Choose an item to ask about">⌖</button>';
const panel=document.createElement('section');panel.className='panel';panel.hidden=true;panel.setAttribute('role','dialog');panel.setAttribute('aria-label','Pocket Ask');
const close=document.createElement('button');close.className='close';close.type='button';close.innerHTML='<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6 6 18"/></svg>';close.setAttribute('aria-label','Close Pocket Ask');
const hint=document.createElement('button');hint.className='hint';hint.hidden=true;hint.type='button';hint.textContent='Choose an item on the page · Esc to cancel';
root.append(launch,panel,hint);
// The person can hide Ask (the header button and the ⌖ target) in Core → Settings → Profile.
// Without the launcher element every app's Ask buttons stay away (they look for it on
// pocket-ask-available). Shown by default; the last answer is kept per app so a hidden
// button doesn't flash in while Core is asked again.
const HIDDEN_KEY='pocket-ask-hidden';
let askHidden=false;try{askHidden=localStorage.getItem(HIDDEN_KEY)==='1'}catch{}
if(!askHidden)document.body.append(host);
function setShown(shown){
 askHidden=!shown;try{shown?localStorage.removeItem(HIDDEN_KEY):localStorage.setItem(HIDDEN_KEY,'1')}catch{}
 if(shown===host.isConnected)return;
 if(shown)document.body.append(host);
 else{if(picking)pick(false);if(panelOpen){panelMotion?.cancel();panelMotion=null;panelOpen=false;panel.hidden=true;host.removeAttribute('open')}host.remove()}
 window.dispatchEvent(new Event('pocket-ask-available'));
}
let checkedAt=0;
function checkShown(force){
 if(!force&&Date.now()-checkedAt<30000)return;checkedAt=Date.now();
 fetch(config.core+'/api/v1/ask/button',{credentials:'include',cache:'no-store'}).then(r=>r.ok?r.json():null).then(d=>{if(d&&typeof d.shown==='boolean')setShown(d.shown)}).catch(()=>{});
}
checkShown(true);
// Changed in another tab or app: look again when the person comes back (at most every 30 s).
document.addEventListener('visibilitychange',()=>{if(document.visibilityState==='visible')checkShown()});
window.addEventListener('pocket-ask-refresh',()=>checkShown(true));
let frame, source, prompt, picking=false, lastFocus, panelMotion, panelOpen=false;
const reducedMotion=window.matchMedia('(prefers-reduced-motion:reduce)');
const coreOrigin=new URL(config.core).origin;
function pageContext(node) {
 const selected=window.getSelection()?.toString().trim()||'';
 const dialog=[...document.querySelectorAll('[role="dialog"], dialog[open], .drawer')].filter(e=>e.getClientRects().length).at(-1);
 const item=node?.closest('tr, [role="row"], article, [data-pocket-ask], [data-id], .card, li')||node||dialog;
 const title=(item?.querySelector('h1,h2,h3,[data-title]')?.textContent||document.querySelector('main h1, h1, .page-title')?.textContent||document.title).trim();
 const link=item?.closest('a[href]')||item?.querySelector('a[href]');
 let itemURL=new URL(location.href);
 if(link){try{const u=new URL(link.href,location.href);if(u.origin===location.origin)itemURL=u}catch{}}
 // Fragments may identify an item. Strip credential-like query parameters.
 for(const key of [...itemURL.searchParams.keys()])if(/token|secret|password|code|key/i.test(key))itemURL.searchParams.delete(key);
 return {app:config.app,url:itemURL.href,title:title.slice(0,300),selection:(selected||(item?.innerText||'')).slice(0,12000)};
}
function sendContext(){if(frame?.contentWindow)frame.contentWindow.postMessage({type:'pocket-ask-context',source,prompt,navigate:true,dark:document.documentElement.dataset.theme==='dark'||document.documentElement.classList.contains('dark')},coreOrigin)}
function open(node,detail){
 if(askHidden)return;
 source=pageContext(node);prompt='';
 if(detail?.source){
  const input=detail.source;
  try{if(new URL(input.url,location.href).origin!==location.origin)return}catch{return}
  source={app:config.app,url:new URL(input.url,location.href).href,title:String(input.title||'Photo').slice(0,300),selection:String(input.selection||'').slice(0,12000)};
  if(config.app==='photos'&&typeof input.image?.data_url==='string'&&input.image.data_url.length<=2800000&&/^data:image\/(jpeg|png);base64,/.test(input.image.data_url))source.image={name:String(input.image.name||'photo.jpg').slice(0,240),data_url:input.image.data_url};
  prompt=String(detail.prompt||'').slice(0,30000);
  // An explicit photo action starts a fresh draft. Prior threads stay in history.
  if(frame){frame.remove();frame=null;panel.replaceChildren()}
 }
 if(!panelOpen)lastFocus=root.activeElement||document.activeElement;
 showPanel(true);
 if(!frame){frame=document.createElement('iframe');frame.title='Ask about your Pocket applications';frame.referrerPolicy='no-referrer';frame.src=config.core+'/ask#'+encodeURIComponent(JSON.stringify({app:config.app,origin:location.origin}));frame.addEventListener('load',sendContext);panel.append(frame,close)}else sendContext();
 close.focus();
}
// Keep the iframe mounted through dismissal so drafts and conversations survive.
// Reversing an in-flight animation starts at its current visual position.
function showPanel(show){
 const wasHidden=panel.hidden;
 const current=getComputedStyle(panel);
 const start={opacity:current.opacity,transform:current.transform};
 panelMotion?.cancel();panelMotion=null;panelOpen=show;
 const offset=matchMedia('(max-width:650px)').matches?'translateY(32px)':'translate(20px,8px) scale(.98)';
 const resting={opacity:'1',transform:'none'},dismissed={opacity:'0',transform:offset};
 panel.inert=!show;
 if(show){panel.hidden=false;launch.hidden=true;host.setAttribute('open','')}
 const finish=()=>{
  if(!show){panel.hidden=true;host.removeAttribute('open');launch.hidden=picking;lastFocus?.focus?.()}
  panelMotion=null;
 };
 if(reducedMotion.matches||!panel.animate){finish();return}
 const motion=panel.animate([wasHidden?dismissed:start,show?resting:dismissed],{
  duration:show?260:180,easing:show?'cubic-bezier(.22,1,.36,1)':'cubic-bezier(.4,0,1,1)'
 });
 panelMotion=motion;
 motion.onfinish=()=>{if(panelMotion===motion)finish()};
}
function hide(){if(!panelOpen)return;showPanel(false)}
reducedMotion.addEventListener('change',e=>{if(e.matches)panelMotion?.finish()});
function pick(on){if(on&&askHidden)return;picking=on;hint.hidden=!on;launch.hidden=on;document.documentElement.style.cursor=on?'crosshair':''}
launch.querySelector('.open').onclick=()=>open();launch.querySelector('.pick').onclick=()=>pick(true);close.onclick=hide;hint.onclick=()=>pick(false);
document.addEventListener('click',e=>{if(!picking||e.composedPath().includes(host))return;e.preventDefault();e.stopImmediatePropagation();pick(false);open(e.target)},true);
document.addEventListener('keydown',e=>{if(e.key==='Escape'){if(picking){e.stopPropagation();pick(false)}else if(!panel.hidden){e.stopPropagation();hide()}}});
window.addEventListener('message',e=>{if(e.origin!==coreOrigin||e.source!==frame?.contentWindow)return;if(e.data?.type==='pocket-ask-ready')sendContext();if(e.data?.type==='pocket-ask-close')hide();if(e.data?.type==='pocket-ask-navigate')navigate(e.data.url)});
// The app routes the link itself if it can (cancels the event); otherwise it loads in this window.
function navigate(url){let u;try{u=new URL(url,location.href)}catch{return}if(u.origin!==location.origin)return;if(dispatchEvent(new CustomEvent('pocket-ask-navigate',{detail:{url:u.href},cancelable:true})))location.assign(u.href)}
window.addEventListener('pocket-ask',e=>open(e.detail?.element,e.detail));
window.addEventListener('pocket-ask-pick',()=>pick(true));
// App integrations may dispatch pocket-ask with an item element; the picker also
// works on cards and rows that open drawers without changing the browser URL.

// Hub's active app supplies its own launcher. Preserve one visible entry point,
// and let a panel follow navigation without replacing an existing chat's source.
let lastLocation=location.href, navigationTimer;
function pageChanged(){
 // Native header buttons can replace the floating launcher without moving the
 // iframe or losing an ongoing Ask conversation.
 host.toggleAttribute('integrated',!!document.querySelector('[data-pocket-ask-trigger]'));
 if(config.app==='hub')host.style.display=location.pathname.startsWith('/app/')?'none':'';
 if(location.href===lastLocation)return;
 lastLocation=location.href;clearTimeout(navigationTimer);
 navigationTimer=setTimeout(()=>{if(frame&&panelOpen){source=pageContext();sendContext()}},150);
}
new MutationObserver(pageChanged).observe(document.querySelector('#root')||document.body,{childList:true,subtree:true});
window.addEventListener('popstate',pageChanged);pageChanged();

window.dispatchEvent(new Event('pocket-ask-available'));
