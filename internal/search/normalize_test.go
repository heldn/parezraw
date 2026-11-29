package search_test

import (
	"testing"

	"parezraw/internal/search"
)

func TestNormalizeCrossScriptEquivalence(t *testing.T) {
	tests := []struct {
		name string
		a    string
		b    string
	}{
		{"sorani vs arabic kaf/yeh", "کوردستان", "كوردستان"},
		{"sorani vs arabic final yeh and alef maksura", "یاری", "يارى"},
		{"sorani yeh with hamza and circumflex", "ئێستا", "ييستا"},
		{"sorani ae vs arabic heh and teh marbuta", "پەروەردە", "پهروهرده"},
		{"teh marbuta vs heh", "مدرسة", "مدرسه"},
		{"sorani oe vs waw and waw hamza", "ڕۆژ", "روژ"},
		{"waw hamza and uyghur/kurdish waw", "مؤمن", "مومن"},
		{"trilled rreh vs reh", "ڕێگا", "ريگا"},
		{"velar llah vs lam", "هەڵەبجە", "هه‌له‌بجه‌"},
		{"arabic harakat and tatweel", "بِسْمِ كـــوردستان", "بسم كوردستان"},
		{"alef hamza variants", "أحمد إسلام آزاد", "احمد اسلام ازاد"},
		{"latin diacritics turkish kurmanji", "Şivan Perwer Çîrok Ğazî Ümit Özgür Işık İstanbul", "sivan perwer cirok gazi umit ozgur isik istanbul"},
		{"romaji macrons", "Shingeki no Kyojin Tōkyō Yūsha", "shingeki no kyojin tokyo yusha"},
		{"arabic persian digits to ascii", "٢٠٢٤ ۲۰۲۴", "2024 2024"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotA := search.Normalize(tc.a)
			gotB := search.Normalize(tc.b)
			if gotA != gotB {
				t.Fatalf("Normalize(%q) = %q, want %q (from %q)", tc.a, gotA, gotB, tc.b)
			}
			if gotA == "" {
				t.Fatalf("expected non-empty normalized output for %q", tc.a)
			}
		})
	}
}

func TestNormalizePreservesKurdishConsonantsAndJapanese(t *testing.T) {
	distinctPairs := []struct {
		name string
		a    string
		b    string
	}{
		{"peh vs beh", "پێشەوا", "بێشەوا"},
		{"cheh vs jeem", "چیا", "جیا"},
		{"jeh vs zain", "ژیان", "زیان"},
		{"gaf vs kaf", "گەل", "کەل"},
		{"veh vs feh", "ڤیان", "فیان"},
	}

	for _, tc := range distinctPairs {
		t.Run(tc.name, func(t *testing.T) {
			if search.Normalize(tc.a) == search.Normalize(tc.b) {
				t.Fatalf("must preserve distinction between %q and %q (both normalized to %q)", tc.a, tc.b, search.Normalize(tc.a))
			}
		})
	}

	if got := search.Normalize("進撃の巨人"); got != "進撃の巨人" {
		t.Fatalf("must preserve Kanji/Kana: got %q, want %q", got, "進撃の巨人")
	}

	// Ensure Japanese dakuten/handakuten are NOT stripped.
	if search.Normalize("がっこう ぱん") != "がっこう ぱん" {
		t.Fatalf("must preserve Japanese dakuten/handakuten: got %q", search.Normalize("がっこう ぱん"))
	}
}

func TestNormalizePunctuationOnlyYieldsEmpty(t *testing.T) {
	inputs := []string{
		"",
		"   ",
		"   ???  ",
		"...---!!!؟؟؟،",
		"\u200c\u200d\u0640",
	}

	for _, in := range inputs {
		if got := search.Normalize(in); got != "" {
			t.Fatalf("Normalize(%q) = %q, want empty string", in, got)
		}
	}
}

func TestBuildBlob(t *testing.T) {
	got := search.BuildBlob(
		"Attack on Titan",
		"attack on titan!",
		"  ???  ",
		"進撃の巨人",
		"کوردستان",
		"كوردستان",
		"",
	)
	want := "attack on titan 進撃の巨人 كوردستان"
	if got != want {
		t.Fatalf("BuildBlob(...) = %q, want %q", got, want)
	}
}
