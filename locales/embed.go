package locales

import "embed"

// FS embeds all localized UI translation JSON files.
//
//go:embed *.json
var FS embed.FS
