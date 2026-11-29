package templates

import "html/template"

// flagIconPaths holds the inner SVG markup (24×24 grid, stroke = currentColor)
// for each guide flag key. Colour comes from the surrounding level class, so the
// same icon reads green/yellow/orange/red by severity. These are fixed
// constants, never user input, which is why returning template.HTML is safe.
var flagIconPaths = map[string]string{
	// Creedal
	// An open book with "!" (content against belief). Deliberately not a
	// religious symbol, so the warning never reads as "this faith = bad".
	"blasphemy": `<path d="M12 6.5C10.5 5 8 4.5 3.5 4.5v13c4.5 0 7 .5 8.5 2 1.5-1.5 4-2 8.5-2v-13c-4.5 0-7 .5-8.5 2Z"/><path d="M12 6.5V19.5"/><path d="M7.5 8.5v4.5M7.5 15.5v.1"/>`,
	"magic":     `<path d="m4 20 11-11"/><path d="m13 7 2 2"/><path d="M18 3v4M16 5h4"/><path d="M8 3v2M7 4h2"/><path d="M19 12v2M18 13h2"/>`,
	// Moral
	"sex":        `<path d="M3 18v-8M21 18v-5a3 3 0 0 0-3-3H9v8"/><path d="M3 15h18"/><circle cx="6" cy="10" r="1.6"/>`,
	"nudity":     `<path d="M9 3 4 6l2 4 2-1v12h8V9l2 1 2-4-5-3a3 3 0 0 1-6 0Z"/><path d="m4 20 16-16"/>`,
	"lgbt":       `<path d="M3 17a9 9 0 0 1 18 0"/><path d="M6.5 17a5.5 5.5 0 0 1 11 0"/><path d="M10 17a2 2 0 0 1 4 0"/>`,
	"shocking":   `<path d="M12 3s6 6.5 6 11a6 6 0 0 1-12 0c0-4.5 6-11 6-11Z"/><path d="M10 15a2 2 0 0 0 2 2"/>`,
	"substances": `<path d="M8 3h8l-1 7a3 3 0 0 1-6 0Z"/><path d="M12 13v7M8.5 20h7"/><path d="M9.2 6.5h5.6"/>`,
	"temptation": `<path d="M12 20s-7-4.4-7-10a4 4 0 0 1 7-2.6A4 4 0 0 1 19 10c0 5.6-7 10-7 10Z"/>`,
	// Games
	"addiction":    `<path d="M20 12a8 8 0 1 1-2.3-5.7"/><path d="M20 4v4h-4"/><path d="M12 8v4l3 2"/>`,
	"pay_to_win":   `<circle cx="12" cy="12" r="8.5"/><path d="M14.8 9.2c-.5-1-1.6-1.6-2.8-1.6-1.5 0-2.6.8-2.6 2s1 1.7 2.6 2.1c1.7.4 2.8 1 2.8 2.3s-1.2 2.2-2.8 2.2c-1.3 0-2.5-.6-3-1.7M12 6v1.6M12 16.4V18"/>`,
	"gambling_mtx": `<rect x="4" y="4" width="16" height="16" rx="3"/><circle cx="9" cy="9" r="1.1" fill="currentColor"/><circle cx="15" cy="15" r="1.1" fill="currentColor"/><circle cx="12" cy="12" r="1.1" fill="currentColor"/>`,
	// Exceptions (positive, rendered green)
	"no_music":     `<path d="M9 18V5l10-2v12"/><circle cx="6.5" cy="18" r="2.5"/><circle cx="16.5" cy="15" r="2.5"/><path d="m3 3 18 18"/>`,
	"no_profanity": `<path d="M4 5h16v11H9l-5 4Z"/><path d="m3 3 18 18"/>`,
	"no_romance":   `<path d="M12 20s-7-4.4-7-10a4 4 0 0 1 7-2.6A4 4 0 0 1 19 10c0 5.6-7 10-7 10Z"/><path d="m3 3 18 18"/>`,
}

// defaultFlagIcon is used for flags added later in the admin without an icon.
const defaultFlagIcon = `<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5v5.5M12 16.4v.1"/>`

// FlagIcon returns the inline SVG for a guide flag key (decorative; the
// surrounding element carries the accessible label).
func FlagIcon(key string) template.HTML {
	inner, ok := flagIconPaths[key]
	if !ok {
		inner = defaultFlagIcon
	}
	return template.HTML(`<svg class="flag-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">` + inner + `</svg>`)
}
