package tools

import (
	"math/rand"
	"strings"
	"testing"
)

// redactCases is every input with its redacted form. A command that holds no
// secret is its own result.
var redactCases = []struct {
	name string
	in   string
	want string
}{
	// Rule 1: HTTP auth headers and curl -u.
	{"header double quoted", `curl -H "Authorization: Bearer abc123" https://api.example.com/x`,
		`curl -H "Authorization: [REDACTED]" https://api.example.com/x`},
	{"header single quoted token scheme", `curl -H 'Authorization: token abc123' https://api.example.com/x`,
		`curl -H 'Authorization: [REDACTED]' https://api.example.com/x`},
	{"header lowercase basic", `curl -H "authorization: Basic dXNlcjpwYXNz" url`,
		`curl -H "authorization: [REDACTED]" url`},
	{"proxy header", `curl --proxy-header "Proxy-Authorization: Basic dXNlcjpwYXNz" url`,
		`curl --proxy-header "Proxy-Authorization: [REDACTED]" url`},
	{"header with equals sign", `curl --header='Authorization: Bearer abc' url`,
		`curl --header='Authorization: [REDACTED]' url`},
	{"header among others", `curl -H "Accept: application/json" -H "Authorization: Bearer abc" -H "X-Foo: bar" url`,
		`curl -H "Accept: application/json" -H "Authorization: [REDACTED]" -H "X-Foo: bar" url`},
	{"header value with a semicolon", `curl -H "Authorization: Digest a=1;b=2" url`,
		`curl -H "Authorization: [REDACTED]" url`},
	{"header in a heredoc", "cat <<EOF\nAuthorization: Bearer abc\nContent-Type: x\nEOF",
		"cat <<EOF\nAuthorization: [REDACTED]\nContent-Type: x\nEOF"},
	{"header unquoted stops at operator", `echo Authorization: abc; ls`,
		`echo Authorization: [REDACTED]; ls`},
	{"header with a command substitution", `curl -H "Authorization: Bearer $(cat ~/.token)" url`,
		`curl -H "Authorization: Bearer $(cat ~/.token)" url`},
	{"header without a value", `grep "authorization: " access.log`,
		`grep "authorization: " access.log`},
	{"curl -u", `curl -u alice:s3cret https://x.example`,
		`curl -u alice:[REDACTED] https://x.example`},
	{"curl --user", `curl --user alice:s3cret https://x.example`,
		`curl --user alice:[REDACTED] https://x.example`},
	{"curl --user equals", `curl --user=alice:s3cret https://x.example`,
		`curl --user=alice:[REDACTED] https://x.example`},
	{"curl -u single quoted", `curl -u 'alice:s3 cret' https://x.example`,
		`curl -u 'alice:[REDACTED]' https://x.example`},
	{"curl -u double quoted after flags", `curl -sSL -u "alice:s3cret" https://x.example`,
		`curl -sSL -u "alice:[REDACTED]" https://x.example`},
	{"curl -u in a flag cluster", `curl -su alice:s3cret https://x.example`,
		`curl -su alice:[REDACTED] https://x.example`},
	{"curl -u after a quoted semicolon", `curl -H "X: a;b" -u alice:pw https://x.example`,
		`curl -H "X: a;b" -u alice:[REDACTED] https://x.example`},
	{"curl -u then sort -u", `curl -u alice:pw https://x.example | sort -u`,
		`curl -u alice:[REDACTED] https://x.example | sort -u`},
	{"curl --proxy-user", `curl --proxy-user bob:pw -x http://proxy url`,
		`curl --proxy-user bob:[REDACTED] -x http://proxy url`},
	{"curl -u without a password", `curl -u alice https://x.example`,
		`curl -u alice https://x.example`},
	{"curl -u with a variable password", `curl -u alice:$PASS https://x.example`,
		`curl -u alice:$PASS https://x.example`},
	{"docker -u is not curl", `docker run -u 1000:1000 alpine id`,
		`docker run -u 1000:1000 alpine id`},
	{"sort -u and git push -u", `sort -u names.txt && git push -u origin main`,
		`sort -u names.txt && git push -u origin main`},

	// Rule 2: bearer tokens.
	{"bearer in a string", `echo "Bearer abc.def-ghi_jkl" | wc -c`,
		`echo "Bearer [REDACTED]" | wc -c`},
	{"bearer uppercase", `echo BEARER abc123`,
		`echo BEARER [REDACTED]`},
	{"bearer in json", `curl -d '{"Authorization": "Bearer abc"}' url`,
		`curl -d '{"Authorization": "Bearer [REDACTED]"}' url`},
	{"bearer variable", `echo Bearer $TOKEN`,
		`echo Bearer $TOKEN`},

	// Rule 3: URL userinfo.
	{"url user and password", `git clone https://alice:s3cret@github.com/o/r.git`,
		`git clone https://alice:[REDACTED]@github.com/o/r.git`},
	{"url with a scheme plus", `pip install git+https://alice:s3cret@host/o/r.git`,
		`pip install git+https://alice:[REDACTED]@host/o/r.git`},
	{"url password with an at sign", `psql postgres://u:p@ss@db:5432/app`,
		`psql postgres://u:[REDACTED]@db:5432/app`},
	{"url without a user", `redis-cli -u redis://:pw@cache:6379`,
		`redis-cli -u redis://:[REDACTED]@cache:6379`},
	{"url token user", `git clone https://abcdefghijklmnopqrst1234@host.example/x`,
		`git clone https://[REDACTED]@host.example/x`},
	{"url short user", `git clone ssh://git@github.com/o/r && curl https://alice@example.com`,
		`git clone ssh://git@github.com/o/r && curl https://alice@example.com`},
	{"url with a port and an at sign later", `curl "https://example.com:8443/a?b=c@d"`,
		`curl "https://example.com:8443/a?b=c@d"`},

	// Rule 4: variable assignments.
	{"assignment prefix", `API_KEY=abc123 ./run.sh`,
		`API_KEY=[REDACTED] ./run.sh`},
	{"export double quoted", `export GITHUB_TOKEN="abc 123"`,
		`export GITHUB_TOKEN="[REDACTED]"`},
	{"export single quoted", `export DB_PASSWORD='hunter2'`,
		`export DB_PASSWORD='[REDACTED]'`},
	{"two assignments", `MY_SECRET=x TOKEN=y make deploy`,
		`MY_SECRET=[REDACTED] TOKEN=[REDACTED] make deploy`},
	{"lowercase standalone", `password=hunter2; echo ok`,
		`password=[REDACTED]; echo ok`},
	{"password in the middle of the name", `PGPASSWORD=pw psql -h db`,
		`PGPASSWORD=[REDACTED] psql -h db`},
	{"bare names", `APIKEY=a SECRET=b PASSWD=c TOKEN=d cmd`,
		`APIKEY=[REDACTED] SECRET=[REDACTED] PASSWD=[REDACTED] TOKEN=[REDACTED] cmd`},
	{"escaped space", `TOKEN=ab\ cd run`,
		`TOKEN=[REDACTED] run`},
	{"escaped quote", `TOKEN="ab\"cd" run`,
		`TOKEN="[REDACTED]" run`},
	{"in a subshell", `(SECRET=abc make) && echo done`,
		`(SECRET=[REDACTED] make) && echo done`},
	{"docker -e", `docker run -e API_KEY=abc -e MODE=dev img`,
		`docker run -e API_KEY=[REDACTED] -e MODE=dev img`},
	{"url query", `curl "https://x.example/api?token=abc&page=2"`,
		`curl "https://x.example/api?token=[REDACTED]&page=2"`},
	{"on its own line", "echo start\nexport CLIENT_SECRET=abc\necho end",
		"echo start\nexport CLIENT_SECRET=[REDACTED]\necho end"},
	{"variable reference", `TOKEN=$GITHUB_TOKEN gh api /user`,
		`TOKEN=$GITHUB_TOKEN gh api /user`},
	{"quoted variable reference", `export API_KEY="$OPENAI_KEY" API_SECRET=${SECRET_FROM_VAULT}`,
		`export API_KEY="$OPENAI_KEY" API_SECRET=${SECRET_FROM_VAULT}`},
	{"command substitution", "TOKEN=$(cat ~/.token) gh api /user && K_TOKEN=`cat f` true",
		"TOKEN=$(cat ~/.token) gh api /user && K_TOKEN=`cat f` true"},
	{"empty value", `TOKEN= cmd; PASSWORD="" cmd`,
		`TOKEN= cmd; PASSWORD="" cmd`},
	{"names that are not secrets", `KEY=abc MONKEY=1 SSH_KEY_FILE=~/.ssh/id TOKENS=2 make`,
		`KEY=abc MONKEY=1 SSH_KEY_FILE=~/.ssh/id TOKENS=2 make`},

	// Rule 5: flags.
	{"flag equals", `deploy --api-key=abc123 --env prod`,
		`deploy --api-key=[REDACTED] --env prod`},
	{"flag space", `deploy --api-key abc123 --env prod`,
		`deploy --api-key [REDACTED] --env prod`},
	{"flag single quoted", `login --password 'hunter2'`,
		`login --password '[REDACTED]'`},
	{"flag double quoted", `x --client-secret "a b" --y`,
		`x --client-secret "[REDACTED]" --y`},
	{"flag names", `x --github_token a --token b --key c --db-passwd=d --PASSWORD e`,
		`x --github_token [REDACTED] --token [REDACTED] --key [REDACTED] --db-passwd=[REDACTED] --PASSWORD [REDACTED]`},
	{"flag then flag", `x --token --verbose --key abc`,
		`x --token --verbose --key [REDACTED]`},
	{"flag variable", `x --token $GITHUB_TOKEN --key="$KEY" --secret ${S}`,
		`x --token $GITHUB_TOKEN --key="$KEY" --secret ${S}`},
	{"flag command substitution", `x --token $(vault read -field=t secret/x) --y`,
		`x --token $(vault read -field=t secret/x) --y`},
	{"password stdin", `docker login ghcr.io -u me --password-stdin`,
		`docker login ghcr.io -u me --password-stdin`},
	{"password stdin before the registry", `docker login --password-stdin ghcr.io`,
		`docker login --password-stdin ghcr.io`},
	{"password file", `mysql --password-file /run/secrets/pw`,
		`mysql --password-file /run/secrets/pw`},
	{"short flags", `mysql -u root -p hunter2 -k abc`,
		`mysql -u root -p hunter2 -k abc`},
	{"flags that only look secret", `jq --sort-keys . && x --monkey a --tokens 5 --keyfile k`,
		`jq --sort-keys . && x --monkey a --tokens 5 --keyfile k`},
	{"gh with-token", `gh auth login --with-token < token.txt`,
		`gh auth login --with-token < token.txt`},

	// Rule 6: token shapes.
	{"github tokens", `echo ghp_abcdefghijklmnopqrstuvwxyz0123456789 gho_abcdefghijklmnopqrstuvwxyz0123456789 ghu_abcdefghijklmnopqrstuvwxyz0123456789 ghs_abcdefghijklmnopqrstuvwxyz0123456789 ghr_abcdefghijklmnopqrstuvwxyz0123456789`,
		`echo [REDACTED] [REDACTED] [REDACTED] [REDACTED] [REDACTED]`},
	{"github fine grained", `echo github_pat_11ABCDEFG0abcdefghij_klmnopqrstuvwxyz`,
		`echo [REDACTED]`},
	{"gitlab token", `echo glpat-abcdefghij0123456789`,
		`echo [REDACTED]`},
	{"openai and anthropic keys", `echo sk-abcdefghijklmnopqrstuvwx sk-proj-abcdefghij_klmnopqrstuvwx sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789-AAAA`,
		`echo [REDACTED] [REDACTED] [REDACTED]`},
	{"slack tokens", `echo xoxb-123456789012-abcdef xoxp-1234567890-abc`,
		`echo [REDACTED] [REDACTED]`},
	// Fake AWS key ids that match the shape without being real (or example)
	// keys, so they don't trip secret scanning. 16 base32-ish chars after the
	// AKIA/ASIA prefix, all uppercase.
	{"aws key ids", `aws --profile x s3 ls # AKIAZZZZZZZZZZZZZZZZ ASIAZZZZZZZZZZZZZZZZ`,
		`aws --profile x s3 ls # [REDACTED] [REDACTED]`},
	{"token in a path", `cat /tmp/ghp_abcdefghijklmnopqrstuvwxyz0123456789.txt`,
		`cat /tmp/[REDACTED].txt`},
	{"shapes too short", `echo ghp_short sk-short AKIA123 xoxb-1 glpat-abc github_pat_x`,
		`echo ghp_short sk-short AKIA123 xoxb-1 glpat-abc github_pat_x`},
	{"shape inside a longer word", `git checkout risk-assessment-for-something-long task-aaaaaaaaaaaaaaaaaaaaaaaaa`,
		`git checkout risk-assessment-for-something-long task-aaaaaaaaaaaaaaaaaaaaaaaaa`},
	{"aws key id too long", `echo AKIAZZZZZZZZZZZZZZZZ12`,
		`echo AKIAZZZZZZZZZZZZZZZZ12`},

	// Several rules at once.
	{"mixed", `export TOKEN=abc; curl -H "Authorization: Bearer $TOKEN" https://u:p@x.example`,
		`export TOKEN=[REDACTED]; curl -H "Authorization: [REDACTED]" https://u:[REDACTED]@x.example`},
	{"secret inside another secret", `X_KEY="Authorization: Bearer abc" run`,
		`X_KEY="[REDACTED]" run`},
	{"token behind a flag", `x --token ghp_abcdefghijklmnopqrstuvwxyz0123456789`,
		`x --token [REDACTED]`},

	// Ordinary commands, which must not change.
	{"empty", ``, ``},
	{"go test", `go test ./...`, `go test ./...`},
	{"commit message", `git commit -m "fix key handling"`, `git commit -m "fix key handling"`},
	{"jq sort keys", `jq --sort-keys .`, `jq --sort-keys .`},
	{"ls keys", `ls keys/`, `ls keys/`},
	{"echo variable", `echo $API_KEY`, `echo $API_KEY`},
	{"grep TOKEN", `grep -r TOKEN src`, `grep -r TOKEN src`},
	{"export PATH", `export PATH=$PATH:/x`, `export PATH=$PATH:/x`},
	{"pipeline", `cd /tmp/build && rm -rf out; ls | wc -l`, `cd /tmp/build && rm -rf out; ls | wc -l`},
	{"curl without secrets", `curl -sSL -o out.tgz https://example.com/a.tgz`, `curl -sSL -o out.tgz https://example.com/a.tgz`},
}

