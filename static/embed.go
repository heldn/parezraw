package static

import "embed"

// FS holds embedded CSS and JavaScript static assets served under /static/.
//
//go:embed css js
var FS embed.FS
