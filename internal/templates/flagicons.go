package templates

import (
	"html/template"
	"strings"
)

// Flag icons: flat, full-colour line art with a dark outline (the Parezraw
// icon style), drawn on a 24×24 grid as inline SVG so they stay crisp at
// ~20px, need no extra requests, and scale for any screen. Severity is NOT
// encoded in the icon colours; the surrounding chip (background, border and
// 1–3 pips) carries the level. These are fixed constants, never user input,
// which is why returning template.HTML is safe.

const (
	icOutline = "#1e293b"
	icRed     = "#ef4444"
	icBlue    = "#3b82f6"
	icGold    = "#facc15"
)

// o expands the shared outline attributes inside icon markup.
var o = strings.NewReplacer("{o}", `stroke="`+icOutline+`" stroke-width="1.4" stroke-linejoin="round" stroke-linecap="round"`)

// slash is the red "not present / not allowed" bar used by crossed-out icons.
const slash = `<path d="M4.5 20.5 20.5 4.5" stroke="#fff" stroke-width="3.6" stroke-linecap="round"/><path d="M4.5 20.5 20.5 4.5" stroke="` + icRed + `" stroke-width="2" stroke-linecap="round"/>`

var flagIconPaths = map[string]string{
	// Creedal: open book with "!" (content against belief). Deliberately not a
	// religious symbol, so the warning never reads as "this faith = bad".
	"blasphemy": `<path d="M2.5 7v12.3c3.6-.4 6.6.2 9.5 1.8 2.9-1.6 5.9-2.2 9.5-1.8V7" fill="` + icBlue + `" {o}/>` +
		`<path d="M4 5.2c3.1-.3 5.7.4 8 2V19c-2.3-1.5-4.9-2-8-1.8Z" fill="#fdf8ec" {o}/>` +
		`<path d="M20 5.2c-3.1-.3-5.7.4-8 2V19c2.3-1.5 4.9-2 8-1.8Z" fill="#fdf8ec" {o}/>` +
		`<path d="M16 9v3.6" stroke="` + icRed + `" stroke-width="2.2" stroke-linecap="round"/><circle cx="16" cy="15.2" r="1.15" fill="` + icRed + `"/>`,

	"magic": `<g transform="rotate(-45 12 12)"><rect x="2.5" y="10.4" width="15" height="3.2" rx="1.6" fill="#475569" {o}/>` +
		`<rect x="15" y="10.4" width="5" height="3.2" rx="1.6" fill="` + icGold + `" {o}/></g>` +
		`<path d="M6.5 3l.9 1.9 1.9.9-1.9.9-.9 1.9-.9-1.9-1.9-.9 1.9-.9Z" fill="#fbbf24" stroke="#d97706" stroke-width=".6" stroke-linejoin="round"/>` +
		`<path d="M18.5 13.5l.7 1.4 1.4.7-1.4.7-.7 1.4-.7-1.4-1.4-.7 1.4-.7Z" fill="#fbbf24" stroke="#d97706" stroke-width=".6" stroke-linejoin="round"/>` +
		`<path d="M3.6 10.6h2M4.6 9.6v2" stroke="#f59e0b" stroke-width="1.2" stroke-linecap="round"/>`,

	// Moral
	"sex": `<path d="M3 5.5V20M21 15v5" stroke="#92400e" stroke-width="2.2" stroke-linecap="round"/>` +
		`<rect x="3" y="14" width="18" height="3.2" rx=".8" fill="#93c5fd" {o}/>` +
		`<rect x="4.6" y="10.2" width="4.6" height="3.8" rx="1.6" fill="#f8fafc" {o}/>` +
		`<path d="M9.6 14v-2.6A2.6 2.6 0 0 1 12.2 8.8h5.3A3.5 3.5 0 0 1 21 12.3V14Z" fill="` + icBlue + `" {o}/>`,

	"nudity": `<path d="M9 4 4.3 6.6l1.8 3.7 2-1V20h7.8V9.3l2 1 1.8-3.7L15 4c-.6 1.4-1.6 2.1-3 2.1S9.6 5.4 9 4Z" fill="#dbeafe" {o}/>` + slash,

	"lgbt": `<path d="M3.6 17.5a8.4 8.4 0 0 1 16.8 0" fill="none" stroke="` + icRed + `" stroke-width="2"/>` +
		`<path d="M5.6 17.5a6.4 6.4 0 0 1 12.8 0" fill="none" stroke="#f59e0b" stroke-width="2"/>` +
		`<path d="M7.6 17.5a4.4 4.4 0 0 1 8.8 0" fill="none" stroke="#22c55e" stroke-width="2"/>` +
		`<path d="M9.6 17.5a2.4 2.4 0 0 1 4.8 0" fill="none" stroke="` + icBlue + `" stroke-width="2"/>` +
		`<path d="M1.8 18.4a1.7 1.7 0 0 1 1.9-2 2 2 0 0 1 3.7.3 1.4 1.4 0 0 1 .6 2.6H2.9a1.2 1.2 0 0 1-1.1-.9Z" fill="#fff" {o}/>` +
		`<path d="M16 18.4a1.7 1.7 0 0 1 1.9-2 2 2 0 0 1 3.7.3 1.4 1.4 0 0 1 .6 2.6h-5.1a1.2 1.2 0 0 1-1.1-.9Z" fill="#fff" {o}/>`,

	"shocking": `<path d="M12 2.8s6.2 6.8 6.2 11.6a6.2 6.2 0 0 1-12.4 0C5.8 9.6 12 2.8 12 2.8Z" fill="` + icRed + `" {o}/>` +
		`<path d="M9.1 13.4a3.2 3.2 0 0 0 1.4 3" stroke="#fff" stroke-width="1.3" stroke-linecap="round" opacity=".85"/>`,

	"substances": `<path d="M7.4 3h9.2l-.5 5.9a4.1 4.1 0 0 1-8.2 0Z" fill="#eff6ff"/>` +
		`<path d="M7.8 7.4h8.4l-.1 1.5a4.1 4.1 0 0 1-8.2 0Z" fill="#dc2626"/>` +
		`<path d="M7.4 3h9.2l-.5 5.9a4.1 4.1 0 0 1-8.2 0Z" fill="none" {o}/>` +
		`<path d="M12 13v6.8M8.6 20.2h6.8" fill="none" {o}/>`,

	"temptation": `<path d="M12 20.2s-7.6-4.6-7.6-10.4A4.2 4.2 0 0 1 12 7.3a4.2 4.2 0 0 1 7.6 2.5c0 5.8-7.6 10.4-7.6 10.4Z" fill="` + icRed + `" {o}/>` +
		`<path d="M7.4 9.4a1.9 1.9 0 0 1 1.5-1.2" stroke="#fff" stroke-width="1.2" stroke-linecap="round" opacity=".85"/>`,

	// Games
	"addiction": `<path d="M20.6 12.4a8.6 8.6 0 1 1-2.6-6.2" fill="none" stroke="` + icBlue + `" stroke-width="2.2" stroke-linecap="round"/>` +
		`<path d="M18.4 2.6l-.3 3.9-3.8-.4" fill="none" stroke="` + icBlue + `" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/>` +
		`<circle cx="12" cy="12.4" r="5.8" fill="#eff6ff" {o}/>` +
		`<path d="M12 9v3.6l2.4 1.6" fill="none" {o}/>`,

	"pay_to_win": `<circle cx="12" cy="12" r="8.8" fill="` + icGold + `" {o}/>` +
		`<circle cx="12" cy="12" r="6.6" fill="none" stroke="#ca8a04" stroke-width="1.1"/>` +
		`<path d="M14.3 9.6c-.4-.8-1.3-1.3-2.3-1.3-1.3 0-2.2.7-2.2 1.7s.8 1.4 2.2 1.7c1.4.3 2.3.8 2.3 1.9s-1 1.8-2.3 1.8c-1.1 0-2-.5-2.5-1.4M12 7v1.3M12 15.4v1.4" fill="none" {o}/>`,

	"gambling_mtx": `<path d="M12 3.3 20.2 7.4 12 11.5 3.8 7.4Z" fill="#fff" {o}/>` +
		`<path d="M3.8 7.4v8.9l8.2 4.3v-9.1Z" fill="#f1f5f9" {o}/>` +
		`<path d="M20.2 7.4v8.9L12 20.6v-9.1Z" fill="#e2e8f0" {o}/>` +
		`<g fill="` + icOutline + `"><ellipse cx="12" cy="7.4" rx="1.1" ry=".7"/><circle cx="6.4" cy="11" r=".9"/><circle cx="9.4" cy="16" r=".9"/>` +
		`<circle cx="14.6" cy="16" r=".9"/><circle cx="17.6" cy="11" r=".9"/><circle cx="16.1" cy="13.5" r=".9"/></g>`,

	// Exceptions (positive)
	"no_music": `<path d="M9 17V6.2l10-2V15" fill="none" {o}/>` +
		`<path d="M9 6.2l10-2v2.6L9 8.8Z" fill="` + icBlue + `" {o}/>` +
		`<circle cx="6.6" cy="17" r="2.4" fill="` + icBlue + `" {o}/><circle cx="16.6" cy="15" r="2.4" fill="` + icBlue + `" {o}/>` + slash,

	"no_profanity": `<path d="M4.2 5.2h15.6a1.7 1.7 0 0 1 1.7 1.7v8a1.7 1.7 0 0 1-1.7 1.7H10l-4.6 3.6v-3.6H4.2a1.7 1.7 0 0 1-1.7-1.7v-8a1.7 1.7 0 0 1 1.7-1.7Z" fill="#e0ecff" {o}/>` +
		`<g fill="#334155"><circle cx="8" cy="10.9" r="1.15"/><circle cx="12" cy="10.9" r="1.15"/><circle cx="16" cy="10.9" r="1.15"/></g>` + slash,

	"no_romance": `<path d="M12 20.2s-7.6-4.6-7.6-10.4A4.2 4.2 0 0 1 12 7.3a4.2 4.2 0 0 1 7.6 2.5c0 5.8-7.6 10.4-7.6 10.4Z" fill="#f87171" {o}/>` + slash,
}

// defaultFlagIcon is used for flags added later in the admin without an icon.
var defaultFlagIcon = `<circle cx="12" cy="12" r="8.8" fill="#fde68a" {o}/><path d="M12 7.6v5.4" stroke="` + icOutline + `" stroke-width="2.2" stroke-linecap="round"/><circle cx="12" cy="16.3" r="1.2" fill="` + icOutline + `"/>`

// FlagIcon returns the inline SVG for a guide flag key (decorative; the
// surrounding element carries the accessible label).
func FlagIcon(key string) template.HTML {
	inner, ok := flagIconPaths[key]
	if !ok {
		inner = defaultFlagIcon
	}
	return template.HTML(`<svg class="flag-svg" viewBox="0 0 24 24" fill="none" aria-hidden="true" focusable="false">` + o.Replace(inner) + `</svg>`)
}
