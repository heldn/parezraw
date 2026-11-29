package handlers

// ShortTextForTest exposes shortText to the external test package.
func ShortTextForTest(s string, max int) string { return shortText(s, max) }
