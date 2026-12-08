# Design Token and Visual Theme Contract

> Canonical specification for `web/static/tokens.css`, synchronized with the
> Stitch design package and the AKES UI engineering manifest.
> AKES runs on Go `html/template` + vanilla CSS without a Tailwind build step.
> The web UI, PWA and Tauri launcher share this one token layer.

---

## 1. Single source of truth

`web/static/tokens.css` is the only file allowed to contain raw palette values
and `@font-face` declarations. It is linked before `app.css` in
`web/templates/layout.html` and `web/templates/auth.html`, and mirrored to
`desktop/ui/tokens.css` by `scripts/sync-design-assets.sh` for the Tauri launcher.

`app.css` contains component rules only and consumes semantic variables.
The Tauri launcher maps its legacy local aliases (`--bg`, `--surface`, `--accent`,
…) onto the canonical tokens instead of declaring its own palette.

```css
:root,
[data-theme="light"] {
  color-scheme: light;
  --background: #f9f9fc;
  --surface-low: #f3f3f7;
  --card: #edeef1;
  --surface-high: #e8e8eb;
  --input-bg: #ffffff;

  --foreground: #1a1c1e;
  --muted-foreground: #41474e;
  --outline: #72787f;
  --border: #c1c7cf;

  --primary: #0f4669;
  --primary-foreground: #ffffff;
  --secondary: #506070;
  --secondary-foreground: #ffffff;

  --success: #15803d;
  --warning: #b45309;
  --destructive: #ba1a1a;
  --destructive-foreground: #ffffff;
}

[data-theme="dark"] {
  color-scheme: dark;
  --background: #111416;
  --surface-low: #1a1c1e;
  --card: #1e2022;
  --surface-high: #282a2d;
  --input-bg: #0c0e11;

  --foreground: #e2e2e5;
  --muted-foreground: #c1c7cf;
  --outline: #8b9198;
  --border: #41474e;

  --primary: #9ecbf5;
  --primary-foreground: #003351;
  --secondary: #b7c8da;
  --secondary-foreground: #223240;

  --success: #22c55e;
  --warning: #f0be75;
  --destructive: #ffb4ab;
  --destructive-foreground: #690005;
}
```

### Spatial shell aliases

The Stitch spatial exports use a second naming layer. It is mapped to the same
palette in `tokens.css`:

| Alias | Purpose |
|---|---|
| `--bg-canvas` | Center workspace surface |
| `--bg-rail` | Compact 52px unified navigation sidebar |
| `--bg-panel` | 252px expanded navigation sidebar and 352px inspector |
| `--bg-elevated` | Composer, popovers, cards |
| `--bg-hover`, `--bg-active`, `--bg-chip` | Interaction and metadata surfaces |
| `--border-subtle`, `--border-strong` | Hairlines and control outlines |
| `--text-primary`, `--text-secondary`, `--text-muted`, `--text-dim` | Text hierarchy |
| `--cta-bg`, `--cta-text`, `--cta-shadow` | High-contrast primary action |
| `--accent-blue*`, `--accent-emerald*`, `--accent-amber*` | Interactive + semantic accents |
| `--grid-dot`, `--grid-glow` | Faint workspace texture |
| `--composer-shadow` | Floating composer elevation |

### Layout tokens

```css
--rail-w: 52px;
--panel-w: 252px;
--inspector-w: 352px;
--header-h: 48px;
--reading-w: 768px;
```

Desktop uses one collapsible navigation sidebar (252px expanded, 52px compact)
with primary sections, recent chats, and account controls; the sidebar never
expands on hover. The workspace header + center scene and collapsible inspector
remain separate. Below `820px` the same sidebar becomes an off-canvas drawer,
with section links above the contextual list; the inspector becomes a bottom sheet.

### Shape, spacing and motion

- Radii: `6px`, `8px`, `12px`, `16px`, `24px`, `9999px`.
- Spacing: strict `4px` grid (`--gutter-xs` … `--gutter-xl`, `--section`).
- Motion: `--motion-state: 100ms`, `--motion-sidebar: 200ms`,
  `--motion-popover: 140ms`, `--ease-spatial: cubic-bezier(0.2, 0, 0, 1)`.
- `prefers-reduced-motion` zeroes the motion tokens.

## 2. Typography and offline fonts

- **Plus Jakarta Sans** — headings, page/session titles and navigation.
- **Instrument Sans** — body copy, forms and assistant prose.
- **JetBrains Mono** — code, paths, diffs, SHAs, metrics and mono chips.
- **Onest** — bundled local Cyrillic companion so Russian UI text never falls
  back to system fonts. It sits after Instrument Sans / Plus Jakarta Sans in the
  font stack.

All `.woff2` files live under `web/static/fonts/` (mirrored to
`desktop/ui/fonts/`) and are declared with `@font-face` + `font-display: swap`
inside the generated block in `tokens.css`. No Google Fonts or other CDN request
is made at runtime. The PWA service worker caches `tokens.css`, `app.css`,
`app.js` and caches font requests on first use; the Tauri launcher loads the same
relative font files.

`mkdir -p web/static/fonts && ./scripts/sync-design-assets.sh` regenerates the
font bundle, the `@font-face` block, and the `desktop/ui/` mirror.

## 3. UI Implementation Invariants

1. **Zero hardcoded colors** in component rules — only `tokens.css` may contain
   raw palette values. Components use semantic variables and `--*-soft`.
2. **No inline `style="..."`** in HTML templates — use reusable utility classes
   (`.stack-sm`, `.stack-md`, `.row-between`, `.text-sm`, `.mono`,
   `.tabular-nums`).
3. **No nested `.card` inside `.card`** — use `.panel-item` / `.panel-subitem`.
4. **Status vs. metadata:** status pills carry semantic color + dot; metadata
   chips use neutral `--bg-chip` and `--font-mono` with `tabular-nums`.
5. **No OS emojis as UI icons:** all icons come from the `<symbol>` sprite in
   `web/templates/icons.html`.
6. **Accessible controls:** every `<button>` has an explicit `type`, every
   icon-only button has `aria-label`, and every checkbox uses `.checkbox-row`.
7. **Single-row header:** project and model selectors live in
   `workspace_header`, never inside the composer. On mobile they render as a
   joined project · model control.
8. **Panel state:** `#akes-sidebar` uses `data-sidebar-collapsed`; the inspector
   uses `data-inspector-collapsed`. Both persist in `localStorage`
   (`akes_sidebar_collapsed`, `akes_inspector_collapsed`). The unified sidebar
   stays as a 52px icon rail when collapsed; it never opens on hover. The right
   inspector stays button-driven by an icon-only control at the end of the header.
9. **Navigation:** `.panel-mobile-nav` is the same primary navigation on desktop
   and mobile. Chats/Tasks tabs switch the list below it; project repositories
   are grouped into collapsible GitHub/Local sections. Settings and account
   controls stay at the bottom. Sidebar list rows use `.panel-row`; `.panel-item`
   remains reserved for content form cards.
