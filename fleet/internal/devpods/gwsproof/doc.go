// Package gwsproof shows what gws, the Google Workspace CLI (0.22.5), does
// when all it has is an access token in GOOGLE_WORKSPACE_CLI_TOKEN that opens
// drive.readonly. It runs the real program against a made-up Google on
// 127.0.0.1 and asserts, command by command, what works and what is refused.
//
// Nothing goes to Google with a token: the test rewrites rootUrl and baseUrl
// in gws's cache of discovery documents to the made-up server, and points
// HTTPS_PROXY at that server too, so a request for a host it was not given
// (a helper with a URL of its own) is caught there and refused, never sent.
//
// It runs only when GWSPROOF_GWS names the gws binary:
//
//	GWSPROOF_GWS=/path/to/gws go test -v -run GWS ./internal/devpods/gwsproof
//
// GWSPROOF_DISCOVERY may name a folder with the discovery documents
// (drive_v3.json, docs_v1.json, ...). Without it the test lets gws fetch them
// itself, once, without a token. GWSPROOF_TABLE names a file to write the
// table of commands and results to, in Markdown.
package gwsproof
