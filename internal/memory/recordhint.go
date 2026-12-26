package memory

import (
	"slices"
	"strings"
)

// What a writer says of a fact so that its record need not be worked out by
// rule: asked for only while KARMAX_MEMORY_FACTCHECK is fields or on.

// RecordFields are the fields a record may have: one value a subject at a
// time. GitLoom takes any word; one list keeps every writer to the same ones.
var RecordFields = []string{"employer", "role", "title", "location", "email", "phone", "birthday", "spouse", "manager",
	"owner", "assignee", "status", "deadline", "price", "version"}

// recordTypes are the types a writer may say a subject is.
var recordTypes = []string{SubjectPerson, SubjectProject, SubjectCompany, SubjectTopic}

// RecordHint is what a writer said of a fact; empty parts go by rule.
type RecordHint struct {
	Subject string `json:"subject,omitempty"` // a name, not a slug
	Type    string `json:"type,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Field   string `json:"field,omitempty"`
}

// RecordHints are the parts of a model's answer that are only a record's.
type RecordHints struct {
	SubjectType string `json:"subject_type,omitempty"`
	Field       string `json:"field,omitempty"`
}

// RecordTypes and RecordKinds are the words a writer may use for each.
func RecordTypes() []string { return slices.Clone(recordTypes) }
func RecordKinds() []string { return slices.Clone(factKinds) }

// RecordInstructions are the lines of a prompt that ask for RecordHints.
func RecordInstructions() string {
	return "subject_type: " + strings.Join(recordTypes, " | ") + " (what the subject is; topic when it is none of the others)\n" +
		"field: only when the fact gives the one current value of one of these for its subject, else \"\": " + strings.Join(RecordFields, " | ") + "\n"
}

// RecordOf keeps what a writer said that a record can hold: a word outside
// the lists is dropped, and the rules decide. Empty when
// nothing asks for records.
func RecordOf(subject, kind string, h RecordHints) RecordHint {
	if !FactCheckFromEnv().AsksForRecords() {
		return RecordHint{}
	}
	among := func(list []string, s string) string {
		if s = strings.ToLower(strings.TrimSpace(s)); slices.Contains(list, s) {
			return s
		}
		return ""
	}
	return RecordHint{Subject: strings.TrimSpace(subject), Type: among(recordTypes, h.SubjectType),
		Kind: among(factKinds, kind), Field: among(RecordFields, h.Field)}
}
