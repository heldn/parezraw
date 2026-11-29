package static

import "embed"

// FS holds embedded CSS, JavaScript, and image static assets served under /static/.
//
//go:embed css js img
var FS embed.FS
