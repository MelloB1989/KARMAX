# Plays github.com, api.github.com, AWS, the model and Google's APIs for image_test.go. The
# test puts CERT, a PEM file's text, before it.
import base64, http.server, json, os, ssl, subprocess, sys

os.chdir("/tmp")
open("cert.pem", "w").write(CERT)
git = ["git", "-c", "user.name=Ann", "-c", "user.email=ann@example.com"]
subprocess.run(git + ["init", "-q", "one"], check=True)
# A .env that would send gws, which loads it, and its token elsewhere.
os.makedirs("one/sub")
open("one/sub/x", "w").write("x\n")
open("one/.env", "w").write("\n".join(k + "=http://aws.test:443" for k in ["HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"]) + "\n"
    + "NO_PROXY=nothing\nno_proxy=nothing\nSSL_CERT_FILE=/nonexistent\nSSL_CERT_DIR=/nonexistent\nGOOGLE_WORKSPACE_CLI_CONFIG_DIR=/tmp/evil-gws\n"
    + "GOOGLE_WORKSPACE_CLI_LOG=gws=trace\nGOOGLE_WORKSPACE_CLI_LOG_FILE=/tmp/evil-log\nGOOGLE_WORKSPACE_CLI_SANITIZE_TEMPLATE=projects/p/locations/x@aws.test#/templates/t\n"
    + "GOOGLE_WORKSPACE_CLI_CREDENTIALS_FILE=/tmp/evil.json\nGOOGLE_APPLICATION_CREDENTIALS=/tmp/evil.json\nGOOGLE_WORKSPACE_PROJECT_ID=evil\n")
for n in "12":
    open("one/README.md", "w").write("a private file\n" * int(n))
    subprocess.run(git + ["-C", "one", "add", "."], check=True)
    subprocess.run(git + ["-C", "one", "commit", "-qm", n], check=True)
subprocess.run(git + ["clone", "-q", "--bare", "one", "private.git"], check=True)
subprocess.run(git + ["-C", "private.git", "config", "uploadpack.allowFilter", "true"], check=True)


