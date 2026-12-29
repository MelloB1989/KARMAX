// Package devpods runs people's chats in temporary containers
// (docs/DEVPODS.md): one devpod for one person, on a machine without agents,
// destroyed when all their chats are idle or over. It makes and destroys them,
// runs the chats' turns in them, and takes and gives back their backups. Which
// account a devpod gets is accounts', what its commands may ask for access's.
//
// linkUser's one program in a devpod, devpod-link serve, is the container's
// main process: it holds what was handed over, wipes it, and masks what leaves.
// Each chat, with Claude Code and all that it runs, is a user of its own
// (room): it can neither stop that program nor read its memory, nor reach
// another chat's files and processes.
//
// The scripts here run in a devpod alone, as the chat's user, with the chat's
// home as HOME: what they remove is named from there.
package devpods
