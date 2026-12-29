// Package devpods runs chats in temporary containers of their own
// (docs/DEVPODS.md): one devpod for one chat, on a machine without agents,
// destroyed when the chat is idle or over. It makes and destroys them, runs a
// chat's turns in them, and takes and gives back their backups. Which account
// a devpod gets is accounts', what its commands may ask for access's.
//
// In a devpod two users are at work. linkUser's one program, devpod-link serve,
// is the container's main process: it holds what was handed over, wipes it,
// and masks what leaves. devUser is Claude Code's, and everything's it runs:
// it can neither stop that program nor read its memory.
//
// The scripts here run in a devpod alone, where the home is /home/dev: what
// they remove is under that path as it is written, never under a variable.
package devpods
