package fleetapi

import "time"

// Files that people attach to what they write to a session. The bytes go from
// the client straight to the store, by a request that fleetd signs. See
// docs/FLEET-FILES.md.
const (
	// PathFiles (files.go) is the host's own files too, for its Files tab: that
	// GET names a path, this one a chat. Here, POST FileNew announces a file (AttachPut); POST PathFiles +
	// "/{id}/done" says that it is in the store (ChatFile). GET PathFiles +
	// "?chat=" lists those of a chat, newest first (AttachList); GET PathFiles +
	// "/{id}" is one, and how to fetch it (AttachGet).
	PathFileDone = "/done"
	// PathChatFiles is GET PathFiles + "?chat=" by a path of its own.
	PathChatFiles = "/v1/chat/files"
	// PathAbout: GET is what this fleetd has (About).
	PathAbout = "/v1/about"
)

// FileReady is the State of a file that the store has.
const FileReady = "ready"

// FileSessionHeader is "<session> <key>": how a session of the desk proves
// which one it is to PathFiles, with what its key file has (FileSession).
const FileSessionHeader = "X-Fleet-Session"

// ChatFile is what a message says of a file.
type ChatFile struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Type  string `json:"type"`
	State string `json:"state,omitempty"` // FileReady, in PathFiles' own answers
}

// FileNew is POST PathFiles' body. Chat is the id that the session, the chat
// or the agent's slot is written to by; "" is for a chat about to be started.
type FileNew struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Type   string `json:"type"`
	SHA256 string `json:"sha256"`
	Chat   string `json:"chat"`
}

// FileRequest is a signed request to the store, good until Expires. Headers
// are to be sent as they are.
type FileRequest struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Expires time.Time         `json:"expires"`
}

// AttachPut answers FileNew.
type AttachPut struct {
	ID  string      `json:"id"`
	Put FileRequest `json:"put"`
}

// AttachInfo is a file as PathFiles has it.
type AttachInfo struct {
	ChatFile
	SHA256 string    `json:"sha256"`
	Chat   string    `json:"chat"`
	Owner  string    `json:"owner"`
	Time   time.Time `json:"time"`
	Sent   bool      `json:"sent"` // its message went, or is going in right now
}

// AttachGet is a file and how to fetch it.
type AttachGet struct {
	AttachInfo
	Get FileRequest `json:"get"`
}

// AttachList is GET PathFiles.
type AttachList struct {
	Files []AttachInfo `json:"files"`
}

// FileLimits are what may be attached.
type FileLimits struct {
	MaxBytes      int64    `json:"max_bytes"`
	MaxPerMessage int      `json:"max_per_message"`
	Types         []string `json:"types"`
}

// About is GET PathAbout; no Files means that nothing can be attached.
type About struct {
	Version string      `json:"version"`
	Files   *FileLimits `json:"files,omitempty"`
	// Terminals is 1 when the caller may open terminals here (C1), absent otherwise.
	Terminals int `json:"terminals,omitempty"`
	// LAN is 1 for an admin device when the host listens on its local network (GET PathLAN).
	LAN int `json:"lan,omitempty"`
	// Device is the host's own Tailscale device id, said over the local
	// network to an admin device only, which takes the address only when it is
	// the saved host's.
	Device string `json:"device,omitempty"`
}

// FileSession is a desk session's key file, ~/.fleet-files/<session>.json.
type FileSession struct {
	URL string `json:"url"`
	Key string `json:"key"`
}
