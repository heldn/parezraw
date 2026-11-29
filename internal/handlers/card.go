package handlers

import (
	"encoding/json"
	"fmt"
	"html/template"
	"sort"
	"strings"

	"parezraw/internal/catalog"
	"parezraw/internal/i18n"
)

type cardFlagView struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	Level      int    `json:"level"`
	LevelShort string `json:"level_short"`
	LevelLabel string `json:"level_label"`
	Note       string `json:"note,omitempty"`
}

type cardExceptionView struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

type cardDataView struct {
	Slug           string              `json:"slug"`
	Title          string              `json:"title"`
	AltTitle       string              `json:"alt_title,omitempty"`
	MediaTypeLabel string              `json:"media_type_label"`
	ReleaseYear    int                 `json:"release_year,omitempty"`
	LengthLabel    string              `json:"length_label,omitempty"`
	Genres         []string            `json:"genres,omitempty"`
	PosterURL      string              `json:"poster_url"`
	MaxLevel       int                 `json:"max_level"`
	LevelShort     string              `json:"level_short"`
	LevelLabel     string              `json:"level_label"`
	LevelDesc      string              `json:"level_desc,omitempty"`
	GuideVersion   int                 `json:"guide_version"`
	Locale         string              `json:"locale"`
	Dir            string              `json:"dir"`
	Flags          []cardFlagView      `json:"flags"`
	Exceptions     []cardExceptionView `json:"exceptions"`
	Helpers        []string            `json:"helpers"`
	Brand          string              `json:"brand"`
	SiteName       string              `json:"site_name"`
	FooterBrand    string              `json:"footer_brand"`
	DownloadLabel  string              `json:"download_label"`
	CopyLabel      string              `json:"copy_label"`
	CopiedLabel    string              `json:"copied_label"`
	CopyFail       string              `json:"copy_fail"`
}

func safeSameOriginPoster(p string) string {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "/posters/") && !strings.Contains(p, "..") && !strings.ContainsAny(p, "\\ \t\r\n") {
		return p
	}
	return ""
}

// buildCardJSON produces the localized shareable-card payload for the work detail page.
// Active flags (level > 0), positive exceptions, credited helper names, and a same-origin
// poster URL keep the canvas export untainted for JPG download and clipboard copy.
func (s *server) buildCardJSON(loc string, wk catalog.Work, guideFlags []catalog.GuideFlag) template.JS {
	guideMap := make(map[string]catalog.GuideFlag, len(guideFlags))
	for _, gf := range guideFlags {
		guideMap[gf.Key] = gf
	}

	title, alt := pickLocalizedTitle(loc, wk)

	flagKeys := make([]string, 0, len(wk.Flags))
	for k := range wk.Flags {
		flagKeys = append(flagKeys, k)
	}
	sort.Strings(flagKeys)

	flags := make([]cardFlagView, 0, len(flagKeys))
	for _, k := range flagKeys {
		entry := wk.Flags[k]
		if entry.Level <= 0 {
			continue
		}
		label := k
		if gf, ok := guideMap[k]; ok {
			label = guideLabel(gf, loc)
		}
		flags = append(flags, cardFlagView{
			Key:        k,
			Label:      label,
			Level:      int(entry.Level),
			LevelShort: s.tLoc(loc, fmt.Sprintf("level.%d.short", entry.Level)),
			LevelLabel: s.tLoc(loc, fmt.Sprintf("level.%d.name", entry.Level)),
			Note:       entry.Note,
		})
	}

	exKeys := make([]string, 0, len(wk.Exceptions))
	for k, on := range wk.Exceptions {
		if on {
			exKeys = append(exKeys, k)
		}
	}
	sort.Strings(exKeys)
	exceptions := make([]cardExceptionView, 0, len(exKeys))
	for _, k := range exKeys {
		label := s.tLoc(loc, "exception."+k)
		if gf, ok := guideMap[k]; ok {
			label = guideLabel(gf, loc)
		}
		exceptions = append(exceptions, cardExceptionView{Key: k, Label: label})
	}

	helpers := make([]string, 0, len(wk.Helpers))
	for _, h := range wk.Helpers {
		name := strings.TrimSpace(h.DisplayName)
		if name == "" {
			name = strings.TrimSpace(h.Username)
		}
		if name != "" {
			helpers = append(helpers, name)
		}
	}

	maxLvl := int(wk.MaxLevel)
	copyFail := s.tLoc(loc, "card.copy_fail")
	if copyFail == "card.copy_fail" {
		copyFail = "Copy failed"
	}
	posterURL := safeSameOriginPoster(wk.PosterPath)
	if posterURL != "" {
		posterURL = s.deps.BasePath + posterURL
	}
	data := cardDataView{
		Slug:           wk.Slug,
		Title:          title,
		AltTitle:       alt,
		MediaTypeLabel: s.tLoc(loc, "media."+wk.MediaType),
		ReleaseYear:    wk.ReleaseYear,
		LengthLabel:    wk.LengthLabel,
		Genres:         wk.Genres,
		PosterURL:      posterURL,
		MaxLevel:       maxLvl,
		LevelShort:     s.tLoc(loc, fmt.Sprintf("level.%d.short", maxLvl)),
		LevelLabel:     s.tLoc(loc, fmt.Sprintf("level.%d.name", maxLvl)),
		LevelDesc:      s.tLoc(loc, fmt.Sprintf("level.%d.desc", maxLvl)),
		GuideVersion:   wk.GuideVersion,
		Locale:         loc,
		Dir:            i18n.Dir(loc),
		Flags:          flags,
		Exceptions:     exceptions,
		Helpers:        helpers,
		Brand:          "Parezraw · پارێزراو",
		SiteName:       s.tLoc(loc, "site.name"),
		FooterBrand:    s.tLoc(loc, "card.footer_brand"),
		DownloadLabel:  s.tLoc(loc, "card.download_jpg"),
		CopyLabel:      s.tLoc(loc, "card.copy_image"),
		CopiedLabel:    s.tLoc(loc, "card.copied"),
		CopyFail:       copyFail,
	}
	return jsonForScript(data)
}

// jsonForScript marshals v and escapes raw JSON delimiters (<, >, &, line separators)
// so the embedded application/json script block can never break out of its element.
func jsonForScript(v any) template.JS {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	s := strings.NewReplacer(
		"<", "\\u003c",
		">", "\\u003e",
		"&", "\\u0026",
		"\u2028", "\\u2028",
		"\u2029", "\\u2029",
	).Replace(string(b))
	return template.JS(s)
}
