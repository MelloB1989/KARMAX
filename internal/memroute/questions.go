package memroute

import (
	"strings"

	"github.com/MelloB1989/karma/ai/jev"
)

// The questions' ids, and the options of QAudience.
const (
	QAudience = "memory_audience"
	QPrivate  = "memory_private"
	QConfided = "memory_confided"

	OptOrganisation = "organisation"
	OptPeople       = "people"
	OptOperators    = "operators"
	OptNobody       = "nobody"
)

// EventQuestions go into the sheet that is asked of an event anyway.
func EventQuestions() jev.Questions {
	return jev.Questions{
		QAudience: jev.Choice("If this were kept in memory, who should be able to read it?", jev.Options{
			OptOrganisation: "Everybody at the company: a decision, a process, a project's state, a fact about a client that any colleague may know.",
			OptPeople:       "Only certain people it concerns or was told to.",
			OptOperators:    "Only the people who run this assistant.",
			OptNobody:       "It should not be kept.",
		}),
		QPrivate: jev.Noul("Is this a private matter of some person?").
			When("Health, pay, performance, family, a personal conflict, or an opinion of somebody",
				"Work that colleagues may freely know"),
	}
}

// AnswersOf reads the audience answers off a result. What is not there stays
// absent.
func AnswersOf(res *jev.Result) Answers {
	var a Answers
	if res == nil {
		return a
	}
	if probs, err := res.Probabilities(QAudience); err == nil {
		a.Audience = probs
	}
	noul := func(id string) *float64 {
		v, err := res.Noul(id)
		if err != nil {
			return nil
		}
		return &v
	}
	a.Private, a.Confided = noul(QPrivate), noul(QConfided)
	return a
}

// AnswersFromRaw reads them off a screening verdict's flattened answers
// (reflex.Verdict.Raw).
func AnswersFromRaw(raw map[string]float64) Answers {
	a := Answers{Audience: map[string]float64{}}
	for id, v := range raw {
		if o, ok := strings.CutPrefix(id, QAudience+"."); ok && o != "confidence" {
			a.Audience[o] = v
		}
	}
	if v, ok := raw[QPrivate]; ok {
		a.Private = &v
	}
	return a
}
