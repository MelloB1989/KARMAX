package fleetapi

import "time"

// The chat API's questions, and the board: see docs/FLEET-CHAT-API.md.

const (
	// PathChatAnswer, after PathChat + "/{id}": POST answers the open question of a session (ChatAnswer).
	PathChatAnswer = "/answer"
	PathChatOut    = "/out" // after a message's id
	// PathChatFolders: GET is where the caller may start a session of the desk (ChatFolders).
	PathChatFolders = "/v1/chat/folders"
	// PathBoard: GET is what the fleet does now (Board).
	PathBoard = "/v1/board"

	// ChatAnswerText is how many bytes one's own words in an answer may have.
	ChatAnswerText = 2000
)

// ChatSessionOne is GET PathChat + "/{id}": the session, and in place of the
// list's mark the question itself, when it asks one that can be answered here.
type ChatSessionOne struct {
	ChatSession
	Question *ChatQuestion `json:"question,omitempty"`
}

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
	// Suggested is the one that who asks would take, at most one, and Why in a
	// line. Nothing is chosen for it.
	Suggested bool   `json:"suggested,omitempty"`
	Why       string `json:"why,omitempty"`
}

// ChatAnswer is POST …/answer's body: an answer to each question of Question, in their order.
// For a dialog of one question Choice or Text may stand in place of Answers.
type ChatAnswer struct {
	Question string           `json:"question"`
	Answers  []ChatAnswerPart `json:"answers"`
	Choice   string           `json:"choice,omitempty"`
	Text     string           `json:"text,omitempty"`
}

// Parts are the answers, the short form too.
func (a ChatAnswer) Parts() []ChatAnswerPart {
	if len(a.Answers) > 0 || a.Choice == "" && a.Text == "" {
		return a.Answers
	}
	p := ChatAnswerPart{Text: a.Text}
	if a.Choice != "" {
		p.Choices = []string{a.Choice}
	}
	return []ChatAnswerPart{p}
}

// ChatAnswerPart is the labels chosen, one's own words, or, of a Multi question, both.
type ChatAnswerPart struct {
	Choices []string `json:"choices"`
	Text    string   `json:"text,omitempty"`
}

// ChatFolders is GET PathChatFolders: what desk.create gives the caller.
type ChatFolders struct {
	Folders []ChatFolder `json:"folders"`
}

// ChatFolder is a folder by the name that ChatCreate.Folder takes; its path is
// not told. Models are the ones that may be named there, as the entry has them:
// none is any, or none. May has them with the efforts, as Claude Code calls them.
type ChatFolder struct {
	Name   string   `json:"name"`
	Models []string `json:"models,omitempty"`
	May    *ChatMay `json:"may,omitempty"`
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
	Waits   *Waits    `json:"waits,omitempty"` // why it is idle with a task open; Bare
}
