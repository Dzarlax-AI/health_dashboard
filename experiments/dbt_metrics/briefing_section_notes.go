package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/briefing_section_notes_v1.sql
var briefingSectionNotesMacro string

// BriefingSectionNotesSQL evaluates briefing_section_notes_v1 over the
// section_notes_inputs relation: the briefing_sections inputs joined with its
// result (sections, components, fractions, sleep).
var BriefingSectionNotesSQL = strings.ReplaceAll(macroBody(briefingSectionNotesMacro), "{{ inputs }}", "section_notes_inputs")