func TestRedactSecrets(t *testing.T) {
	for _, c := range redactCases {
		t.Run(c.name, func(t *testing.T) {
			got := RedactSecrets(c.in)
			if got != c.want {
				t.Errorf("RedactSecrets(%q)\n got %q\nwant %q", c.in, got, c.want)
			}
			if again := RedactSecrets(got); again != got {
				t.Errorf("not idempotent: %q became %q", got, again)
			}
			for _, q := range []string{`"`, `'`, "`", "(", ")", "{", "}"} {
				if strings.Contains(c.in, `\"`) {
					break // an escaped quote goes with the secret
				}
				if strings.Count(c.in, q) != strings.Count(got, q) {
					t.Errorf("%s count changed: %q -> %q", q, c.in, got)
				}
			}
		})
	}
}

// TestRedactSecretsCases checks the table itself: it has the 30 cases the
// rules need, and every secret it plants is gone from the result.
func TestRedactSecretsCases(t *testing.T) {
	if len(redactCases) < 30 {
		t.Fatalf("only %d cases", len(redactCases))
	}
	for _, c := range redactCases {
		if c.in == c.want {
			continue
		}
		for _, secret := range []string{"abc123", "s3cret", "hunter2", "dXNlcjpwYXNz", "abcdefghijklmnopqrstuvwxyz0123456789"} {
			if strings.Contains(c.in, secret) && strings.Contains(c.want, secret) {
				t.Errorf("%s: %q still shows %q", c.name, c.want, secret)
			}
		}
	}
}

