package search

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Normalize converts multilingual titles and search queries into a canonical
// script-folded form for cross-keyboard matching across Kurdish (Sorani/Kurmanji),
// Arabic, Persian, Turkish, English, and Japanese (Kanji/Kana/Romaji).
// Punctuation and whitespace-only inputs normalize to "".
func Normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true // Prevents leading spaces.

	writeRune := func(r rune) {
		b.WriteRune(r)
		lastSpace = false
	}
	writeSpace := func() {
		if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}

	for _, r := range s {
		if isIgnoredMarkOrJoiner(r) {
			continue
		}

		if mapped, ok := foldArabicKurdishRune(r); ok {
			writeRune(mapped)
			continue
		}

		if r >= '\u0660' && r <= '\u0669' {
			writeRune('0' + (r - '\u0660'))
			continue
		}
		if r >= '\u06F0' && r <= '\u06F9' {
			writeRune('0' + (r - '\u06F0'))
			continue
		}

		if unicode.Is(unicode.Latin, r) {
			appendFoldedLatin(&b, r)
			lastSpace = false
			continue
		}

		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			writeRune(unicode.ToLower(r))
			continue
		}

		// Collapse punctuation, symbols, and whitespace into single spaces.
		writeSpace()
	}

	return strings.TrimRight(b.String(), " ")
}

// BuildBlob normalizes, deduplicates, and joins titles into a single search blob.
func BuildBlob(titles ...string) string {
	seen := make(map[string]struct{}, len(titles))
	parts := make([]string, 0, len(titles))
	for _, title := range titles {
		n := Normalize(title)
		if n == "" {
			continue
		}
		if _, exists := seen[n]; exists {
			continue
		}
		seen[n] = struct{}{}
		parts = append(parts, n)
	}
	return strings.Join(parts, " ")
}

func isIgnoredMarkOrJoiner(r rune) bool {
	switch {
	case r == '\u0640' || r == '\u0670' || r == '\u061C' || r == '\uFEFF':
		return true
	case r >= '\u064B' && r <= '\u065F': // Arabic harakat/tashkeel
		return true
	case r >= '\u06D6' && r <= '\u06ED': // Quranic/Arabic annotation marks
		return true
	case r >= '\u0300' && r <= '\u036F': // Combining diacritical marks (pre-decomposed Latin)
		return true
	case r >= '\u200B' && r <= '\u200F': // Zero-width space/joiners/direction marks
		return true
	case r >= '\u202A' && r <= '\u202E': // Directional formatting
		return true
	default:
		return false
	}
}

func foldArabicKurdishRune(r rune) (rune, bool) {
	switch r {
	case 'ک', 'ك', 'ڪ':
		return 'ك', true
	case 'ی', 'ي', 'ى', 'ئ', 'ێ', 'ې':
		return 'ي', true
	case 'ە', 'ه', 'ة', 'ھ':
		return 'ه', true
	case 'ۆ', 'و', 'ؤ', 'ۊ', 'ۇ', 'ۈ':
		return 'و', true
	case 'ڕ', 'ر':
		return 'ر', true
	case 'ڵ', 'ل':
		return 'ل', true
	case 'أ', 'إ', 'آ', 'ٱ':
		return 'ا', true
	default:
		return 0, false
	}
}

func appendFoldedLatin(b *strings.Builder, r rune) {
	switch r {
	case 'ı', 'İ':
		b.WriteByte('i')
		return
	case 'ł', 'Ł':
		b.WriteByte('l')
		return
	case 'ø', 'Ø':
		b.WriteByte('o')
		return
	case 'đ', 'Đ':
		b.WriteByte('d')
		return
	case 'ß':
		b.WriteString("ss")
		return
	case 'æ', 'Æ':
		b.WriteString("ae")
		return
	case 'œ', 'Œ':
		b.WriteString("oe")
		return
	}

	// Decompose only Latin runes so Japanese kana voicing marks (dakuten) remain intact.
	decomposed := norm.NFD.String(string(r))
	for _, dr := range decomposed {
		if unicode.Is(unicode.Mn, dr) {
			continue
		}
		b.WriteRune(unicode.ToLower(dr))
	}
}
