package agentwatch

import (
	"encoding/json"
	"strings"
	"testing"
)

const anyWord = "hunter" // a password that looks like any word

func TestAPasswordGivenToAProgram(t *testing.T) {
	for _, s := range []string{
		"docker login -u ada -p X", "docker login -u ada -pX registry.example.com", "sudo podman login -p 'X' example.com", "docker login \\\n  -u ada \\\n  -p X", "az login --service-principal -u app -p X",
		"helm registry login -u ada -p=X example.com", "/usr/bin/docker login -p \"X\"", "cd /a && docker login -p X; ls", `bash -c "docker login -p X"`, `ssh pc2 "bash -c 'redis-cli -a X ping'"`, `{"command":"docker login -p \"X\""}`,
		"redis-cli -a X", "redis-cli -h db -aX ping", "redis-cli auth X", "docker exec cache redis-cli -a X keys '*'", `CMD ["redis-cli", "-a", "X"]`, "valkey-cli -a X",
		"mysql -pX", "mysql -uroot -p'X' shop", "mysqladmin -u root password X", "mysqlimport -pX shop", "mysql -h db \\\n -pX", "mariadb-dump -pX shop", `docker exec db sh -c 'mysql -uroot -pX -e "select 1"'`,
		"sshpass -p X ssh ada@pc2", "sshpass -pX ssh pc2", "sshpass -v -p X ssh pc2", "sshpass -p \"X\" scp a pc2:",
		"curl -u ada:X https://example.com", "curl -uada:X https://example.com", "curl -sSu ada:X https://example.com", `curl -u "ada:X" https://example.com`, "curl --user=ada:X https://example.com", "curl -U ada:X https://example.com",
		`curl "https://example.com/?a=1&b=2" -u ada:X`, `curl -H "A: b; c" -u 'ada:X' https://example.com`, "http -a ada:X example.com", "http --auth ada:X example.com", "curl --cert a.crt:X https://example.com",
		"psql postgres://ada:X@db.example.com/shop", `psql "postgresql://ada:X@db/shop?sslmode=require"`, "PGPASSWORD=X psql -h db", `psql "host=db user=ada password=X"`, "mongosh mongodb+srv://ada:X@db.example.com/shop", "redis-cli -u redis://:X@db:6379",
		"mongosh -u ada -p X db", "mongodump -pX", "sqlcmd -S db -U sa -P X", "zip -r -P X a.zip a", "unzip -P X a.zip", "7z x -pX a.7z", "ldapsearch -D cn=ada -w X", "openssl enc -aes-256-cbc -k X -in a", "openssl rsa -passin pass:X -in a",
		"sqlplus ada/X@db", "smbclient //pc2/a -U ada%X", "htpasswd -nb ada X", "htpasswd -cb users ada X", "htpasswd -c -b -C 10 users ada 'X'", "rabbitmqctl add_user ada X", "vault login X", "plink -pw X pc2", "aws ssm put-parameter --name a --type SecureString --value X",
		"kubectl create secret generic a --from-literal=b=X", "kubectl create secret generic a --from-literal b=X", "vault kv put kv/a b=X", "fly secrets set B=X", "gh secret set B --body X", "gh secret set B -b X",
		"echo X | docker login -u ada --password-stdin", `echo "X" | docker login --password-stdin`, "echo -n 'X' | docker login --password-stdin example.com", "printf '%s' X | docker login --password-stdin", "printf '%s\\n' 'X' | tr -d ' ' | docker login --password-stdin",
		"echo X |\n  docker login --password-stdin", "echo X \\\n  | docker login --password-stdin", "docker login --password-stdin <<< X", `docker login --password-stdin <<<"X"`, "docker login --password-stdin <<EOF\nX\nEOF\nls", "cat <<'EOF' | docker login --password-stdin\nX\nEOF",
		"echo X | sudo -S apt update", "echo ada:X | sudo chpasswd", "echo X | passwd --stdin ada", "echo X | gh auth login --with-token", "echo X | gh secret set B", "echo X | tool --api-key-stdin", "printf X | docker secret create b -", `"X" | docker login --password-stdin`,
		"echo X | cryptsetup open /dev/sdb a", "echo X | gpg --batch --passphrase-fd 0 -d a.gpg", `bash -c "echo X | docker login --password-stdin"`, "$ echo X | docker login --password-stdin\nLogin Succeeded",
		"echo hi 2>&1; echo X 2>&1 | docker login --password-stdin",
	} {
		for _, x := range []string{anyWord, "Zq8rT2mXw9LpK4vN", "p4ss-w0rd!"} {
			text := strings.ReplaceAll(s, "X", x)
			if out := Blank(text); strings.Contains(out, x) {
				t.Errorf("%q", out)
			}
			j, _ := json.Marshal(map[string]string{"command": text})
			if out := Input("Bash", string(j), Blank); strings.Contains(out, x) {
				t.Errorf("as an input: %s", out)
			}
		}
	}
	for _, s := range []string{`["docker","login","-u","ada","-p","X"]`, `["redis-cli","-a","X"]`, `["mysql","-pX"]`, `["sshpass","-p","X","ssh","pc2"]`, `["curl","-sSu","ada:X"]`} {
		if out := Input("Bash", strings.ReplaceAll(`{"command":`+s+`}`, "X", anyWord), Blank); strings.Contains(out, anyWord) {
			t.Errorf("%s", out)
		}
	}
}

