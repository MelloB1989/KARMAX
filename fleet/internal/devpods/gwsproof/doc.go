// Package gwsproof shows what gws, the Google Workspace CLI (0.22.5), does
// when all it has is an access token in GOOGLE_WORKSPACE_CLI_TOKEN that opens
// read scopes only: drive.readonly, and beside it the read scopes of Calendar,
// Chat and Gmail that the person switched on. It runs the real program
// against a made-up Google on 127.0.0.1 and asserts, command by command, what
// works and what is refused, for five made-up tokens.
//
// Nothing goes to Google with a token: the test rewrites rootUrl and baseUrl
// in gws's cache of discovery documents to the made-up server, and points
// HTTPS_PROXY at that server too, so a request for a host it was not given
// (a helper with a URL of its own) is caught there. A Google host of one of
// the APIs is answered by the made-up Google, in TLS from a made-up
// authority that gws trusts by SSL_CERT_FILE; any other host is refused.
//
// It runs only when GWSPROOF_GWS names the gws binary:
//
//	GWSPROOF_GWS=/path/to/gws go test -v -run GWS ./internal/devpods/gwsproof
//
// GWSPROOF_DISCOVERY may name a folder with the discovery documents
// (drive_v3.json, docs_v1.json, ...). Without it the test lets gws fetch them
// itself, once, without a token. GWSPROOF_TABLE names a file to write the
// table of commands and results to, in Markdown; GWSPROOF_TABLES a folder for
// the tables of the other services (scopes.md, reads.md, refused.md,
// helpers.md).
package gwsproof