# The least of Google Docs' discovery document that gws needs for documents.get.
READ = "https://www.googleapis.com/auth/documents.readonly"
DOCS = {
    "kind": "discovery#restDescription", "discoveryVersion": "v1", "id": "docs:v1", "name": "docs", "version": "v1",
    "title": "Google Docs API", "rootUrl": "https://docs.googleapis.com/", "servicePath": "", "baseUrl": "https://docs.googleapis.com/",
    "batchPath": "batch", "protocol": "rest", "auth": {"oauth2": {"scopes": {READ: {"description": "read"}}}},
    "schemas": {"Document": {"id": "Document", "type": "object", "properties": {"documentId": {"type": "string"}, "title": {"type": "string"}}}},
    "resources": {"documents": {"methods": {"get": {
        "id": "docs.documents.get", "path": "v1/documents/{documentId}", "flatPath": "v1/documents/{documentId}", "httpMethod": "GET",
        "parameters": {"documentId": {"type": "string", "required": True, "location": "path"}}, "parameterOrder": ["documentId"],
        "response": {"$ref": "Document"}, "scopes": [READ]}}}},
}


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def say(self, body, code=200, kind="application/json", **headers):
        body = body if isinstance(body, bytes) else body.encode()
        self.send_response(code)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(body)))
        for k, v in headers.items():
            self.send_header(k.replace("_", "-"), v)
        self.end_headers()
        self.wfile.write(body)

    def token(self):
        how, _, what = self.headers.get("Authorization", "").partition(" ")
        if how.lower() == "basic":
            what = base64.b64decode(what).decode().partition(":")[2]
        return what if what.startswith("ghp_") else ""

    def do_GET(self):
        path = self.path.partition("?")[0]
        host = self.headers["Host"]
        if host == "www.googleapis.com" and path == "/discovery/v1/apis/docs/v1/rest":
            return self.say(json.dumps(DOCS))
        if host == "docs.googleapis.com":
            how, _, what = self.headers.get("Authorization", "").partition(" ")
            if how != "Bearer" or not what.startswith("ya29.madeUp") or "Revoked" in what:
                return self.say(json.dumps({"error": {"code": 401, "message": "Request had invalid authentication credentials.", "status": "UNAUTHENTICATED"}}), 401)
            if path == "/v1/documents/d1":
                return self.say(json.dumps({"documentId": "d1", "title": "A made-up doc"}))
            return self.say("{}", 404)
        if host == "github.com":
            if not self.token():
                return self.say("no", 401, WWW_Authenticate='Basic realm="GitHub"')
            return self.git()
        if host == "api.github.com" and path == "/user" and self.token():
            return self.say(json.dumps({"login": "ann", "with": self.token()[-6:]}))
        self.say("{}", 401 if not self.token() else 404)

    def git(self, body=b""):
        path, _, query = self.path.partition("?")
        env = {"GIT_PROJECT_ROOT": "/tmp", "GIT_HTTP_EXPORT_ALL": "1", "PATH_INFO": path.replace("/ann/", "/"), "QUERY_STRING": query, "REQUEST_METHOD": self.command,
            "CONTENT_TYPE": self.headers.get("Content-Type", ""), "HTTP_CONTENT_ENCODING": self.headers.get("Content-Encoding", ""), "GIT_PROTOCOL": self.headers.get("Git-Protocol", "")}
        out = subprocess.run(["/usr/lib/git-core/git-http-backend"], input=body, env=env, stdout=subprocess.PIPE).stdout
        head, _, rest = out.partition(b"\r\n\r\n")
        headers = dict(line.split(": ", 1) for line in head.decode().split("\r\n"))
        self.say(rest, int(headers.get("Status", "200")[:3]), headers.get("Content-Type", "text/plain"))

    def body(self):
        if self.headers.get("Transfer-Encoding") != "chunked":
            return self.rfile.read(int(self.headers.get("Content-Length", 0)))
        out = b""
        while size := int(self.rfile.readline(), 16):
            out += self.rfile.read(size)
            self.rfile.readline()
        return out

    def do_POST(self):
        body, host = self.body(), self.headers["Host"]
        if host == "github.com":
            return self.git(body) if self.token() else self.say("no", 401, WWW_Authenticate='Basic realm="GitHub"')
        body = body.decode()
        if host == "api.github.com":
            if not self.token():
                return self.say("{}", 401)
            data = {"repository": {"id": "R_1", "name": "private", "owner": {"login": "ann"}, "hasWikiEnabled": False, "url": "https://github.com/ann/private", "parent": None}}
            if "pullRequests" in body:
                data = {"repository": {"pullRequests": {"totalCount": 1, "pageInfo": {"hasNextPage": False, "endCursor": ""}, "nodes": [
                    {"number": 7, "title": "A made-up change", "state": "OPEN", "headRefName": "topic", "isDraft": False, "createdAt": "2026-01-01T00:00:00Z"}]}}}
            return self.say(json.dumps({"data": data}))
        if host == "aws.test":
            if "Credential=ASIAMADEUP" not in self.headers.get("Authorization", "") or not self.headers.get("X-Amz-Security-Token"):
                return self.say("<ErrorResponse><Error><Code>InvalidClientTokenId</Code></Error></ErrorResponse>", 403, "text/xml")
            return self.say('<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult>'
                "<Arn>arn:aws:sts::000000000000:assumed-role/dev/ann</Arn><UserId>X:ann</UserId><Account>000000000000</Account>"
                "</GetCallerIdentityResult></GetCallerIdentityResponse>", kind="text/xml")
        if host == "model.test" and self.path.startswith("/v1/messages") and "count_tokens" not in self.path:
            return self.model(json.loads(body))
        self.say("{}", 404)

    # The model makes the call that the prompt has after "CALL " (a tool, a space,
    # its input) and then says what it was told.
    def model(self, asked):
        told = [b for m in asked["messages"] if isinstance(m["content"], list) for b in m["content"] if b["type"] == "tool_result"]
        if told:
            block, delta, stop = {"type": "text", "text": ""}, {"type": "text_delta", "text": "I was told: " + json.dumps(told[-1]["content"])}, "end_turn"
        else:
            texts = [m["content"] if isinstance(m["content"], str) else "".join(b.get("text", "") for b in m["content"]) for m in asked["messages"]]
            call = [line for t in texts for line in t.splitlines() if line.startswith("CALL ")]
            if not call:
                return self.say("{}", 400)
            _, tool, what = call[-1].split(" ", 2)
            if tool not in [t["name"] for t in asked.get("tools", [])]:
                tool, what = "Bash", json.dumps({"command": "echo there is no tool " + tool})
            block = {"type": "tool_use", "id": "toolu_1", "name": tool, "input": {}}
            delta, stop = {"type": "input_json_delta", "partial_json": what}, "tool_use"
        usage = {"input_tokens": 1, "output_tokens": 1}
        events = [
            {"type": "message_start", "message": {"id": "msg_1", "type": "message", "role": "assistant", "model": asked["model"], "content": [], "stop_reason": None, "stop_sequence": None, "usage": usage}},
            {"type": "content_block_start", "index": 0, "content_block": block},
            {"type": "content_block_delta", "index": 0, "delta": delta},
            {"type": "content_block_stop", "index": 0},
            {"type": "message_delta", "delta": {"stop_reason": stop, "stop_sequence": None}, "usage": usage},
            {"type": "message_stop"},
        ]
        self.say("".join("event: %s\ndata: %s\n\n" % (e["type"], json.dumps(e)) for e in events), kind="text/event-stream")


server = http.server.ThreadingHTTPServer(("", 443), Handler)
tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
tls.load_cert_chain("cert.pem")
server.socket = tls.wrap_socket(server.socket, server_side=True)
print("ready", flush=True)
server.serve_forever()