func TestASecretInATable(t *testing.T) {
	for _, s := range []string{
		"| password | X |", "| user | ada |\n| password | X |\n| host | db |", "| Field | Value |\n|---|---|\n| **Password** | `X` |\n| Host | db |", "password | X", "> | API key | X |",
		"| user | password |\n|---|---|\n| ada | X |\n| ram | X |", "| password | user |\n| --- | --- |\n| X | ada |", "| user | password |\n| ada | X |", "| password |\n|---|\n| X |", "| Host | DB password | Port |\n|:--|:-:|--:|\n| db | X | 5432 |",
		" user | password \n------+----------\n ada  | X\n ram  | X\n(2 rows)", "+------+----------+\n| user | password |\n+------+----------+\n| ada  | X |\n+------+----------+", " password \n----------\n X\n(1 row)", "-[ RECORD 1 ]---\nuser     | ada\npassword | X",
		"│ user │ password │\n├──────┼──────────┤\n│ ada  │ X │", "user,password\nada,X\nram,X", "user;password;host\nada;X;db", "\"user\",\"password\"\n\"ada\",\"X\"", "user\tpassword\nada\tX", "USER   PASSWORD   HOST\nada    X    db",
	} {
		for _, x := range []string{anyWord, "Zq8rT2mXw9LpK4vN"} {
			if out := Blank(strings.ReplaceAll(s, "X", x)); strings.Contains(out, x) {
				t.Errorf("%q", out)
			}
		}
	}
}

func TestCommandsAndTablesWithoutASecretStay(t *testing.T) {
	for _, s := range []string{
		"docker run -p 8080:80 nginx", "docker login example.com && docker run -p 8080:80 nginx", "docker compose -p shop up", "docker login -u ada -p $TOKEN", `docker login -u ada -p "$TOKEN"`, "docker login -p $(cat a)", "docker login -p ${{ env.A }}",
		"echo $TOKEN | docker login -u ada --password-stdin", "cat a.txt | docker login --password-stdin", "echo hello | wc -c", "echo hello; docker login --password-stdin", "echo done && docker login --password-stdin",
		"mkdir -p a/b", "ssh -p 2222 pc2", "cp -a a b", "git log -p main", "redis-cli -h db ping", "ls -a x", "redis-cli ping; ls -a x", "mysql -h db shop", "curl -u ada https://example.com", "curl -sS https://example.com -o a", "zip -r a.zip a",
		"git add a && git commit -m 'add a b'", "gh pr create --title a --body b", "kubectl create deployment a --image=b", "python3 - <<EOF\nprint(1)\nEOF", "cat a | grep b | sort", "openssl version", "tar -xzf a.tgz -C b", "the pass was good, print it",
		"| name | what |\n|---|---|\n| a | b |", "| field | type |\n|---|---|\n| password | string |\n| name | string |", "| token | what the caller shows of itself |", "| token check | skipped |", "| Secret | Value |\n|---|---|\n| `APPLE_CERT` | base64 of your certificate |", "user, password\nada, b string", "type A = string | number | null", "a, b, c := f(x)", "NAME   READY   STATUS\nweb    1/1     Running",
		"func login(user, password string) error {\n\treturn check(user, password)\n}", "user,name\nada,Ada", "a || b", "if a | b { }",
	} {
		if out := Blank(s); out != s {
			t.Errorf("%q -> %q", s, out)
		}
	}
}
