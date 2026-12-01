# Design Token and Visual Theme Contract (Theme Tokens Specification)

> Canonical CSS custom property contract for AKES (`web/static/app.css`), synchronized with `akes_ui_engineering_manifest.md` and `akes_design_system.md`.
> AKES runs on Go `html/template` + vanilla CSS without a Tailwind build step. All components bind colors, radii, and typography to these semantic tokens.

---

## 1. Semantic Token Contract (`web/static/app.css`)

```css
:root, [data-theme="light"] {
  color-scheme: light;
  --background: #F9F9FC;
  --surface-low: #F3F3F7;
  --card: #EDEEF1;
  --surface-high: #E8E8EB;
  --input-bg: #FFFFFF;

  --foreground: #1A1C1E;
  --muted-foreground: #41474E;
  --outline: #72787F;
  --border: #C1C7CF;

  --primary: #0F4669;
  --primary-foreground: #FFFFFF;
  --secondary: #506070;
  --secondary-foreground: #FFFFFF;

  --success: #15803D;
  --warning: #B45309;
  --destructive: #BA1A1A;
  --destructive-foreground: #FFFFFF;

  /* Derived soft tints — never hardcode rgba(59, 130, 246, ...) */
  --primary-soft: color-mix(in srgb, var(--primary) 12%, transparent);
  --success-soft: color-mix(in srgb, var(--success) 12%, transparent);
  --warning-soft: color-mix(in srgb, var(--warning) 12%, transparent);
  --destructive-soft: color-mix(in srgb, var(--destructive) 12%, transparent);

  --radius-sm: 6px;
  --radius: 8px;
  --radius-md: 12px;
  --radius-lg: 16px;
  --radius-full: 9999px;

  --font-display: "Wix Madefor Display", system-ui, -apple-system, sans-serif;
  --font-sans: "Instrument Sans", system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
  --font-mono: "Red Hat Mono", ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
}

.dark, [data-theme="dark"] {
  color-scheme: dark;
  --background: #111416;
  --surface-low: #1A1C1E;
  --card: #1E2022;
  --surface-high: #282A2D;
  --input-bg: #0C0E11;

  --foreground: #E2E2E5;
  --muted-foreground: #C1C7CF;
  --outline: #8B9198;
  --border: #41474E;

  --primary: #9ECBF5;
  --primary-foreground: #003351;
  --secondary: #B7C8DA;
  --secondary-foreground: #223240;

  --success: #22C55E;
  --warning: #F0BE75;
  --destructive: #FFB4AB;
  --destructive-foreground: #690005;
}
```

---

## 2. UI Implementation Invariants

1. **Zero hardcoded colors** in component rules — always use semantic variables and `--*-soft` (`color-mix()`).
2. **No inline `style="..."`** in HTML templates — use reusable utility classes (`.stack-sm`, `.stack-md`, `.row-between`, `.text-sm`, `.mono`, `.tabular-nums`).
3. **No nested `.card` inside `.card`** — use `.panel-item` / `.panel-subitem` for grouped sub-containers.
4. **Status vs. Metadata:** Status pills (`.status-pill`) carry semantic color + dot; metadata chips (`.meta-chip`) use neutral `--surface-low` background and `--font-mono` with `tabular-nums`.
5. **No OS emojis as UI icons:** All icons come from the `<symbol>` sprite in `web/templates/icons.html`.
6. **Accessible controls:** Every `<button>` has an explicit `type`, every icon-only button has `aria-label`, and every checkbox uses `.checkbox-row`.