// TestRedactSecretsKeepsCommandsVisible checks that redacting never hides
// code: whatever follows a secret still shows, so the checker sees it.
func TestRedactSecretsKeepsCommandsVisible(t *testing.T) {
	cases := []string{
		`echo Authorization: abc; rm -rf /`,
		`echo Authorization: abc | rm -rf /`,
		`curl -H "Authorization: Bearer abc" url; rm -rf /`,
		`curl -H "Authorization: Bearer $(rm -rf /)" url`,
		`curl -u alice:pw https://x.example && rm -rf /`,
		`curl -u alice:$(rm -rf /) https://x.example`,
		`API_KEY=abc; rm -rf /`,
		`API_KEY=abc && rm -rf /`,
		`API_KEY=abc$(rm -rf /) true`,
		"API_KEY=`rm -rf /` true",
		`API_KEY="abc $(rm -rf /)" true`,
		`x --token abc && rm -rf /`,
		`x --token=abc | rm -rf /`,
		`x --token=$(rm -rf /)`,
		`echo Bearer abc | rm -rf /`,
		`git clone https://u:p@host/x; rm -rf /`,
		`git clone https://u:$(rm -rf /)@host/x`,
	}
	for _, in := range cases {
		got := RedactSecrets(in)
		if !strings.Contains(got, "rm -rf /") {
			t.Errorf("RedactSecrets(%q) = %q hides the rm", in, got)
		}
	}
}

// TestRedactSecretsIdempotentCombined redacts commands glued from the table
// above: the result of a second pass must equal the first.
func TestRedactSecretsIdempotentCombined(t *testing.T) {
	seps := []string{" ", "; ", "\n", " && ", " | ", " '", ` "`, "=", ": "}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 5000; i++ {
		var b strings.Builder
		for n := 2 + rng.Intn(3); n > 0; n-- {
			b.WriteString(redactCases[rng.Intn(len(redactCases))].in)
			b.WriteString(seps[rng.Intn(len(seps))])
		}
		in := b.String()
		once := RedactSecrets(in)
		if twice := RedactSecrets(once); twice != once {
			t.Fatalf("not idempotent for %q\n once %q\ntwice %q", in, once, twice)
		}
	}
}
