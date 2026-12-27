package fleetapi

import "time"

// The chat API's questions, and the board: see docs/FLEET-CHAT-API.md.

const (
	// PathChatAnswer, after PathChat + "/{id}": POST answers the open question of a session (ChatAnswer).
	PathChatAnswer = "/answer"
	// PathBoard: GET is what the fleet does now (Board).
	PathBoard = "/v1/board"
)

// ChatQuestion is what a session's Claude Code asks with AskUserQuestion:
// one dialog, of one or more questions, answered all at once.
type ChatQuestion struct {
	ID        string             `json:"id"`
	Questions []ChatQuestionPart `json:"questions"`
}

// ChatQuestionPart is one question of a dialog; of a Multi one several options may be chosen.
type ChatQuestionPart struct {
	Header  string       `json:"header"`
	Text    string       `json:"text"`
	Multi   bool         `json:"multi"`
	Options []ChatOption `json:"options"`
}

type ChatOption struct {
	Label string `json:"label"`
	About string `json:"about,omitempty"`
}

// ChatAnswer is POST …/answer's body: an answer to each question of Question, in their order.
type ChatAnswer struct {
	Question string           `json:"question"`
	Answers  []ChatAnswerPart `json:"answers"`
}

// ChatAnswerPart is the labels chosen, one's own words, or, of a Multi question, both.
type ChatAnswerPart struct {
	Choices []string `json:"choices"`
	Text    string   `json:"text,omitempty"`
}

// Board is GET PathBoard.
type Board struct {
	Agents []BoardRow `json:"agents"`
}

// BoardRow is an agent and what it is at: Title is its task's, never the brief.
type BoardRow struct {
	Name    string    `json:"name"`
	State   string    `json:"state"`
	Since   time.Time `json:"since,omitzero"` // its task's start, or since when it is idle
	Title   string    `json:"title,omitempty"`
	Project string    `json:"project,omitempty"`
	Repo    string    `json:"repo,omitempty"`
}
