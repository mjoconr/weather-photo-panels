package web

import "strings"

// asciiPunct replaces typographic punctuation with ASCII, so panel fonts that
// lack the curly quotes (they show a missing-character box) render it cleanly.
var asciiPunctReplacer = strings.NewReplacer(
	"\u2018", "'", "\u2019", "'", "\u201a", "'", "\u201b", "'",
	"\u201c", "\"", "\u201d", "\"", "\u201e", "\"",
	"\u2026", "...",
)

func asciiPunct(s string) string { return asciiPunctReplacer.Replace(s) }
