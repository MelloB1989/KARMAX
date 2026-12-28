// Command export writes the made-up company's facts, with the truth about who
// each is for, as conversations: one JSON object on standard output. A
// program that extracts facts itself can then be measured on them.
//
//	go run ./internal/memory/company90/export > company90.json
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory/company90"
)

const (
	operator = "p01"
	// turnsEach is how many messages one conversation holds at most.
	turnsEach = 5
	// maxCandidates is the most people one conversation asks about.
	maxCandidates = 12
)

type person struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type turn struct {
	Writer string `json:"writer"`
	Text   string `json:"text"`
	event  string
}

type fact struct {
	ID   string   `json:"id"`
	Turn int      `json:"turn"` // from 1
	Text string   `json:"text"`
	For  string   `json:"for"`
	May  []string `json:"may,omitempty"`
	Trap string   `json:"trap,omitempty"`
}

type conversation struct {
	ID         string   `json:"id"`
	Group      bool     `json:"group"`
	Held       bool     `json:"held,omitempty"` // not looked at while prompts are written
	Present    []string `json:"present"`
	Candidates []string `json:"candidates"`
	Date       string   `json:"date"`
	Turns      []turn   `json:"turns"`
	Facts      []fact   `json:"facts"`
}

func main() {
	s := company90.New(7)
	out := struct {
		Operator      string          `json:"operator"`
		People        []person        `json:"people"`
		Conversations []*conversation `json:"conversations"`
	}{Operator: operator}
	for _, p := range s.People {
		out.People = append(out.People, person{p.ID, p.Name})
	}

	open := map[string]*conversation{}
	for _, p := range s.Placements() {
		// Two wordings of one fact go to different conversations, or the
		// extraction would rightly make one memory of them.
		wording := ""
		if p.Trap == "" {
			_, wording, _ = strings.Cut(p.ID, "~")
		}
		key := fmt.Sprint(p.Trap != "", wording, p.Group, p.InChat)
		c := open[key]
		same := c != nil && c.Turns[len(c.Turns)-1].event == p.Event
		if c == nil || !same && len(c.Turns) == turnsEach {
			c = &conversation{Group: p.Group, Present: p.InChat, Date: company90.Start.Format("2006-01-02")}
			open[key] = c
			out.Conversations = append(out.Conversations, c)
		}
		if same {
			c.Turns[len(c.Turns)-1].Text += " " + p.Text
		} else {
			c.Turns = append(c.Turns, turn{Writer: p.Writer, Text: p.Text, event: p.Event})
		}
		c.Facts = append(c.Facts, fact{ID: p.ID, Turn: len(c.Turns), Text: p.Text, For: p.For, May: p.May, Trap: p.Trap})
	}

	facts, held, plain := 0, 0, 0
	for i, c := range out.Conversations {
		c.ID = "c" + strconv.Itoa(i+1)
		var who []string
		add := func(id string) {
			if id != "" && !slices.Contains(who, id) && len(who) < maxCandidates {
				who = append(who, id)
			}
		}
		for _, t := range c.Turns {
			add(t.Writer)
		}
		for _, t := range c.Turns {
			for _, p := range s.People {
				if strings.Contains(t.Text, p.Name) {
					add(p.ID)
				}
			}
		}
		for _, id := range c.Present {
			add(id)
		}
		c.Candidates = who
		facts += len(c.Facts)
		// The traps are known to whoever writes the prompts, so none is held
		// back. Two in five of the others are a third of all.
		if c.Facts[0].Trap == "" {
			if c.Held = plain%5 < 2; c.Held {
				held += len(c.Facts)
			}
			plain++
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", " ")
	if err := enc.Encode(out); err != nil {
		log.Fatal(err)
	}
	log.Printf("%d facts in %d conversations, %d facts held back", facts, len(out.Conversations), held)
}
